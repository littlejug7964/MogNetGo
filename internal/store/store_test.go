package store

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/binary"
	"testing"
	"time"

	_ "modernc.org/sqlite"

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
				if err := s.Post(ctx, p.from, p.to, testLetter(p.from, p.text)); err != nil {
					t.Fatal(err)
				}
			}
			n, err := s.Pending(ctx, tt.reader)
			if err != nil {
				t.Fatal(err)
			}
			if n != len(tt.wantText) {
				t.Fatalf("pending %d, want %d", n, len(tt.wantText))
			}
			for _, want := range tt.wantText {
				got, ok, err := s.Take(ctx, tt.reader)
				if err != nil || !ok {
					t.Fatalf("take: ok=%v err=%v", ok, err)
				}
				if !bytes.HasPrefix(got[0x30:], []byte(want+"\x00")) {
					t.Errorf("got text %q, want %q", got[0x30:0x40], want)
				}
			}
			if _, ok, err := s.Take(ctx, tt.reader); ok || err != nil {
				t.Errorf("inbox not empty after taking all: ok=%v err=%v", ok, err)
			}
		})
	}
}

func TestHiddenLettersAreNotDelivered(t *testing.T) {
	ctx := context.Background()
	s := openTest(t)
	if err := s.Post(ctx, 572, 573, testLetter(572, "hide me")); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.ExecContext(ctx, `UPDATE letters SET hidden = 1`); err != nil {
		t.Fatal(err)
	}
	if n, err := s.Pending(ctx, 573); err != nil || n != 0 {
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
		if err := s.Post(ctx, 572, 573, testLetter(572, text)); err != nil {
			t.Fatal(err)
		}
	}
	if _, _, err := s.Take(ctx, 573); err != nil { // "old", delivered Dec 1
		t.Fatal(err)
	}
	clock = clock.Add(10 * 24 * time.Hour)
	if _, _, err := s.Take(ctx, 573); err != nil { // "new", delivered Dec 11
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
