// Package mognet serves the Square Enix DS mail backend used by Final
// Fantasy III (Mognet) and Final Fantasy Crystal Chronicles: Ring of Fates
// (MogMail): login, checking and downloading letters, and sending letters to
// friends. The login's title id says which game a session is; letters stay
// within their game, in numbered mailboxes.
//
// Serve takes any net.Listener. Wrap it with v3courier's sslv3.NewListener to
// talk to DSes directly; a plain listener serves behind an external SSL
// front end (with Config.ProxyProtocol to keep client addresses).
//
// Sending is three requests: 0xCD uploads the letter, 0xD5 asks the server
// to resolve the player's friend list (GameSpy profile ids) to server values,
// and 0xD0 names the recipient by one of those values. The server maps each
// profile id to itself, so the 0xD0 value is the recipient's profile id.
// Letters longer than 0x400 bytes travel in 0xCF chunks both ways.
package mognet

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"os"
	"sync"
	"sync/atomic"
	"time"

	"github.com/littlejug7964/mognetgo/internal/letter"
	"github.com/littlejug7964/mognetgo/internal/proxyproto"
	"github.com/littlejug7964/mognetgo/internal/title"
	"github.com/littlejug7964/mognetgo/internal/yssd"

	"github.com/littlejug7964/v3courier/pkg/sslv3"
)

// Mail stores and delivers letters. Each player has mailboxes per game,
// numbered as in the requests.
type Mail interface {
	// Pending counts undelivered letters in a mailbox.
	Pending(ctx context.Context, game title.Game, box, profileID uint32) (int, error)
	// Take returns the oldest undelivered letter in a mailbox and marks it
	// delivered.
	Take(ctx context.Context, game title.Game, box, profileID uint32) ([]byte, bool, error)
	// Post queues a letter in a mailbox of the recipient.
	Post(ctx context.Context, game title.Game, box, from, to uint32, letter []byte) error
}

// Players records logins.
type Players interface {
	SeePlayer(ctx context.Context, profileID, titleID uint32, addr string) error
}

// TokenChecker validates the NAS service token a DS presents at login. It
// should return an error unless the token was issued to profileID.
type TokenChecker interface {
	CheckToken(ctx context.Context, profileID uint32, token string) error
}

// handshaker is a connection with a handshake to run first, such as
// *sslv3.Conn.
type handshaker interface {
	Handshake(ctx context.Context) error
}

// Config tunes a server.
type Config struct {
	ProxyProtocol    bool          // expect a PROXY v1 header (plaintext listeners behind v3courier)
	HandshakeTimeout time.Duration // SSL handshake limit; zero: 30 seconds
	LoginValue       uint32        // value in the 0xD4 reply (meaning unknown; 1 works)
	IdleTimeout      time.Duration // zero: 2 minutes
	WriteTimeout     time.Duration // zero: 10 seconds
	ShutdownGrace    time.Duration // zero: 5 seconds
	MaxPending       int           // cap on the check-mail count; zero: no cap
	AckUnknown       bool          // answer unknown request types with a generic OK
}

// Server is the Mognet backend.
type Server struct {
	cfg     Config
	mail    Mail
	players Players
	tokens  TokenChecker // nil: tokens aren't checked
	log     *slog.Logger
	nextID  atomic.Uint64
	warned  sync.Once
}

// New returns a server. tokens may be nil, in which case the profile id the
// DS claims is trusted.
func New(cfg Config, mail Mail, players Players, tokens TokenChecker, log *slog.Logger) *Server {
	if cfg.IdleTimeout <= 0 {
		cfg.IdleTimeout = 2 * time.Minute
	}
	if cfg.WriteTimeout <= 0 {
		cfg.WriteTimeout = 10 * time.Second
	}
	if cfg.ShutdownGrace <= 0 {
		cfg.ShutdownGrace = 5 * time.Second
	}
	if cfg.HandshakeTimeout <= 0 {
		cfg.HandshakeTimeout = 30 * time.Second
	}
	return &Server{cfg: cfg, mail: mail, players: players, tokens: tokens, log: log}
}

// Serve accepts connections on ln until ctx is cancelled, then gives open
// sessions ShutdownGrace to finish before closing them. It closes ln.
func (s *Server) Serve(ctx context.Context, ln net.Listener) error {
	sessionCtx, cancelSessions := context.WithCancel(context.Background())
	defer cancelSessions()
	stopAccept := context.AfterFunc(ctx, func() {
		// Closing the listener interrupts Accept, which reports it.
		_ = ln.Close()
	})
	defer stopAccept()

	s.warned.Do(func() {
		if s.tokens == nil {
			s.log.WarnContext(ctx, "login tokens are not checked: any client can claim any profile id")
		}
	})
	s.log.InfoContext(ctx, "listening", slog.String("addr", ln.Addr().String()))

	var wg sync.WaitGroup
	var acceptErr error
	for {
		conn, err := ln.Accept()
		if err != nil {
			if ctx.Err() == nil {
				acceptErr = fmt.Errorf("mognet: accept: %w", err)
			}
			break
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			s.session(sessionCtx, conn)
		}()
	}

	done := make(chan struct{})
	go func() {
		wg.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(s.cfg.ShutdownGrace):
		s.log.WarnContext(ctx, "closing sessions still open after shutdown grace")
		cancelSessions()
		<-done
	}
	return acceptErr
}

// session is one DS connection.
type session struct {
	srv      *Server
	conn     net.Conn
	r        *bufio.Reader
	log      *slog.Logger
	peer     string
	profile  uint32
	title    title.Entry
	loggedIn bool
	upload   *upload // started with 0xCD; posted by 0xD0 once complete
}

// upload is a letter the DS is sending or has sent but not yet addressed.
type upload struct {
	box    uint32
	size   uint32 // declared in 0xCD
	letter []byte // received so far
	posted int    // recipients it was sent to
}

// complete reports whether every declared byte has arrived.
func (u *upload) complete() bool { return len(u.letter) == int(u.size) }

func (s *Server) session(ctx context.Context, conn net.Conn) {
	stop := context.AfterFunc(ctx, func() {
		// Shutdown: closing unblocks the session's read.
		_ = conn.Close()
	})
	defer stop()
	defer func() {
		// The DS usually disconnects first.
		_ = conn.Close()
	}()

	ss := &session{srv: s, conn: conn, r: bufio.NewReader(conn), peer: conn.RemoteAddr().String()}
	if hs, ok := conn.(handshaker); ok {
		hctx, cancel := context.WithTimeout(ctx, s.cfg.HandshakeTimeout)
		err := hs.Handshake(hctx)
		cancel()
		if err != nil {
			s.log.WarnContext(ctx, "SSL handshake failed", slog.String("peer", ss.peer), slog.Any("err", err), slog.String("hint", handshakeHint(err)))
			return
		}
	}
	if s.cfg.ProxyProtocol {
		if err := conn.SetReadDeadline(time.Now().Add(s.cfg.IdleTimeout)); err != nil {
			s.log.WarnContext(ctx, "set deadline", slog.Any("err", err))
			return
		}
		addr, err := proxyproto.ReadV1(ss.r)
		if err != nil {
			s.log.WarnContext(ctx, "bad PROXY header", slog.String("conn", ss.peer), slog.Any("err", err))
			return
		}
		if addr != nil {
			ss.peer = addr.String()
		}
	}
	ss.log = s.log.With(slog.Uint64("session", s.nextID.Add(1)), slog.String("peer", ss.peer))

	err := ss.loop(ctx)
	switch {
	case err == nil, errors.Is(err, io.EOF), errors.Is(err, net.ErrClosed):
		ss.log.DebugContext(ctx, "session closed")
	case errors.Is(err, os.ErrDeadlineExceeded):
		ss.log.DebugContext(ctx, "session idle, closing")
	default:
		ss.log.WarnContext(ctx, "session ended", slog.Any("err", err))
	}
	if ss.upload != nil && ss.upload.posted == 0 {
		ss.log.InfoContext(ctx, "letter uploaded but never addressed, dropped", slog.Bool("complete", ss.upload.complete()), slog.Uint64("profile", uint64(ss.profile)), slog.Uint64("box", uint64(ss.upload.box)))
	}
}

func (ss *session) loop(ctx context.Context) error {
	for {
		if err := ss.conn.SetReadDeadline(time.Now().Add(ss.srv.cfg.IdleTimeout)); err != nil {
			return err
		}
		m, err := yssd.Read(ss.r)
		if err != nil {
			return err
		}
		reply, err := ss.handle(ctx, m)
		if err != nil {
			return err
		}
		if reply == nil {
			continue
		}
		if err := ss.conn.SetWriteDeadline(time.Now().Add(ss.srv.cfg.WriteTimeout)); err != nil {
			return err
		}
		if _, err := ss.conn.Write(reply); err != nil {
			return fmt.Errorf("write reply: %w", err)
		}
	}
}

// errNotLoggedIn ends sessions that skip the login.
var errNotLoggedIn = errors.New("request before login")

// handle answers one request. A nil reply with a nil error sends nothing.
func (ss *session) handle(ctx context.Context, m yssd.Message) ([]byte, error) {
	log := ss.log.With(slog.String("type", fmt.Sprintf("%#02x", m.Type)))
	if m.Type == yssd.TypeLogin {
		return ss.login(ctx, m)
	}
	if !ss.loggedIn {
		return nil, fmt.Errorf("%w: type %#x", errNotLoggedIn, m.Type)
	}
	srv := ss.srv

	switch m.Type {
	case yssd.TypeCheckMail:
		box, err := m.Box()
		if err != nil {
			return nil, fmt.Errorf("check mail: %w", err)
		}
		n, err := srv.mail.Pending(ctx, ss.title.Game, box, ss.profile)
		if err != nil {
			return nil, fmt.Errorf("count letters: %w", err)
		}
		if srv.cfg.MaxPending > 0 {
			n = min(n, srv.cfg.MaxPending)
		}
		log.DebugContext(ctx, "check mail", slog.Uint64("box", uint64(box)), slog.Int("waiting", n))
		return yssd.OK(uint32(n)), nil

	case yssd.TypeNextLetter:
		return yssd.OK(0), nil

	case yssd.TypeGetLetter:
		box, err := m.Box()
		if err != nil {
			return nil, fmt.Errorf("get letter: %w", err)
		}
		l, ok, err := srv.mail.Take(ctx, ss.title.Game, box, ss.profile)
		if err != nil {
			return nil, fmt.Errorf("take letter: %w", err)
		}
		if !ok {
			log.InfoContext(ctx, "letter requested but none queued", slog.Uint64("box", uint64(box)))
			return yssd.LetterData(nil), nil
		}
		log.InfoContext(ctx, "letter delivered", ss.letterAttrs(box, l)...)
		return yssd.LetterData(l), nil

	case yssd.TypeUploadLetter:
		up, err := yssd.ParseUpload(m.Body)
		if err != nil {
			return nil, fmt.Errorf("upload: %w", err)
		}
		if ss.upload != nil && !ss.upload.complete() {
			log.WarnContext(ctx, "new upload before the last one finished; dropping it",
				slog.Int("received", len(ss.upload.letter)), slog.Uint64("size", uint64(ss.upload.size)))
		}
		ss.upload = &upload{box: up.Box, size: up.Size, letter: append([]byte(nil), up.First...)}
		return ss.uploaded(ctx, log)

	case yssd.TypeLetterData:
		// The rest of an upload. The DS sends every chunk without waiting.
		chunk, err := yssd.ParseChunk(m.Body)
		if err != nil {
			return nil, fmt.Errorf("upload chunk: %w", err)
		}
		up := ss.upload
		if up == nil || up.complete() {
			return nil, errors.New("upload chunk without an upload in progress")
		}
		if len(up.letter)+len(chunk.Data) > int(up.size) {
			return nil, fmt.Errorf("upload chunks exceed the declared %d bytes", up.size)
		}
		up.letter = append(up.letter, chunk.Data...)
		if !chunk.More && !up.complete() {
			return nil, fmt.Errorf("upload ended after %d of %d bytes", len(up.letter), up.size)
		}
		return ss.uploaded(ctx, log)

	case yssd.TypeResolve:
		ids, err := yssd.ParseResolve(m.Body)
		if err != nil {
			return nil, fmt.Errorf("resolve: %w", err)
		}
		// Identity mapping: 0 would make the DS show an error (-20).
		return yssd.Resolved(ids), nil

	case yssd.TypeAddress:
		addr, err := yssd.ParseAddress(m.Body)
		if err != nil {
			return nil, fmt.Errorf("address: %w", err)
		}
		to := addr.Recipient
		if ss.upload == nil {
			log.WarnContext(ctx, "letter addressed with nothing uploaded", slog.Uint64("to", uint64(to)))
			return yssd.OK(0), nil
		}
		up := ss.upload
		if !up.complete() {
			log.WarnContext(ctx, "letter addressed before its upload finished", slog.Uint64("to", uint64(to)))
			return yssd.OK(0), nil
		}
		if addr.Box != up.box {
			log.WarnContext(ctx, "letter addressed in another box than it was uploaded in; keeping the upload's",
				slog.Uint64("upload_box", uint64(up.box)), slog.Uint64("address_box", uint64(addr.Box)))
		}
		if err := srv.mail.Post(ctx, ss.title.Game, up.box, ss.profile, to, up.letter); err != nil {
			return nil, fmt.Errorf("post letter: %w", err)
		}
		up.posted++
		log.InfoContext(ctx, "letter sent", append(ss.letterAttrs(up.box, up.letter), slog.Uint64("to", uint64(to)))...)
		// The upload stays, in case the DS addresses it to more friends.
		return yssd.OK(0), nil
	}

	log.WarnContext(ctx, "unhandled request", slog.Int("body_len", len(m.Body)), slog.String("body", fmt.Sprintf("% x", m.Body[:min(len(m.Body), 64)])))
	if srv.cfg.AckUnknown {
		return yssd.OK(0), nil
	}
	return nil, nil
}

func (ss *session) login(ctx context.Context, m yssd.Message) ([]byte, error) {
	l, err := yssd.ParseLogin(m.Body)
	if err != nil {
		return nil, fmt.Errorf("login: %w", err)
	}
	srv := ss.srv
	t, ok := title.Lookup(l.TitleID)
	if !ok {
		// Mail is kept per game, so a title that isn't known has nowhere
		// to go.
		ss.log.WarnContext(ctx, "login refused: unknown title id", slog.Uint64("profile", uint64(l.ProfileID)), slog.Uint64("title_id", uint64(l.TitleID)))
		return yssd.Error(0x15), nil
	}
	if srv.tokens != nil {
		if err := srv.tokens.CheckToken(ctx, l.ProfileID, l.Token); err != nil {
			ss.log.WarnContext(ctx, "login refused", slog.Uint64("profile", uint64(l.ProfileID)), slog.Any("err", err))
			// Which 0xCA code shows what on screen isn't known yet; 0x15
			// takes the DS's fatal-error path (0x2147254).
			return yssd.Error(0x15), nil
		}
	}
	if err := srv.players.SeePlayer(ctx, l.ProfileID, l.TitleID, ss.peer); err != nil {
		return nil, fmt.Errorf("record login: %w", err)
	}
	ss.profile, ss.title, ss.loggedIn = l.ProfileID, t, true
	ss.log = ss.log.With(slog.Uint64("profile", uint64(l.ProfileID)), slog.String("game", string(t.Game)), slog.String("region", t.Region))
	ss.log.InfoContext(ctx, "login")
	return yssd.LoginOK(srv.cfg.LoginValue), nil
}

// handshakeHint explains the handshake failures seen with DS clients.
func handshakeHint(err error) string {
	switch {
	case errors.Is(err, sslv3.ErrKeysDiffer):
		return "the DS encrypted to a different key: it probably rejected the certificate, or -key doesn't match it (check with: v3courier cert verify)"
	case errors.Is(err, io.EOF), errors.Is(err, io.ErrUnexpectedEOF):
		return "the DS closed the connection during the handshake, which usually means it rejected the certificate"
	case errors.Is(err, sslv3.ErrNoSharedSuite):
		return "the client offered no RC4 suite; probably not a DS"
	}
	return ""
}

// uploaded answers an upload message: nothing while chunks are still due,
// then OK with the letter's size.
func (ss *session) uploaded(ctx context.Context, log *slog.Logger) ([]byte, error) {
	up := ss.upload
	if !up.complete() {
		return nil, nil
	}
	log.DebugContext(ctx, "letter uploaded", ss.letterAttrs(up.box, up.letter)...)
	return yssd.OK(up.size), nil
}

// letterAttrs describes a letter for the log. Only FF3 letters are decoded.
func (ss *session) letterAttrs(box uint32, b []byte) []any {
	attrs := []any{slog.Uint64("box", uint64(box)), slog.Int("letter_len", len(b))}
	if ss.title.Game != title.FF3 {
		return attrs
	}
	l, err := letter.Decode(b)
	if err != nil {
		return attrs
	}
	// Letter text is private; it is not logged.
	return append(attrs, slog.Uint64("from", uint64(l.SenderID)), slog.Uint64("kind", uint64(l.Kind)))
}
