package state

import (
	"context"
	"sync"
	"time"

	"github.com/betulaydurmuss/migrato/internal/migration"
)

// Memory is a target that only pretends: it keeps the history in memory
// and runs nothing. The demo and tests use it.
type Memory struct {
	mu      sync.Mutex
	name    string
	history []Record
	holder  *Holder
	nextPID int
	// Delay, if set, is how long each statement pretends to take.
	Delay func(m *migration.Migration, st migration.Statement) time.Duration
	// Fail, if set, may fail a statement.
	Fail func(m *migration.Migration, d Direction, st migration.Statement) error
	// Now stamps the history; time.Now by default.
	Now func() time.Time
}

// NewMemory starts empty.
func NewMemory(name string) *Memory {
	return &Memory{name: name, nextPID: 31000, Now: time.Now}
}

// Describe is the name given.
func (m *Memory) Describe() string { return m.name }

// Init does nothing.
func (m *Memory) Init(context.Context) error { return nil }

// Close does nothing.
func (m *Memory) Close() error { return nil }

// Seed adds history rows as they are, for a demo's past.
func (m *Memory) Seed(rs ...Record) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, r := range rs {
		r.ID = int64(len(m.history) + 1)
		m.history = append(m.history, r)
	}
}

// Hold takes the lock for another, pretend, session until the returned
// func is called.
func (m *Memory) Hold(h Holder) func() {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.holder = &h
	return func() {
		m.mu.Lock()
		defer m.mu.Unlock()
		m.holder = nil
	}
}

// Lock waits for the pretend lock.
func (m *Memory) Lock(ctx context.Context, wait time.Duration) (func() error, error) {
	start := time.Now()
	for {
		m.mu.Lock()
		if m.holder == nil {
			m.nextPID++
			m.holder = &Holder{PID: m.nextPID, App: "migrato", User: "app", Client: "127.0.0.1", Since: m.Now(), State: "active"}
			m.mu.Unlock()
			return func() error {
				m.mu.Lock()
				defer m.mu.Unlock()
				m.holder = nil
				return nil
			}, nil
		}
		h := *m.holder
		m.mu.Unlock()
		if time.Since(start) >= wait {
			return nil, &LockedError{Holder: &h, Waited: time.Since(start)}
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(min(50*time.Millisecond, max(wait-time.Since(start), time.Millisecond))):
		}
	}
}

// Holder is whoever holds the pretend lock.
func (m *Memory) Holder(context.Context) (*Holder, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.holder == nil {
		return nil, nil
	}
	h := *m.holder
	return &h, nil
}

// History is a copy of the rows.
func (m *Memory) History(context.Context) ([]Record, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]Record(nil), m.history...), nil
}

// Run walks the statements, waiting and failing as told.
func (m *Memory) Run(ctx context.Context, s Step) (Record, error) {
	sql, line := s.SQL()
	stmts := migration.Split(sql)
	start := time.Now()
	for i, st := range stmts {
		if s.OnStatement != nil {
			s.OnStatement(i, len(stmts), st)
		}
		if m.Delay != nil {
			select {
			case <-ctx.Done():
				return Record{}, ctx.Err()
			case <-time.After(m.Delay(s.Migration, st)):
			}
		}
		if m.Fail != nil {
			if err := m.Fail(s.Migration, s.Direction, st); err != nil {
				done := 0
				if s.Migration.NoTx {
					done = i
				}
				return Record{}, &StepError{Version: s.Migration.Version, File: s.Migration.File, Direction: s.Direction, Line: line + st.Line - 1, Column: 1, Done: done, NoTx: s.Migration.NoTx, Err: err}
			}
		}
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	r := Record{ID: int64(len(m.history) + 1), Version: s.Migration.Version, Name: s.Migration.Name, Checksum: s.Migration.Checksum, Direction: s.Direction, At: m.Now(), Took: time.Since(start), By: s.By, Host: s.Host}
	m.history = append(m.history, r)
	return r, nil
}
