// Package store keeps players and letters in SQLite.
package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/littlejug7964/mognetgo/internal/letter"
	"github.com/littlejug7964/mognetgo/internal/title"
)

// DSN returns a modernc.org/sqlite DSN for path with the pragmas every
// connection needs. Use ":memory:" for an in-memory database.
func DSN(path string) string {
	q := url.Values{}
	q.Add("_pragma", "busy_timeout(5000)")
	q.Add("_pragma", "foreign_keys(1)")
	if path != ":memory:" {
		q.Add("_pragma", "journal_mode(WAL)")
	}
	q.Add("_txlock", "immediate")
	return "file:" + path + "?" + q.Encode()
}

// Configure sets connection limits. SQLite has a single writer, and an
// in-memory database exists only on its one connection.
func Configure(db *sql.DB) {
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)
	db.SetConnMaxLifetime(0)
}

// Migrate applies the migrations in fsys (files *.sql, in name order) that
// haven't been applied yet, each in its own transaction.
func Migrate(ctx context.Context, db *sql.DB, fsys fs.FS) error {
	if _, err := db.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS schema_migrations (
		version    TEXT PRIMARY KEY,
		applied_at TEXT NOT NULL
	)`); err != nil {
		return fmt.Errorf("create schema_migrations: %w", err)
	}
	names, err := fs.Glob(fsys, "*.sql")
	if err != nil {
		return fmt.Errorf("list migrations: %w", err)
	}
	slices.Sort(names)
	for _, name := range names {
		version := strings.TrimSuffix(name, ".sql")
		var one int
		err := db.QueryRowContext(ctx, `SELECT 1 FROM schema_migrations WHERE version = ?`, version).Scan(&one)
		if err == nil {
			continue
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("check migration %s: %w", version, err)
		}
		script, err := fs.ReadFile(fsys, name)
		if err != nil {
			return fmt.Errorf("read migration %s: %w", name, err)
		}
		if err := applyMigration(ctx, db, version, string(script)); err != nil {
			return err
		}
	}
	return nil
}

func applyMigration(ctx context.Context, db *sql.DB, version, script string) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin migration %s: %w", version, err)
	}
	defer func() {
		// Rollback after a successful Commit returns ErrTxDone, which is
		// expected; on the error paths the original error is reported.
		_ = tx.Rollback()
	}()
	if _, err := tx.ExecContext(ctx, script); err != nil {
		return fmt.Errorf("apply migration %s: %w", version, err)
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO schema_migrations (version, applied_at) VALUES (?, ?)`,
		version, time.Now().UTC().Format(timeFormat)); err != nil {
		return fmt.Errorf("record migration %s: %w", version, err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit migration %s: %w", version, err)
	}
	return nil
}

// timeFormat is fixed-width, so timestamps compare correctly as text.
const timeFormat = "2006-01-02T15:04:05.000000000Z"

// Store is the SQLite repository.
type Store struct {
	db  *sql.DB
	now func() time.Time
}

// New returns a store over a migrated database.
func New(db *sql.DB) *Store {
	return &Store{db: db, now: time.Now}
}

func (s *Store) timestamp() string { return s.now().UTC().Format(timeFormat) }

// SeePlayer records a login.
func (s *Store) SeePlayer(ctx context.Context, profileID, titleID uint32, addr string) error {
	now := s.timestamp()
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO players (profile_id, first_seen, last_seen, last_addr, logins, title_id)
		VALUES (?, ?, ?, ?, 1, ?)
		ON CONFLICT (profile_id) DO UPDATE SET
			last_seen = excluded.last_seen,
			last_addr = excluded.last_addr,
			logins    = players.logins + 1,
			title_id  = excluded.title_id`,
		profileID, now, now, addr, titleID)
	if err != nil {
		return fmt.Errorf("upsert player %d: %w", profileID, err)
	}
	return nil
}

// Pending counts the undelivered, visible letters in one of a player's
// mailboxes.
func (s *Store) Pending(ctx context.Context, game title.Game, box, profileID uint32) (int, error) {
	var n int
	err := s.db.QueryRowContext(ctx, `
		SELECT COUNT(*) FROM letters
		WHERE game = ? AND recipient_id = ? AND box = ? AND delivered_at IS NULL AND hidden = 0`,
		game, profileID, box).Scan(&n)
	if err != nil {
		return 0, fmt.Errorf("count %s box %d letters for %d: %w", game, box, profileID, err)
	}
	return n, nil
}

// Take returns the oldest undelivered, visible letter in one of a player's
// mailboxes and marks it delivered.
func (s *Store) Take(ctx context.Context, game title.Game, box, profileID uint32) ([]byte, bool, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, false, fmt.Errorf("begin take: %w", err)
	}
	defer func() {
		// ErrTxDone after Commit is expected; errors are reported below.
		_ = tx.Rollback()
	}()
	var (
		id      int64
		payload []byte
	)
	err = tx.QueryRowContext(ctx, `
		SELECT id, payload FROM letters
		WHERE game = ? AND recipient_id = ? AND box = ? AND delivered_at IS NULL AND hidden = 0
		ORDER BY id LIMIT 1`, game, profileID, box).Scan(&id, &payload)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, fmt.Errorf("select %s box %d letter for %d: %w", game, box, profileID, err)
	}
	if _, err := tx.ExecContext(ctx, `UPDATE letters SET delivered_at = ? WHERE id = ?`, s.timestamp(), id); err != nil {
		return nil, false, fmt.Errorf("mark letter %d delivered: %w", id, err)
	}
	if err := tx.Commit(); err != nil {
		return nil, false, fmt.Errorf("commit take: %w", err)
	}
	return payload, true, nil
}

// Post queues a letter in a mailbox of the recipient. Only FF3 letters are
// decoded; other payloads are stored as they are.
func (s *Store) Post(ctx context.Context, game title.Game, box, from, to uint32, payload []byte) error {
	var l letter.Letter
	if game == title.FF3 {
		var err error
		if l, err = letter.Decode(payload); err != nil {
			return fmt.Errorf("decode letter: %w", err)
		}
	}
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO letters (game, box, sender_id, recipient_id, kind, sender_name, body_text, payload, uploaded_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		game, box, from, to, l.Kind, l.Name, l.Text, payload, s.timestamp())
	if err != nil {
		return fmt.Errorf("insert letter %d -> %d: %w", from, to, err)
	}
	return nil
}

// PurgeDelivered deletes letters delivered before cutoff and returns how
// many were removed.
func (s *Store) PurgeDelivered(ctx context.Context, cutoff time.Time) (int64, error) {
	res, err := s.db.ExecContext(ctx, `DELETE FROM letters WHERE delivered_at IS NOT NULL AND delivered_at < ?`,
		cutoff.UTC().Format(timeFormat))
	if err != nil {
		return 0, fmt.Errorf("purge letters: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return 0, fmt.Errorf("purge letters: %w", err)
	}
	return n, nil
}
