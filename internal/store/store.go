// Package store is the SQLite persistence layer.
package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	_ "modernc.org/sqlite"

	"github.com/mariodragut/whatsapp-chat/internal/domain"
)

// ErrNotFound is returned when a row does not exist.
var ErrNotFound = errors.New("store: not found")

type Store struct{ db *sql.DB }

const schema = `
CREATE TABLE IF NOT EXISTS requests (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  requester TEXT NOT NULL, item TEXT NOT NULL, site TEXT NOT NULL DEFAULT '',
  qty INTEGER NOT NULL DEFAULT 0, in_stock INTEGER NOT NULL DEFAULT 0, to_buy INTEGER NOT NULL DEFAULT 0,
  state TEXT NOT NULL, decided_by TEXT NOT NULL DEFAULT '',
  created_at TEXT NOT NULL, updated_at TEXT NOT NULL
);
CREATE TABLE IF NOT EXISTS last_inbound (phone TEXT PRIMARY KEY, at TEXT NOT NULL);
CREATE TABLE IF NOT EXISTS processed (msg_id TEXT PRIMARY KEY);
CREATE TABLE IF NOT EXISTS queue (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  phone TEXT NOT NULL, msg TEXT NOT NULL, created_at TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS queue_phone ON queue(phone, id);
CREATE TABLE IF NOT EXISTS conv (phone TEXT PRIMARY KEY, state TEXT NOT NULL);
CREATE TABLE IF NOT EXISTS events (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  at TEXT NOT NULL, kind TEXT NOT NULL, detail TEXT NOT NULL
);
`

const tsFmt = time.RFC3339Nano

func ts(t time.Time) string { return t.UTC().Format(tsFmt) }

func parseTS(s string) time.Time {
	t, _ := time.Parse(tsFmt, s)
	return t.UTC()
}

// Open opens (creating directory and schema as needed) the database at path.
func Open(path string) (*Store, error) {
	if path != ":memory:" {
		if dir := filepath.Dir(path); dir != "" && dir != "." {
			if err := os.MkdirAll(dir, 0o755); err != nil {
				return nil, err
			}
		}
	}
	db, err := sql.Open("sqlite", path)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	if _, err := db.Exec(schema); err != nil {
		db.Close()
		return nil, fmt.Errorf("store: schema: %w", err)
	}
	return &Store{db: db}, nil
}

func (s *Store) Close() error { return s.db.Close() }

func (s *Store) CreateRequest(ctx context.Context, r *domain.Request) error {
	now := time.Now().UTC()
	res, err := s.db.ExecContext(ctx,
		`INSERT INTO requests(requester,item,site,qty,in_stock,to_buy,state,decided_by,created_at,updated_at)
		 VALUES(?,?,?,?,?,?,?,?,?,?)`,
		r.Requester, r.Item, r.Site, r.Qty, r.InStock, r.ToBuy, string(r.State), r.DecidedBy, ts(now), ts(now))
	if err != nil {
		return err
	}
	id, err := res.LastInsertId()
	if err != nil {
		return err
	}
	r.ID, r.CreatedAt, r.UpdatedAt = id, now, now
	return nil
}

const reqCols = `id,requester,item,site,qty,in_stock,to_buy,state,decided_by,created_at,updated_at`

type scanner interface{ Scan(...any) error }

func scanRequest(sc scanner) (domain.Request, error) {
	var r domain.Request
	var state, c, u string
	err := sc.Scan(&r.ID, &r.Requester, &r.Item, &r.Site, &r.Qty, &r.InStock, &r.ToBuy, &state, &r.DecidedBy, &c, &u)
	if err != nil {
		return r, err
	}
	r.State = domain.RequestState(state)
	r.CreatedAt, r.UpdatedAt = parseTS(c), parseTS(u)
	return r, nil
}

func (s *Store) GetRequest(ctx context.Context, id int64) (domain.Request, error) {
	r, err := scanRequest(s.db.QueryRowContext(ctx, `SELECT `+reqCols+` FROM requests WHERE id=?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return domain.Request{}, ErrNotFound
	}
	return r, err
}

func (s *Store) UpdateRequest(ctx context.Context, r domain.Request) error {
	res, err := s.db.ExecContext(ctx,
		`UPDATE requests SET requester=?,item=?,site=?,qty=?,in_stock=?,to_buy=?,state=?,decided_by=?,updated_at=? WHERE id=?`,
		r.Requester, r.Item, r.Site, r.Qty, r.InStock, r.ToBuy, string(r.State), r.DecidedBy, ts(time.Now()), r.ID)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return ErrNotFound
	}
	return nil
}

// DecideRequest atomically moves a request from awaiting_approval to `to`.
// ok is false when it was already decided; the current row is returned either way.
func (s *Store) DecideRequest(ctx context.Context, id int64, to domain.RequestState, by string) (domain.Request, bool, error) {
	res, err := s.db.ExecContext(ctx,
		`UPDATE requests SET state=?,decided_by=?,updated_at=? WHERE id=? AND state=?`,
		string(to), by, ts(time.Now()), id, string(domain.StateAwaiting))
	if err != nil {
		return domain.Request{}, false, err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return domain.Request{}, false, err
	}
	r, err := s.GetRequest(ctx, id)
	if err != nil {
		return domain.Request{}, false, err
	}
	return r, n == 1, nil
}

func (s *Store) ListRequests(ctx context.Context, requester string) ([]domain.Request, error) {
	q := `SELECT ` + reqCols + ` FROM requests`
	var args []any
	if requester != "" {
		q += ` WHERE requester=?`
		args = append(args, requester)
	}
	q += ` ORDER BY id DESC`
	rows, err := s.db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []domain.Request
	for rows.Next() {
		r, err := scanRequest(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// SetLastInbound records an inbound message time. It never moves the time
// backwards, so a late or replayed webhook cannot shrink an open window.
// RFC3339Nano trims trailing zeros, so the stored TEXT is not safely ordered
// lexically; the comparison happens in Go inside a transaction.
func (s *Store) SetLastInbound(ctx context.Context, phone string, at time.Time) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var cur string
	err = tx.QueryRowContext(ctx, `SELECT at FROM last_inbound WHERE phone=?`, phone).Scan(&cur)
	switch {
	case errors.Is(err, sql.ErrNoRows):
	case err != nil:
		return err
	case !at.UTC().After(parseTS(cur)):
		return tx.Commit() // not newer: keep the stored time
	}
	if _, err := tx.ExecContext(ctx,
		`INSERT INTO last_inbound(phone,at) VALUES(?,?) ON CONFLICT(phone) DO UPDATE SET at=excluded.at`,
		phone, ts(at)); err != nil {
		return err
	}
	return tx.Commit()
}

// ForceLastInbound sets the last inbound time unconditionally, even to an
// older time. The dashboard's "age" action uses it to close a window on purpose.
func (s *Store) ForceLastInbound(ctx context.Context, phone string, at time.Time) error {
	_, err := s.db.ExecContext(ctx,
		`INSERT INTO last_inbound(phone,at) VALUES(?,?) ON CONFLICT(phone) DO UPDATE SET at=excluded.at`,
		phone, ts(at))
	return err
}

func (s *Store) LastInbound(ctx context.Context, phone string) (time.Time, bool, error) {
	var at string
	err := s.db.QueryRowContext(ctx, `SELECT at FROM last_inbound WHERE phone=?`, phone).Scan(&at)
	if errors.Is(err, sql.ErrNoRows) {
		return time.Time{}, false, nil
	}
	if err != nil {
		return time.Time{}, false, err
	}
	return parseTS(at), true, nil
}

// MarkProcessed returns true the first time msgID is seen.
func (s *Store) MarkProcessed(ctx context.Context, msgID string) (bool, error) {
	res, err := s.db.ExecContext(ctx, `INSERT OR IGNORE INTO processed(msg_id) VALUES(?)`, msgID)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n == 1, err
}

func (s *Store) Enqueue(ctx context.Context, m domain.Outbound) error {
	b, err := json.Marshal(m)
	if err != nil {
		return err
	}
	_, err = s.db.ExecContext(ctx, `INSERT INTO queue(phone,msg,created_at) VALUES(?,?,?)`, m.To, string(b), ts(time.Now()))
	return err
}

// TakeQueue returns and deletes all queued messages for phone, FIFO.
func (s *Store) TakeQueue(ctx context.Context, phone string) ([]domain.Outbound, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	rows, err := tx.QueryContext(ctx, `SELECT msg FROM queue WHERE phone=? ORDER BY id`, phone)
	if err != nil {
		return nil, err
	}
	var out []domain.Outbound
	for rows.Next() {
		var js string
		var m domain.Outbound
		if err := rows.Scan(&js); err != nil {
			rows.Close()
			return nil, err
		}
		if err := json.Unmarshal([]byte(js), &m); err != nil {
			rows.Close()
			return nil, err
		}
		out = append(out, m)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, err
	}
	rows.Close()
	if _, err := tx.ExecContext(ctx, `DELETE FROM queue WHERE phone=?`, phone); err != nil {
		return nil, err
	}
	return out, tx.Commit()
}

type QueuedMsg struct {
	ID        int64
	To        string
	Msg       domain.Outbound
	CreatedAt time.Time
}

func (s *Store) ListQueue(ctx context.Context) ([]QueuedMsg, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id,phone,msg,created_at FROM queue ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []QueuedMsg
	for rows.Next() {
		var q QueuedMsg
		var js, c string
		if err := rows.Scan(&q.ID, &q.To, &js, &c); err != nil {
			return nil, err
		}
		if err := json.Unmarshal([]byte(js), &q.Msg); err != nil {
			return nil, err
		}
		q.CreatedAt = parseTS(c)
		out = append(out, q)
	}
	return out, rows.Err()
}

func (s *Store) SaveConv(ctx context.Context, phone, stateJSON string) error {
	_, err := s.db.ExecContext(ctx,
		`INSERT INTO conv(phone,state) VALUES(?,?) ON CONFLICT(phone) DO UPDATE SET state=excluded.state`,
		phone, stateJSON)
	return err
}

// LoadConv returns "" if there is no saved state.
func (s *Store) LoadConv(ctx context.Context, phone string) (string, error) {
	var st string
	err := s.db.QueryRowContext(ctx, `SELECT state FROM conv WHERE phone=?`, phone).Scan(&st)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return st, err
}

type Event struct {
	At           time.Time
	Kind, Detail string
}

func (s *Store) LogEvent(ctx context.Context, kind, detail string) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO events(at,kind,detail) VALUES(?,?,?)`, ts(time.Now()), kind, detail)
	return err
}

// RecentEvents returns up to n events, newest first.
func (s *Store) RecentEvents(ctx context.Context, n int) ([]Event, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT at,kind,detail FROM events ORDER BY id DESC LIMIT ?`, n)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Event
	for rows.Next() {
		var e Event
		var at string
		if err := rows.Scan(&at, &e.Kind, &e.Detail); err != nil {
			return nil, err
		}
		e.At = parseTS(at)
		out = append(out, e)
	}
	return out, rows.Err()
}
