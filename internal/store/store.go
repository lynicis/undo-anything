package store

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"syscall"

	_ "modernc.org/sqlite"
	"undoanything/internal/domain"
)

// State and its segment footprints form a single versioned aggregate. Immutable
// operations and expirable caches have separate lifetimes.
const schema = `BEGIN IMMEDIATE;
CREATE TABLE state (id INTEGER PRIMARY KEY CHECK(id=1), data BLOB NOT NULL);
CREATE TABLE operations (revision INTEGER PRIMARY KEY, id TEXT UNIQUE NOT NULL, data BLOB NOT NULL, created INTEGER NOT NULL DEFAULT(unixepoch()));
CREATE TABLE cache (kind TEXT NOT NULL, id TEXT NOT NULL, data BLOB NOT NULL, created INTEGER NOT NULL DEFAULT(unixepoch()), PRIMARY KEY(kind,id));
PRAGMA user_version=1;
COMMIT;`

type Store struct {
	db   *sql.DB
	lock *os.File
}

func Open(dir string, init bool) (*Store, error) {
	if init {
		if err := os.Mkdir(dir, 0700); err != nil && !os.IsExist(err) {
			return nil, err
		}
	}
	fi, err := os.Lstat(dir)
	if err != nil || !fi.IsDir() {
		return nil, errors.New("missing or invalid metadata directory; run undoanything init")
	}
	path := filepath.Join(dir, "metadata.db")
	for _, suffix := range []string{"", "-journal", "-wal", "-shm"} {
		info, err := os.Lstat(path + suffix)
		if os.IsNotExist(err) && (suffix != "" || init) {
			continue
		}
		if err != nil {
			return nil, err
		}
		if !info.Mode().IsRegular() {
			return nil, errors.New("invalid database path")
		}
	}
	f, err := os.OpenFile(filepath.Join(dir, "lock"), os.O_CREATE|os.O_RDWR|syscall.O_NOFOLLOW, 0600)
	if err != nil {
		return nil, err
	}
	s := &Store{lock: f}
	if err = syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		f.Close()
		return nil, fmt.Errorf("repository locked: %w", err)
	}
	u := url.URL{Scheme: "file", Path: path, RawQuery: "_pragma=synchronous(FULL)"}
	s.db, err = sql.Open("sqlite", u.String())
	if err != nil {
		f.Close()
		return nil, err
	}
	s.db.SetMaxOpenConns(1)
	var version int
	if err = s.db.QueryRow("PRAGMA user_version").Scan(&version); err == nil {
		switch {
		case version == 0 && init:
			_, err = s.db.Exec(schema)
		case version != 1:
			err = fmt.Errorf("unknown metadata version %d", version)
		}
	}
	if err != nil {
		s.Close()
		return nil, err
	}
	return s, nil
}
func (s *Store) Close() { s.db.Close(); s.lock.Close() }

func (s *Store) State() (domain.State, error) {
	var b []byte
	var state domain.State
	err := s.db.QueryRow("SELECT data FROM state WHERE id=1").Scan(&b)
	if err == nil {
		err = json.Unmarshal(b, &state)
	} else if errors.Is(err, sql.ErrNoRows) {
		err = nil
	}
	if state.Features == nil {
		state.Features = map[string]domain.Feature{}
	}
	return state, err
}
func (s *Store) Record(state *domain.State, op domain.Operation) error {
	next := *state
	next.Revision++
	data, err := json.Marshal(next)
	if err != nil {
		return err
	}
	record, err := json.Marshal(op)
	if err != nil {
		return err
	}
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.Exec("INSERT INTO operations(revision,id,data) VALUES(?,?,?)", next.Revision, op.ID, record); err != nil {
		return err
	}
	if _, err := tx.Exec("INSERT OR REPLACE INTO state VALUES(1,?)", data); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	*state = next
	return nil
}
func (s *Store) History() ([]domain.Operation, error) {
	rows, err := s.db.Query("SELECT data FROM operations ORDER BY revision")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ops []domain.Operation
	for rows.Next() {
		var b []byte
		var op domain.Operation
		if err := rows.Scan(&b); err != nil {
			return nil, err
		}
		if err := json.Unmarshal(b, &op); err != nil {
			return nil, err
		}
		ops = append(ops, op)
	}
	return ops, rows.Err()
}

func (s *Store) Operation(id string) (domain.Operation, error) {
	var op domain.Operation
	var data []byte
	if err := s.db.QueryRow("SELECT data FROM operations WHERE id=?", id).Scan(&data); err != nil {
		return op, err
	}
	err := json.Unmarshal(data, &op)
	return op, err
}

func (s *Store) Put(kind, id string, value any) error {
	data, err := json.Marshal(value)
	if err != nil {
		return err
	}
	_, err = s.db.Exec("INSERT OR REPLACE INTO cache(kind,id,data) VALUES(?,?,?)", kind, id, data)
	return err
}

func (s *Store) Get(kind, id string, value any) (bool, error) {
	var data []byte
	err := s.db.QueryRow("SELECT data FROM cache WHERE kind=? AND id=?", kind, id).Scan(&data)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return true, json.Unmarshal(data, value)
}
