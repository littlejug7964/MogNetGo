package mognet

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/rsa"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/littlejug7964/mognetgo/internal/title"
	"github.com/littlejug7964/mognetgo/internal/yssd"

	"github.com/littlejug7964/v3courier/pkg/sslv3"
)

// mailbox names one of a player's mailboxes.
type mailbox struct {
	game    title.Game
	box, id uint32
}

// ff3 is the FF3 mailbox of a player.
func ff3(id uint32) mailbox { return mailbox{title.FF3, 1, id} }

// fakeMail is an in-memory Mail and Players.
type fakeMail struct {
	mu     sync.Mutex
	queues map[mailbox][][]byte
	posts  []post
	seen   map[uint32]string
	titles map[uint32]uint32
}

type post struct {
	to     mailbox
	from   uint32
	letter []byte
}

func newFakeMail() *fakeMail {
	return &fakeMail{queues: map[mailbox][][]byte{}, seen: map[uint32]string{}, titles: map[uint32]uint32{}}
}

func (f *fakeMail) Pending(_ context.Context, game title.Game, box, id uint32) (int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.queues[mailbox{game, box, id}]), nil
}

func (f *fakeMail) Take(_ context.Context, game title.Game, box, id uint32) ([]byte, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	mb := mailbox{game, box, id}
	q := f.queues[mb]
	if len(q) == 0 {
		return nil, false, nil
	}
	f.queues[mb] = q[1:]
	return q[0], true, nil
}

func (f *fakeMail) Post(_ context.Context, game title.Game, box, from, to uint32, l []byte) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	mb := mailbox{game, box, to}
	f.posts = append(f.posts, post{mb, from, append([]byte(nil), l...)})
	f.queues[mb] = append(f.queues[mb], append([]byte(nil), l...))
	return nil
}

func (f *fakeMail) SeePlayer(_ context.Context, id, titleID uint32, addr string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.seen[id] = addr
	f.titles[id] = titleID
	return nil
}

type refuseTokens struct{}

func (refuseTokens) CheckToken(context.Context, uint32, string) error {
	return errors.New("token not issued to this profile")
}

// start runs a server on a loopback listener and returns its address.
func start(t *testing.T, cfg Config, mail *fakeMail, tokens TokenChecker) string {
	t.Helper()
	return startOn(t, cfg, mail, tokens, nil)
}

// startOn is start with an SSLv3 listener when tlsCfg is set.
func startOn(t *testing.T, cfg Config, mail *fakeMail, tokens TokenChecker, tlsCfg *sslv3.Config) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	if tlsCfg != nil {
		if ln, err = sslv3.NewListener(ln, tlsCfg); err != nil {
			t.Fatal(err)
		}
	}
	srv := New(cfg, mail, mail, tokens, slog.New(slog.NewTextHandler(io.Discard, nil)))
	ctx, cancel := context.WithCancel(context.Background())
	var (
		wg   sync.WaitGroup
		err2 error
	)
	wg.Add(1)
	go func() {
		defer wg.Done()
		err2 = srv.Serve(ctx, ln)
	}()
	t.Cleanup(func() {
		cancel()
		wg.Wait()
		if err2 != nil {
			t.Errorf("serve: %v", err2)
		}
	})
	return ln.Addr().String()
}

type client struct {
	t *testing.T
	c net.Conn
}

func dial(t *testing.T, addr string) *client {
	t.Helper()
	c, err := net.DialTimeout("tcp", addr, 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		// May already be closed by the server.
		_ = c.Close()
	})
	if err := c.SetDeadline(time.Now().Add(5 * time.Second)); err != nil {
		t.Fatal(err)
	}
	return &client{t: t, c: c}
}

func (c *client) send(b []byte) {
	c.t.Helper()
	if _, err := c.c.Write(b); err != nil {
		c.t.Fatal(err)
	}
}

// roundTrip sends a request and returns the raw reply.
func (c *client) roundTrip(req []byte) []byte {
	c.t.Helper()
	c.send(req)
	m, err := yssd.Read(c.c)
	if err != nil {
		c.t.Fatalf("reply: %v", err)
	}
	return yssd.Encode(m.Type, m.Body)
}

func readCapture(t *testing.T, name string) []yssd.Message {
	t.Helper()
	data, err := os.ReadFile("../yssd/testdata/" + name)
	if err != nil {
		t.Fatal(err)
	}
	r := bytes.NewReader(data)
	var out []yssd.Message
	for {
		m, err := yssd.Read(r)
		if errors.Is(err, io.EOF) {
			return out
		}
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, m)
	}
}

// TestReplayReceiveSession replays a real DS session and requires the same
// replies the DS accepted, byte for byte.
func TestReplayReceiveSession(t *testing.T) {
	requests := readCapture(t, "receive_ds.bin")
	replies := readCapture(t, "receive_srv.bin")
	mail := newFakeMail()
	mail.queues[ff3(572)] = [][]byte{replies[3].Body[8:], replies[5].Body[8:]}

	c := dial(t, start(t, Config{LoginValue: 1}, mail, nil))
	for i, req := range requests {
		got := c.roundTrip(yssd.Encode(req.Type, req.Body))
		want := yssd.Encode(replies[i].Type, replies[i].Body)
		if !bytes.Equal(got, want) {
			t.Errorf("reply %d to %#x:\n got % x\nwant % x", i, req.Type, got, want)
		}
	}
	if n, err := mail.Pending(context.Background(), title.FF3, 1, 572); err != nil || n != 0 {
		t.Errorf("%d letters left, %v", n, err)
	}
}

func TestSendLetter(t *testing.T) {
	requests := readCapture(t, "send_ds.bin") // login(572), upload, resolve{573}
	mail := newFakeMail()
	c := dial(t, start(t, Config{LoginValue: 1}, mail, nil))

	steps := []struct {
		req, want []byte
	}{
		{yssd.Encode(requests[0].Type, requests[0].Body), yssd.LoginOK(1)},
		{yssd.Encode(requests[1].Type, requests[1].Body), yssd.OK(0x100)},
		{yssd.Encode(requests[2].Type, requests[2].Body), yssd.Resolved([]uint32{573})},
		{yssd.Encode(yssd.TypeAddress, yssd.Words(1, 573)), yssd.OK(0)},
	}
	for i, s := range steps {
		if got := c.roundTrip(s.req); !bytes.Equal(got, s.want) {
			t.Errorf("step %d: got % x want % x", i, got, s.want)
		}
	}
	upload, err := yssd.ParseUpload(requests[1].Body)
	if err != nil {
		t.Fatal(err)
	}
	if len(mail.posts) != 1 || mail.posts[0].from != 572 || mail.posts[0].to != ff3(573) || !bytes.Equal(mail.posts[0].letter, upload.First) {
		t.Errorf("posts %+v", mail.posts)
	}
	if !bytes.Contains(mail.posts[0].letter, []byte("POOPIE")) {
		t.Error("posted letter is not the uploaded one")
	}
}

func TestSessionRules(t *testing.T) {
	login := yssd.EncodeLogin(yssd.Login{TitleID: 1004, ProfileID: 7, Token: "t"})
	check := yssd.Encode(yssd.TypeCheckMail, yssd.Words(1))
	unknown := yssd.Encode(0xEE, yssd.Words(1))

	t.Run("request before login closes the session", func(t *testing.T) {
		c := dial(t, start(t, Config{}, newFakeMail(), nil))
		c.send(check)
		if _, err := yssd.Read(c.c); !errors.Is(err, io.EOF) {
			t.Errorf("got %v, want EOF", err)
		}
	})
	t.Run("unknown type gets no reply, session continues", func(t *testing.T) {
		c := dial(t, start(t, Config{LoginValue: 1}, newFakeMail(), nil))
		c.roundTrip(login)
		c.send(unknown)
		if got := c.roundTrip(check); !bytes.Equal(got, yssd.OK(0)) {
			t.Errorf("got % x", got)
		}
	})
	t.Run("AckUnknown answers unknown types", func(t *testing.T) {
		c := dial(t, start(t, Config{LoginValue: 1, AckUnknown: true}, newFakeMail(), nil))
		c.roundTrip(login)
		if got := c.roundTrip(unknown); !bytes.Equal(got, yssd.OK(0)) {
			t.Errorf("got % x", got)
		}
	})
	t.Run("unknown title id is refused", func(t *testing.T) {
		mail := newFakeMail()
		c := dial(t, start(t, Config{LoginValue: 1}, mail, nil))
		if got := c.roundTrip(yssd.EncodeLogin(yssd.Login{TitleID: 999, ProfileID: 7, Token: "t"})); !bytes.Equal(got, yssd.Error(0x15)) {
			t.Errorf("got % x", got)
		}
		c.send(check)
		if _, err := yssd.Read(c.c); !errors.Is(err, io.EOF) {
			t.Errorf("session still open after refused login: %v", err)
		}
	})
	t.Run("Ring of Fates login is recorded with its title", func(t *testing.T) {
		mail := newFakeMail()
		c := dial(t, start(t, Config{LoginValue: 1}, mail, nil))
		if got := c.roundTrip(yssd.EncodeLogin(yssd.Login{TitleID: 1015, ProfileID: 7, Token: "t"})); !bytes.Equal(got, yssd.LoginOK(1)) {
			t.Errorf("got % x", got)
		}
		mail.mu.Lock()
		defer mail.mu.Unlock()
		if got := mail.titles[7]; got != 1015 {
			t.Errorf("title %d", got)
		}
	})
	t.Run("refused token", func(t *testing.T) {
		c := dial(t, start(t, Config{}, newFakeMail(), refuseTokens{}))
		if got := c.roundTrip(login); !bytes.Equal(got, yssd.Error(0x15)) {
			t.Errorf("got % x", got)
		}
	})
	t.Run("MaxPending caps the count", func(t *testing.T) {
		mail := newFakeMail()
		for range 9 {
			mail.queues[ff3(7)] = append(mail.queues[ff3(7)], []byte("x"))
		}
		c := dial(t, start(t, Config{MaxPending: 5}, mail, nil))
		c.roundTrip(login)
		if got := c.roundTrip(check); !bytes.Equal(got, yssd.OK(5)) {
			t.Errorf("got % x", got)
		}
	})
	t.Run("PROXY header sets the peer", func(t *testing.T) {
		mail := newFakeMail()
		c := dial(t, start(t, Config{ProxyProtocol: true}, mail, nil))
		c.send([]byte("PROXY TCP4 192.168.100.2 10.0.0.5 51838 54927\r\n"))
		c.roundTrip(login)
		mail.mu.Lock()
		defer mail.mu.Unlock()
		if got := mail.seen[7]; got != "192.168.100.2:51838" {
			t.Errorf("peer %q", got)
		}
	})
	t.Run("get with nothing queued sends an empty chunk", func(t *testing.T) {
		c := dial(t, start(t, Config{}, newFakeMail(), nil))
		c.roundTrip(login)
		if got := c.roundTrip(yssd.Encode(yssd.TypeGetLetter, yssd.Words(1))); !bytes.Equal(got, yssd.LetterData(nil)) {
			t.Errorf("got % x", got)
		}
	})
}

// sslClient connects over SSLv3, encrypting to key (as a DS that accepted
// the certificate would).
func sslClient(t *testing.T, addr string, key *rsa.PublicKey) (*client, error) {
	t.Helper()
	raw, err := net.DialTimeout("tcp", addr, 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	c := sslv3.Client(raw, &sslv3.ClientConfig{PublicKey: func([][]byte) (*rsa.PublicKey, error) { return key, nil }})
	t.Cleanup(func() {
		// May already be closed by the server.
		_ = c.Close()
	})
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := c.Handshake(ctx); err != nil {
		return nil, err
	}
	if err := c.SetDeadline(time.Now().Add(5 * time.Second)); err != nil {
		t.Fatal(err)
	}
	return &client{t: t, c: c}, nil
}

func TestOverSSL(t *testing.T) {
	key, err := rsa.GenerateKey(rand.Reader, 1024)
	if err != nil {
		t.Fatal(err)
	}
	other, err := rsa.GenerateKey(rand.Reader, 1024)
	if err != nil {
		t.Fatal(err)
	}
	requests := readCapture(t, "receive_ds.bin")
	replies := readCapture(t, "receive_srv.bin")
	mail := newFakeMail()
	mail.queues[ff3(572)] = [][]byte{replies[3].Body[8:], replies[5].Body[8:]}
	addr := startOn(t, Config{LoginValue: 1}, mail, nil, &sslv3.Config{Certificates: [][]byte{[]byte("cert")}, PrivateKey: key})

	t.Run("client with the wrong key is refused", func(t *testing.T) {
		if _, err := sslClient(t, addr, &other.PublicKey); err == nil {
			t.Error("handshake succeeded")
		}
	})
	t.Run("captured session replays byte for byte", func(t *testing.T) {
		c, err := sslClient(t, addr, &key.PublicKey)
		if err != nil {
			t.Fatal(err)
		}
		for i, req := range requests {
			got := c.roundTrip(yssd.Encode(req.Type, req.Body))
			if want := yssd.Encode(replies[i].Type, replies[i].Body); !bytes.Equal(got, want) {
				t.Errorf("reply %d to %#x differs", i, req.Type)
			}
		}
	})
	t.Run("handshake failure gets a hint", func(t *testing.T) {
		if handshakeHint(fmt.Errorf("wrapped: %w", sslv3.ErrKeysDiffer)) == "" {
			t.Error("no hint for ErrKeysDiffer")
		}
	})
}

func TestMailboxes(t *testing.T) {
	login := func(titleID, id uint32) []byte {
		return yssd.EncodeLogin(yssd.Login{TitleID: titleID, ProfileID: id, Token: "t"})
	}
	item := bytes.Repeat([]byte{0xAB}, 0x20) // too short to be an FF3 letter
	mail := newFakeMail()
	addr := start(t, Config{LoginValue: 1}, mail, nil)

	sender := dial(t, addr)
	sender.roundTrip(login(1015, 7))
	steps := []struct {
		name      string
		req, want []byte
	}{
		{"upload to box 2", yssd.Encode(yssd.TypeUploadLetter, append(yssd.Words(2, uint32(len(item))), item...)), yssd.OK(uint32(len(item)))},
		{"address in box 2", yssd.Encode(yssd.TypeAddress, yssd.Words(2, 8)), yssd.OK(0)},
		{"address in box 3 keeps box 2", yssd.Encode(yssd.TypeAddress, yssd.Words(3, 9)), yssd.OK(0)},
	}
	for _, s := range steps {
		if got := sender.roundTrip(s.req); !bytes.Equal(got, s.want) {
			t.Errorf("%s: got % x want % x", s.name, got, s.want)
		}
	}

	tests := []struct {
		name    string
		titleID uint32
		id, box uint32
		want    uint32
	}{
		{"recipient's Ring of Fates box 2", 1016, 8, 2, 1},
		{"recipient's other box", 1016, 8, 1, 0},
		{"recipient in FF3", 1004, 8, 2, 0},
		{"second recipient, box 2", 1006, 9, 2, 1},
		{"second recipient, box 3", 1006, 9, 3, 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c := dial(t, addr)
			c.roundTrip(login(tt.titleID, tt.id))
			if got := c.roundTrip(yssd.Encode(yssd.TypeCheckMail, yssd.Words(tt.box))); !bytes.Equal(got, yssd.OK(tt.want)) {
				t.Errorf("got % x want % x", got, yssd.OK(tt.want))
			}
		})
	}

	c := dial(t, addr)
	c.roundTrip(login(1016, 8))
	if got := c.roundTrip(yssd.Encode(yssd.TypeGetLetter, yssd.Words(2))); !bytes.Equal(got, yssd.LetterData(item)) {
		t.Errorf("get: got % x", got)
	}
}

func TestChunkedUpload(t *testing.T) {
	login := yssd.EncodeLogin(yssd.Login{TitleID: 1015, ProfileID: 7, Token: "t"})
	item := make([]byte, 0x77c) // a Ring of Fates box 2 item
	for i := range item {
		item[i] = byte(i)
	}
	first := yssd.Encode(yssd.TypeUploadLetter, append(yssd.Words(2, uint32(len(item))), item[:0x400]...))
	chunk := func(more uint32, data []byte) []byte {
		return yssd.Encode(yssd.TypeLetterData, append(yssd.Words(more, uint32(len(data))), data...))
	}

	t.Run("upload in three parts is posted whole", func(t *testing.T) {
		mail := newFakeMail()
		c := dial(t, start(t, Config{LoginValue: 1}, mail, nil))
		c.roundTrip(login)
		// No reply until the last chunk: the DS streams them.
		c.send(first)
		c.send(chunk(1, item[0x400:0x600]))
		if got := c.roundTrip(chunk(0, item[0x600:])); !bytes.Equal(got, yssd.OK(0x77c)) {
			t.Fatalf("upload reply % x", got)
		}
		if got := c.roundTrip(yssd.Encode(yssd.TypeAddress, yssd.Words(2, 8))); !bytes.Equal(got, yssd.OK(0)) {
			t.Fatalf("address reply % x", got)
		}
		mail.mu.Lock()
		defer mail.mu.Unlock()
		if len(mail.posts) != 1 || mail.posts[0].to != (mailbox{title.RoF, 2, 8}) || !bytes.Equal(mail.posts[0].letter, item) {
			t.Errorf("posts: %d, to %+v", len(mail.posts), mail.posts)
		}
	})

	bad := []struct {
		name string
		reqs [][]byte
	}{
		{"chunk without an upload", [][]byte{chunk(0, item[:4])}},
		{"chunks past the declared size", [][]byte{first, chunk(0, make([]byte, 0x37d))}},
		{"last chunk too early", [][]byte{first, chunk(0, item[0x400:0x500])}},
	}
	for _, tt := range bad {
		t.Run(tt.name+" ends the session", func(t *testing.T) {
			c := dial(t, start(t, Config{LoginValue: 1}, newFakeMail(), nil))
			c.roundTrip(login)
			for _, r := range tt.reqs {
				c.send(r)
			}
			if _, err := yssd.Read(c.c); !errors.Is(err, io.EOF) {
				t.Errorf("got %v, want EOF", err)
			}
		})
	}

	t.Run("address before the upload finished is not posted", func(t *testing.T) {
		mail := newFakeMail()
		c := dial(t, start(t, Config{LoginValue: 1}, mail, nil))
		c.roundTrip(login)
		c.send(first)
		if got := c.roundTrip(yssd.Encode(yssd.TypeAddress, yssd.Words(2, 8))); !bytes.Equal(got, yssd.OK(0)) {
			t.Fatalf("address reply % x", got)
		}
		mail.mu.Lock()
		defer mail.mu.Unlock()
		if len(mail.posts) != 0 {
			t.Errorf("posted %d", len(mail.posts))
		}
	})
}

func TestChunkedDownload(t *testing.T) {
	item := make([]byte, 0x77c)
	for i := range item {
		item[i] = byte(i)
	}
	mail := newFakeMail()
	mail.queues[mailbox{title.RoF, 2, 8}] = [][]byte{item}
	c := dial(t, start(t, Config{LoginValue: 1}, mail, nil))
	c.roundTrip(yssd.EncodeLogin(yssd.Login{TitleID: 1016, ProfileID: 8, Token: "t"}))
	c.send(yssd.Encode(yssd.TypeGetLetter, yssd.Words(2)))
	var got []byte
	for {
		m, err := yssd.Read(c.c)
		if err != nil {
			t.Fatal(err)
		}
		chunk, err := yssd.ParseChunk(m.Body)
		if err != nil || m.Type != yssd.TypeLetterData {
			t.Fatalf("type %#x: %v", m.Type, err)
		}
		got = append(got, chunk.Data...)
		if !chunk.More {
			break
		}
	}
	if !bytes.Equal(got, item) {
		t.Errorf("got %d bytes, want the %d-byte item", len(got), len(item))
	}
}
