package store

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/binary"
	"io/fs"
	"testing"
	"testing/fstest"
	"time"

	_ "modernc.org/sqlite"

	"github.com/littlejug7964/mognetgo/internal/title"
	"github.com/littlejug7964/mognetgo/migrations"
)

func openTest(t *testing.T) *Store {
	t.Helper()
	db, err := sql.Open("sqlite", DSN(":memory:"))
	if err != nil {
		t.Fatal(err)
	}
	Configure(db)
	t.Cleanup(func() {
		if err := db.Close(); err != nil {
			t.Error(err)
		}
	})
	ctx := context.Background()
	if err := Migrate(ctx, db, migrations.FS); err != nil {
		t.Fatal(err)
	}
	// A second run must be a no-op.
	if err := Migrate(ctx, db, migrations.FS); err != nil {
		t.Fatalf("re-migrate: %v", err)
	}
	return New(db)
}

func testLetter(sender uint32, text string) []byte {
	b := make([]byte, 0x100)
	binary.LittleEndian.PutUint32(b[0:], sender)
	binary.LittleEndian.PutUint32(b[4:], 0xffffffff)
	binary.LittleEndian.PutUint32(b[8:], 850)
	copy(b[0x10:], "melonDS")
	copy(b[0x30:], text)
	return b
}

func TestMailFlow(t *testing.T) {
	ctx := context.Background()
	tests := []struct {
		name  string
		posts []struct {
			from, to uint32
			text     string
		}
		reader   uint32
		wantText []string
	}{
		{name: "empty inbox", reader: 572},
		{name: "oldest first", posts: []struct {
			from, to uint32
			text     string
		}{{572, 573, "one"}, {572, 573, "two"}, {574, 573, "three"}}, reader: 573, wantText: []string{"one", "two", "three"}},
		{name: "other inboxes untouched", posts: []struct {
			from, to uint32
			text     string
		}{{572, 573, "for 573"}, {573, 572, "for 572"}}, reader: 572, wantText: []string{"for 572"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := openTest(t)
			for _, p := range tt.posts {
				if err := s.Post(ctx, title.FF3, 1, p.from, p.to, testLetter(p.from, p.text)); err != nil {
					t.Fatal(err)
				}
			}
			n, err := s.Pending(ctx, title.FF3, 1, tt.reader)
			if err != nil {
				t.Fatal(err)
			}
			if n != len(tt.wantText) {
				t.Fatalf("pending %d, want %d", n, len(tt.wantText))
			}
			for _, want := range tt.wantText {
				got, ok, err := s.Take(ctx, title.FF3, 1, tt.reader)
				if err != nil || !ok {
					t.Fatalf("take: ok=%v err=%v", ok, err)
				}
				if !bytes.HasPrefix(got[0x30:], []byte(want+"\x00")) {
					t.Errorf("got text %q, want %q", got[0x30:0x40], want)
				}
			}
			if _, ok, err := s.Take(ctx, title.FF3, 1, tt.reader); ok || err != nil {
				t.Errorf("inbox not empty after taking all: ok=%v err=%v", ok, err)
			}
		})
	}
}

func TestHiddenLettersAreNotDelivered(t *testing.T) {
	ctx := context.Background()
	s := openTest(t)
	if err := s.Post(ctx, title.FF3, 1, 572, 573, testLetter(572, "hide me")); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.ExecContext(ctx, `UPDATE letters SET hidden = 1`); err != nil {
		t.Fatal(err)
	}
	if n, err := s.Pending(ctx, title.FF3, 1, 573); err != nil || n != 0 {
		t.Errorf("pending %d, %v", n, err)
	}
}

func TestSeePlayer(t *testing.T) {
	ctx := context.Background()
	s := openTest(t)
	for _, l := range []struct {
		title uint32
		addr  string
	}{{1004, "1.2.3.4:1"}, {1015, "5.6.7.8:2"}} {
		if err := s.SeePlayer(ctx, 572, l.title, l.addr); err != nil {
			t.Fatal(err)
		}
	}
	var (
		logins int
		addr   string
		title  uint32
	)
	if err := s.db.QueryRowContext(ctx, `SELECT logins, last_addr, title_id FROM players WHERE profile_id = 572`).Scan(&logins, &addr, &title); err != nil {
		t.Fatal(err)
	}
	if logins != 2 || addr != "5.6.7.8:2" || title != 1015 {
		t.Errorf("logins %d addr %q title %d", logins, addr, title)
	}
}

func TestPurgeDelivered(t *testing.T) {
	ctx := context.Background()
	s := openTest(t)
	clock := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	s.now = func() time.Time { return clock }
	for _, text := range []string{"old", "new", "unread"} {
		if err := s.Post(ctx, title.FF3, 1, 572, 573, testLetter(572, text)); err != nil {
			t.Fatal(err)
		}
	}
	if _, _, err := s.Take(ctx, title.FF3, 1, 573); err != nil { // "old", delivered Dec 1
		t.Fatal(err)
	}
	clock = clock.Add(10 * 24 * time.Hour)
	if _, _, err := s.Take(ctx, title.FF3, 1, 573); err != nil { // "new", delivered Dec 11
		t.Fatal(err)
	}
	n, err := s.PurgeDelivered(ctx, clock.Add(-24*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Errorf("purged %d, want 1", n)
	}
	var left int
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM letters`).Scan(&left); err != nil {
		t.Fatal(err)
	}
	if left != 2 {
		t.Errorf("%d letters left, want 2", left)
	}
}

func TestMailboxesAreSeparate(t *testing.T) {
	ctx := context.Background()
	s := openTest(t)
	item := bytes.Repeat([]byte{0xAB}, 0x20) // not an FF3 letter: stored undecoded
	posts := []struct {
		game title.Game
		box  uint32
		data []byte
	}{
		{title.FF3, 1, testLetter(572, "ff3")},
		{title.RoF, 1, item},
		{title.RoF, 2, item},
		{title.RoF, 2, item},
	}
	for _, p := range posts {
		if err := s.Post(ctx, p.game, p.box, 572, 573, p.data); err != nil {
			t.Fatalf("post %s box %d: %v", p.game, p.box, err)
		}
	}
	tests := []struct {
		game title.Game
		box  uint32
		want int
	}{
		{title.FF3, 1, 1},
		{title.FF3, 2, 0},
		{title.RoF, 1, 1},
		{title.RoF, 2, 2},
		{title.RoF, 3, 0},
	}
	for _, tt := range tests {
		n, err := s.Pending(ctx, tt.game, tt.box, 573)
		if err != nil || n != tt.want {
			t.Errorf("%s box %d: pending %d, %v; want %d", tt.game, tt.box, n, err, tt.want)
		}
	}
	got, ok, err := s.Take(ctx, title.RoF, 2, 573)
	if err != nil || !ok || !bytes.Equal(got, item) {
		t.Errorf("take: % x, %v, %v", got, ok, err)
	}
	if err := s.Post(ctx, title.FF3, 1, 572, 573, item); err == nil {
		t.Error("short FF3 letter accepted")
	}
}

func TestMigrationKeepsLettersInFF3Box1(t *testing.T) {
	ctx := context.Background()
	db, err := sql.Open("sqlite", DSN(":memory:"))
	if err != nil {
		t.Fatal(err)
	}
	Configure(db)
	t.Cleanup(func() {
		if err := db.Close(); err != nil {
			t.Error(err)
		}
	})
	initial := fstest.MapFS{}
	for _, name := range []string{"0001_init.sql", "0002_player_title.sql"} {
		b, err := fs.ReadFile(migrations.FS, name)
		if err != nil {
			t.Fatal(err)
		}
		initial[name] = &fstest.MapFile{Data: b}
	}
	if err := Migrate(ctx, db, initial); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, `
		INSERT INTO letters (sender_id, recipient_id, kind, sender_name, body_text, payload, uploaded_at)
		VALUES (572, 573, 850, '', '', x'00', '2026-12-01T00:00:00.000000000Z')`); err != nil {
		t.Fatal(err)
	}
	if err := Migrate(ctx, db, migrations.FS); err != nil {
		t.Fatal(err)
	}
	if n, err := New(db).Pending(ctx, title.FF3, 1, 573); err != nil || n != 1 {
		t.Errorf("pending %d, %v", n, err)
	}
}
