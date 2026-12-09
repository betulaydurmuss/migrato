package state

import (
	"context"
	"errors"
	"fmt"
	"hash/fnv"
	"strconv"
	"time"

	"github.com/betulaydurmuss/migrato/internal/migration"
	"github.com/betulaydurmuss/migrato/internal/pg"
)

// Postgres keeps the history in a table and serialises runs with a
// session advisory lock, held on the same connection that runs the SQL.
type Postgres struct {
	conn  *pg.Conn
	table string
	key   int64
	// Notices collects NOTICE messages from the last Run.
	Notices []string
}

// DefaultTable is where the history lives unless told otherwise.
const DefaultTable = "migrato_history"

// OpenPostgres connects. table may be schema-qualified.
func OpenPostgres(ctx context.Context, cfg pg.Config, table string) (*Postgres, error) {
	if table == "" {
		table = DefaultTable
	}
	c, err := pg.Connect(ctx, cfg)
	if err != nil {
		return nil, err
	}
	h := fnv.New64a()
	h.Write([]byte("migrato\x00" + cfg.Database + "\x00" + table))
	p := &Postgres{conn: c, table: table, key: int64(h.Sum64() >> 1)} //nolint:gosec // shifted into range
	c.OnNotice = func(e *pg.Error) { p.Notices = append(p.Notices, e.Message) }
	return p, nil
}

// Describe is the URL without the password, and the table.
func (p *Postgres) Describe() string {
	return p.conn.Config().String() + " (" + p.table + ")"
}

// ServerVersion is the server's version string.
func (p *Postgres) ServerVersion() string { return p.conn.Parameter("server_version") }

// LockKey is the advisory lock key, for operators who want to look.
func (p *Postgres) LockKey() int64 { return p.key }

// Close closes the connection, which also drops the lock.
func (p *Postgres) Close() error { return p.conn.Close() }

// Init creates the history table.
func (p *Postgres) Init(ctx context.Context) error {
	t := pg.QuoteIdent(p.table)
	_, err := p.conn.Exec(ctx, `CREATE TABLE IF NOT EXISTS `+t+` (
	id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
	version bigint NOT NULL,
	name text NOT NULL,
	checksum text NOT NULL,
	direction text NOT NULL CHECK (direction IN ('up', 'down')),
	applied_at timestamptz NOT NULL DEFAULT now(),
	duration_ms integer NOT NULL,
	applied_by text NOT NULL,
	host text NOT NULL
)`)
	p.Notices = nil
	return err
}

// Lock tries the advisory lock until it is free or wait runs out.
func (p *Postgres) Lock(ctx context.Context, wait time.Duration) (func() error, error) {
	start := time.Now()
	for {
		res, err := p.conn.Query(ctx, "SELECT pg_try_advisory_lock($1)", p.key)
		if err != nil {
			return nil, err
		}
		if len(res.Rows) == 1 && res.Rows[0][0] != nil && *res.Rows[0][0] == "t" {
			return func() error {
				_, err := p.conn.Query(context.Background(), "SELECT pg_advisory_unlock($1)", p.key)
				return err
			}, nil
		}
		if time.Since(start) >= wait {
			h, _ := p.Holder(ctx)
			return nil, &LockedError{Holder: h, Waited: time.Since(start)}
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(min(500*time.Millisecond, max(wait-time.Since(start), 10*time.Millisecond))):
		}
	}
}

// Holder looks the lock up in pg_locks.
func (p *Postgres) Holder(ctx context.Context) (*Holder, error) {
	hi := uint64(p.key) >> 32 //nolint:gosec // the key is positive
	lo := uint64(p.key) & 0xffffffff
	res, err := p.conn.Query(ctx, `SELECT a.pid, coalesce(a.application_name, ''), coalesce(a.usename, ''), coalesce(a.client_addr::text, ''), a.backend_start, coalesce(a.state, '')
FROM pg_locks l JOIN pg_stat_activity a ON a.pid = l.pid
WHERE l.locktype = 'advisory' AND l.granted AND l.classid::bigint = $1 AND l.objid::bigint = $2 AND l.objsubid = 1
LIMIT 1`, int64(hi), int64(lo)) //nolint:gosec // 32-bit halves
	if err != nil || len(res.Rows) == 0 {
		return nil, err
	}
	row := res.Rows[0]
	h := &Holder{App: str(row[1]), User: str(row[2]), Client: str(row[3]), State: str(row[5])}
	h.PID, _ = strconv.Atoi(str(row[0]))
	if row[4] != nil {
		h.Since, _ = pg.ParseTime(*row[4])
	}
	return h, nil
}

func str(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}

// History reads every row, oldest first. A missing table is an empty
// history.
func (p *Postgres) History(ctx context.Context) ([]Record, error) {
	res, err := p.conn.Query(ctx, `SELECT id, version, name, checksum, direction, applied_at, duration_ms, applied_by, host FROM `+pg.QuoteIdent(p.table)+` ORDER BY id`)
	if pg.IsCode(err, pg.CodeUndefinedTable) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	out := make([]Record, 0, len(res.Rows))
	for _, row := range res.Rows {
		var r Record
		r.ID, _ = strconv.ParseInt(str(row[0]), 10, 64)
		r.Version, _ = strconv.ParseInt(str(row[1]), 10, 64)
		r.Name, r.Checksum, r.Direction = str(row[2]), str(row[3]), Direction(str(row[4]))
		r.At, _ = pg.ParseTime(str(row[5]))
		ms, _ := strconv.ParseInt(str(row[6]), 10, 64)
		r.Took = time.Duration(ms) * time.Millisecond
		r.By, r.Host = str(row[7]), str(row[8])
		out = append(out, r)
	}
	return out, nil
}

func timeouts(s Step, local bool) string {
	scope := "SET "
	if local {
		scope = "SET LOCAL "
	}
	q := ""
	if s.LockTimeout > 0 {
		q += scope + "lock_timeout = " + strconv.FormatInt(s.LockTimeout.Milliseconds(), 10) + "; "
	}
	if s.StatementTimeout > 0 {
		q += scope + "statement_timeout = " + strconv.FormatInt(s.StatementTimeout.Milliseconds(), 10) + "; "
	}
	return q
}

// Run applies a step. With a transaction the section and its history
// row commit together; without one each statement commits on its own.
func (p *Postgres) Run(ctx context.Context, s Step) (Record, error) {
	p.Notices = nil
	sql, line := s.SQL()
	start := time.Now()
	if s.Migration.NoTx {
		stmts := migration.Split(sql)
		if q := timeouts(s, false); q != "" {
			if _, err := p.conn.Exec(ctx, q); err != nil {
				return Record{}, err
			}
			defer func() { _, _ = p.conn.Exec(context.Background(), "RESET lock_timeout; RESET statement_timeout") }()
		}
		for i, st := range stmts {
			if s.OnStatement != nil {
				s.OnStatement(i, len(stmts), st)
			}
			if _, err := p.conn.Exec(ctx, st.SQL); err != nil {
				return Record{}, p.stepError(s, err, st.SQL, line+st.Line-1, i)
			}
		}
		return p.record(ctx, s, time.Since(start))
	}
	if _, err := p.conn.Exec(ctx, "BEGIN; "+timeouts(s, true)); err != nil {
		p.rollback()
		return Record{}, err
	}
	if s.OnStatement != nil {
		s.OnStatement(0, 1, migration.Statement{SQL: sql, Line: 1})
	}
	if _, err := p.conn.Exec(ctx, sql); err != nil {
		p.rollback()
		return Record{}, p.stepError(s, err, sql, line, 0)
	}
	r, err := p.record(ctx, s, time.Since(start))
	if err != nil {
		p.rollback()
		return Record{}, err
	}
	if _, err := p.conn.Exec(ctx, "COMMIT"); err != nil {
		p.rollback()
		return Record{}, err
	}
	return r, nil
}

func (p *Postgres) rollback() {
	if p.conn.InTransaction() {
		_, _ = p.conn.Exec(context.Background(), "ROLLBACK")
	}
}

func (p *Postgres) stepError(s Step, err error, sql string, firstLine, done int) error {
	e := &StepError{Version: s.Migration.Version, File: s.Migration.File, Direction: s.Direction, Done: done, NoTx: s.Migration.NoTx, Err: err}
	var pe *pg.Error
	if errors.As(err, &pe) && pe.Position > 0 {
		l, c := migration.Locate(sql, pe.Position)
		e.Line, e.Column = firstLine+l-1, c
	} else {
		e.Line, e.Column = firstLine, 1
	}
	return e
}

func (p *Postgres) record(ctx context.Context, s Step, took time.Duration) (Record, error) {
	r := Record{Version: s.Migration.Version, Name: s.Migration.Name, Checksum: s.Migration.Checksum, Direction: s.Direction, Took: took, By: s.By, Host: s.Host}
	res, err := p.conn.Query(ctx, `INSERT INTO `+pg.QuoteIdent(p.table)+` (version, name, checksum, direction, duration_ms, applied_by, host) VALUES ($1, $2, $3, $4, $5, $6, $7) RETURNING id, applied_at`,
		r.Version, r.Name, r.Checksum, string(r.Direction), took.Milliseconds(), r.By, r.Host)
	if err != nil {
		return Record{}, fmt.Errorf("recording %s: %w", s.Migration.File, err)
	}
	if len(res.Rows) == 1 {
		r.ID, _ = strconv.ParseInt(str(res.Rows[0][0]), 10, 64)
		r.At, _ = pg.ParseTime(str(res.Rows[0][1]))
	}
	return r, nil
}
