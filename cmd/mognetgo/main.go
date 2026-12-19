// Command mognetgo runs the mail backend of Final Fantasy III (Mognet) and
// Ring of Fates (MogMail) for the DS. It speaks
// SSLv3 to DSes directly, using v3courier's sslv3 package:
//
//	mognetgo -cert technet-001.der -key mognet_key.pem -db mognet.db
//
// It can also listen in plaintext behind an external SSL front end:
//
//	mognetgo -tls-listen "" -listen 127.0.0.1:9000 -proxy-protocol
package main

import (
	"context"
	"database/sql"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net"
	"os"
	"os/signal"
	"strings"
	"sync"
	"syscall"
	"time"

	_ "modernc.org/sqlite"

	"github.com/littlejug7964/mognetgo/internal/mognet"
	"github.com/littlejug7964/mognetgo/internal/store"
	"github.com/littlejug7964/mognetgo/migrations"

	"github.com/littlejug7964/v3courier/pkg/sslv3"
)

type config struct {
	tlsListen        []string
	certFiles        []string
	keyFile          string
	handshakeTimeout time.Duration
	listen           []string
	proxyProtocol    bool
	dbPath           string
	loginValue       uint
	idleTimeout      time.Duration
	shutdownGrace    time.Duration
	maxPending       int
	ackUnknown       bool
	retention        time.Duration
	logLevel         string
	logFormat        string
}

func splitList(s string) []string {
	var out []string
	for _, item := range strings.Split(s, ",") {
		if item = strings.TrimSpace(item); item != "" {
			out = append(out, item)
		}
	}
	return out
}

func parseFlags(args []string, stderr io.Writer) (config, error) {
	var (
		c                          config
		tlsListen, certs, plainLst string
	)
	fs := flag.NewFlagSet("mognetgo", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.StringVar(&tlsListen, "tls-listen", ":54927", "SSLv3 listen addresses for DSes, comma-separated (empty: none)")
	fs.StringVar(&certs, "cert", "", "certificate chain for -tls-listen, leaf first: comma-separated PEM or DER files")
	fs.StringVar(&c.keyFile, "key", "", "RSA private key for -tls-listen, PEM or DER")
	fs.DurationVar(&c.handshakeTimeout, "handshake-timeout", 30*time.Second, "SSL handshake time limit")
	fs.StringVar(&plainLst, "listen", "", "plaintext listen addresses, for use behind an external SSL front end (empty: none)")
	fs.BoolVar(&c.proxyProtocol, "proxy-protocol", false, "expect a PROXY v1 header on -listen connections")
	fs.StringVar(&c.dbPath, "db", "mognet.db", "SQLite database file")
	fs.UintVar(&c.loginValue, "login-value", 1, "u32 sent in the 0xD4 login reply")
	fs.DurationVar(&c.idleTimeout, "idle-timeout", 2*time.Minute, "close sessions idle this long")
	fs.DurationVar(&c.shutdownGrace, "shutdown-grace", 5*time.Second, "time open sessions get to finish on shutdown")
	fs.IntVar(&c.maxPending, "max-pending", 0, "cap the check-mail count (0: no cap)")
	fs.BoolVar(&c.ackUnknown, "ack-unknown", false, "answer unknown request types with a generic OK")
	fs.DurationVar(&c.retention, "retention", 30*24*time.Hour, "delete delivered letters after this long (0: keep)")
	fs.StringVar(&c.logLevel, "log-level", "info", "debug, info, warn or error")
	fs.StringVar(&c.logFormat, "log-format", "text", "text or json")
	if err := fs.Parse(args); err != nil {
		return c, err
	}
	c.tlsListen, c.certFiles, c.listen = splitList(tlsListen), splitList(certs), splitList(plainLst)
	switch {
	case c.loginValue > 0xffffffff:
		return c, errors.New("-login-value must fit in 32 bits")
	case len(c.tlsListen) == 0 && len(c.listen) == 0:
		return c, errors.New("nothing to listen on: set -tls-listen or -listen")
	case len(c.tlsListen) > 0 && (len(c.certFiles) == 0 || c.keyFile == ""):
		return c, errors.New("-tls-listen needs -cert and -key")
	}
	return c, nil
}

func newLogger(w io.Writer, level, format string) (*slog.Logger, error) {
	var lv slog.Level
	if err := lv.UnmarshalText([]byte(level)); err != nil {
		return nil, fmt.Errorf("log level %q: %w", level, err)
	}
	opts := &slog.HandlerOptions{Level: lv}
	switch format {
	case "text":
		return slog.New(slog.NewTextHandler(w, opts)), nil
	case "json":
		return slog.New(slog.NewJSONHandler(w, opts)), nil
	}
	return nil, fmt.Errorf("log format %q: want text or json", format)
}

func main() {
	cfg, err := parseFlags(os.Args[1:], os.Stderr)
	if err != nil {
		if !errors.Is(err, flag.ErrHelp) {
			slog.Error("bad flags", slog.Any("err", err))
		}
		os.Exit(2)
	}
	log, err := newLogger(os.Stderr, cfg.logLevel, cfg.logFormat)
	if err != nil {
		slog.Error("bad logging flags", slog.Any("err", err))
		os.Exit(2)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	var tlsCfg *sslv3.Config
	if len(cfg.tlsListen) > 0 {
		if tlsCfg, err = sslv3.LoadConfig(cfg.certFiles, cfg.keyFile); err != nil {
			log.ErrorContext(ctx, "load certificate and key", slog.Any("err", err))
			os.Exit(1)
		}
		tlsCfg.HandshakeTimeout = cfg.handshakeTimeout
	}

	db, err := sql.Open("sqlite", store.DSN(cfg.dbPath))
	if err != nil {
		log.ErrorContext(ctx, "open database", slog.Any("err", err))
		os.Exit(1)
	}
	store.Configure(db)
	if err := store.Migrate(ctx, db, migrations.FS); err != nil {
		log.ErrorContext(ctx, "migrate database", slog.Any("err", err))
		closeDB(ctx, log, db)
		os.Exit(1)
	}

	err = run(ctx, cfg, tlsCfg, store.New(db), log)
	closeDB(ctx, log, db)
	if err != nil {
		log.ErrorContext(ctx, "mognetgo failed", slog.Any("err", err))
		os.Exit(1)
	}
}

func closeDB(ctx context.Context, log *slog.Logger, db *sql.DB) {
	if err := db.Close(); err != nil {
		log.ErrorContext(ctx, "close database", slog.Any("err", err))
	}
}

// boundListener pairs a listener with the server that handles it.
type boundListener struct {
	ln  net.Listener
	srv *mognet.Server
}

func run(ctx context.Context, cfg config, tlsCfg *sslv3.Config, st *store.Store, log *slog.Logger) error {
	base := mognet.Config{
		LoginValue:       uint32(cfg.loginValue),
		IdleTimeout:      cfg.idleTimeout,
		ShutdownGrace:    cfg.shutdownGrace,
		MaxPending:       cfg.maxPending,
		AckUnknown:       cfg.ackUnknown,
		HandshakeTimeout: cfg.handshakeTimeout,
	}
	plainCfg := base
	plainCfg.ProxyProtocol = cfg.proxyProtocol
	sslSrv := mognet.New(base, st, st, nil, log.With(slog.String("listener", "ssl")))
	plainSrv := mognet.New(plainCfg, st, st, nil, log.With(slog.String("listener", "plain")))

	var (
		lc        net.ListenConfig
		listeners []boundListener
	)
	closeAll := func() {
		for _, b := range listeners {
			// Startup is failing; the listen error is what gets reported.
			_ = b.ln.Close()
		}
	}
	for _, addr := range cfg.tlsListen {
		ln, err := lc.Listen(ctx, "tcp", addr)
		if err != nil {
			closeAll()
			return fmt.Errorf("listen %s: %w", addr, err)
		}
		sln, err := sslv3.NewListener(ln, tlsCfg)
		if err != nil {
			closeAll()
			return errors.Join(err, ln.Close())
		}
		listeners = append(listeners, boundListener{sln, sslSrv})
	}
	for _, addr := range cfg.listen {
		ln, err := lc.Listen(ctx, "tcp", addr)
		if err != nil {
			closeAll()
			return fmt.Errorf("listen %s: %w", addr, err)
		}
		listeners = append(listeners, boundListener{ln, plainSrv})
	}

	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	var (
		wg   sync.WaitGroup
		mu   sync.Mutex
		errs []error
	)
	if cfg.retention > 0 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			purgeLoop(ctx, st, cfg.retention, log)
		}()
	}
	for _, b := range listeners {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := b.srv.Serve(ctx, b.ln); err != nil {
				mu.Lock()
				errs = append(errs, err)
				mu.Unlock()
				cancel() // one listener failing stops the rest
			}
		}()
	}
	wg.Wait()
	log.InfoContext(ctx, "stopped")
	return errors.Join(errs...)
}

// purgeLoop deletes old delivered letters hourly until ctx is cancelled.
func purgeLoop(ctx context.Context, st *store.Store, retention time.Duration, log *slog.Logger) {
	tick := time.NewTicker(time.Hour)
	defer tick.Stop()
	for {
		n, err := st.PurgeDelivered(ctx, time.Now().Add(-retention))
		switch {
		case err != nil && ctx.Err() == nil:
			log.ErrorContext(ctx, "purge delivered letters", slog.Any("err", err))
		case n > 0:
			log.InfoContext(ctx, "purged delivered letters", slog.Int64("count", n))
		}
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}
