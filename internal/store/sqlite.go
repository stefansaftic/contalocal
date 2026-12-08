package store

import (
	"database/sql"
	"encoding/json"
	"os"
	"path/filepath"

	_ "modernc.org/sqlite" // pure-Go driver, no cgo
)

// SQLite is a persistent Store backed by a single database file.
type SQLite struct{ db *sql.DB }

// OpenSQLite opens (and creates if needed) <dir>/contalocal.db.
func OpenSQLite(dir string) (*SQLite, error) {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	db, err := sql.Open("sqlite", "file:"+filepath.Join(dir, "contalocal.db")+"?_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)")
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1) // serialises writes, plenty for a local emulator
	for _, q := range []string{
		`CREATE TABLE IF NOT EXISTS docs (
			seq INTEGER PRIMARY KEY AUTOINCREMENT,
			coll TEXT NOT NULL, id TEXT NOT NULL, body TEXT NOT NULL,
			UNIQUE(coll, id))`,
		`CREATE TABLE IF NOT EXISTS counters (coll TEXT PRIMARY KEY, n INTEGER NOT NULL)`,
	} {
		if _, err := db.Exec(q); err != nil {
			db.Close()
			return nil, err
		}
	}
	return &SQLite{db: db}, nil
}

func (s *SQLite) NextID(coll string) (int64, error) {
	var n int64
	err := s.db.QueryRow(
		`INSERT INTO counters(coll, n) VALUES(?, 1)
		 ON CONFLICT(coll) DO UPDATE SET n = n + 1 RETURNING n`, coll).Scan(&n)
	return n, err
}

func (s *SQLite) Put(coll, id string, doc Doc) error {
	b, err := json.Marshal(doc)
	if err != nil {
		return err
	}
	_, err = s.db.Exec(
		`INSERT INTO docs(coll, id, body) VALUES(?, ?, ?)
		 ON CONFLICT(coll, id) DO UPDATE SET body = excluded.body`, coll, id, string(b))
	return err
}

func (s *SQLite) Get(coll, id string) (Doc, bool, error) {
	var body string
	err := s.db.QueryRow(`SELECT body FROM docs WHERE coll = ? AND id = ?`, coll, id).Scan(&body)
	if err == sql.ErrNoRows {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	var d Doc
	return d, true, json.Unmarshal([]byte(body), &d)
}

func (s *SQLite) Delete(coll, id string) (bool, error) {
	res, err := s.db.Exec(`DELETE FROM docs WHERE coll = ? AND id = ?`, coll, id)
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n > 0, nil
}

func (s *SQLite) List(coll string) ([]Doc, error) {
	rows, err := s.db.Query(`SELECT body FROM docs WHERE coll = ? ORDER BY seq`, coll)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Doc{}
	for rows.Next() {
		var body string
		if err := rows.Scan(&body); err != nil {
			return nil, err
		}
		var d Doc
		if err := json.Unmarshal([]byte(body), &d); err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

func (s *SQLite) Reset() error {
	for _, q := range []string{`DELETE FROM docs`, `DELETE FROM counters`} {
		if _, err := s.db.Exec(q); err != nil {
			return err
		}
	}
	return nil
}

func (s *SQLite) Close() error { return s.db.Close() }
