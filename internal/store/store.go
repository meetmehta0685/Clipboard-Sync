// Package store keeps clip history in SQLite. Contents are encrypted with a
// key only this device has, so the file alone reveals nothing but metadata.
package store

import (
	"bytes"
	"database/sql"
	"fmt"
	"strings"
	"time"
	"unicode"

	_ "modernc.org/sqlite" // the "sqlite" driver

	"github.com/meetmehta0685/Clipboard-Sync/internal/crypto"
	"github.com/meetmehta0685/Clipboard-Sync/internal/protocol"
)

// Clip is one history entry.
type Clip struct {
	ID      string
	Origin  string // device ID
	Type    string
	Created time.Time // when it was copied
	Data    []byte
}

// Preview describes the clip in at most n characters or so. They are printable,
// since a clip could otherwise send commands to the terminal it is listed in.
func (c Clip) Preview(n int) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return '\uFFFD'
		}
		return r
	}, c.preview(n))
}

func (c Clip) preview(n int) string {
	switch c.Type {
	case protocol.Text:
		s := []rune(strings.Join(strings.Fields(string(c.Data)), " "))
		if len(s) > n {
			return string(s[:n]) + "…"
		}
		return string(s)
	case protocol.File:
		name, body, _ := bytes.Cut(c.Data, []byte{0})
		return fmt.Sprintf("[file %s, %d bytes]", name, len(body))
	default:
		return fmt.Sprintf("[%s, %d bytes]", c.Type, len(c.Data))
	}
}

// Store is the history database.
type Store struct {
	db  *sql.DB
	key []byte
}

// Open opens or creates the database at path.
func Open(path string, key []byte) (*Store, error) {
	db, err := sql.Open("sqlite", path)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	if _, err := db.Exec(`CREATE TABLE IF NOT EXISTS clips (
		id      TEXT PRIMARY KEY,
		origin  TEXT NOT NULL,
		type    TEXT NOT NULL,
		created INTEGER NOT NULL,
		data    BLOB NOT NULL
	);
	CREATE INDEX IF NOT EXISTS newest ON clips (created)`); err != nil {
		db.Close()
		return nil, err
	}
	return &Store{db: db, key: key}, nil
}

// Close closes the database.
func (s *Store) Close() error { return s.db.Close() }

// Add inserts a clip.
func (s *Store) Add(c Clip) error {
	_, err := s.db.Exec(`INSERT INTO clips (id, origin, type, created, data) VALUES (?, ?, ?, ?, ?)`,
		c.ID, c.Origin, c.Type, c.Created.UnixMilli(), crypto.Seal(s.key, c.Data, []byte(c.ID)))
	return err
}

// Has reports whether there is a clip with exactly this ID.
func (s *Store) Has(id string) bool {
	return s.db.QueryRow(`SELECT 1 FROM clips WHERE id = ?`, id).Scan(new(int)) == nil
}

const newestFirst = ` ORDER BY created DESC, rowid DESC`

// Get returns the newest clip whose ID starts with prefix.
func (s *Store) Get(prefix string) (Clip, error) {
	clips, err := s.query(1, "", `WHERE substr(id, 1, length(?1)) = ?1`, prefix)
	if err == nil && len(clips) == 0 {
		err = fmt.Errorf("no clip with ID %q", prefix)
	}
	if err != nil {
		return Clip{}, err
	}
	return clips[0], nil
}

// List returns up to limit clips, newest first. With search, it returns only
// text clips that contain it, ignoring case.
func (s *Store) List(limit int, search string) ([]Clip, error) {
	if search == "" {
		return s.query(limit, "", "")
	}
	return s.query(limit, strings.ToLower(search), `WHERE type = ?`, protocol.Text)
}

func (s *Store) query(limit int, search, where string, args ...any) ([]Clip, error) {
	rows, err := s.db.Query(`SELECT id, origin, type, created, data FROM clips `+where+newestFirst, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var clips []Clip
	for len(clips) < limit && rows.Next() {
		var c Clip
		var created int64
		var sealed []byte
		if err := rows.Scan(&c.ID, &c.Origin, &c.Type, &created, &sealed); err != nil {
			return nil, err
		}
		if c.Data, err = crypto.Open(s.key, sealed, []byte(c.ID)); err != nil {
			return nil, fmt.Errorf("history entry %s: %w", c.ID, err)
		}
		// The contents are encrypted, so SQL can't do the searching.
		if search != "" && !strings.Contains(strings.ToLower(string(c.Data)), search) {
			continue
		}
		c.Created = time.UnixMilli(created)
		clips = append(clips, c)
	}
	return clips, rows.Err()
}

// Prune deletes clips created before cutoff, and the oldest ones beyond limit
// (0 for no limit).
func (s *Store) Prune(limit uint, cutoff time.Time) error {
	if limit > 0 {
		if _, err := s.db.Exec(`DELETE FROM clips WHERE id NOT IN (SELECT id FROM clips`+newestFirst+` LIMIT ?)`, limit); err != nil {
			return err
		}
	}
	_, err := s.db.Exec(`DELETE FROM clips WHERE created < ?`, cutoff.UnixMilli())
	return err
}

// Clear deletes all history.
func (s *Store) Clear() error {
	_, err := s.db.Exec(`DELETE FROM clips`)
	return err
}
