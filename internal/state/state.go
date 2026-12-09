// Package state keeps the history of applied migrations and runs them
// against a target: PostgreSQL, or memory for the demo and tests.
package state

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/betulaydurmuss/migrato/internal/migration"
)

// Direction is up or down.
type Direction string

// Directions.
const (
	Up   Direction = "up"
	Down Direction = "down"
)

// Record is one row of the history: a migration applied or rolled back.
// Rows are only ever added, so the table is also the log.
type Record struct {
	ID        int64         `json:"id"`
	Version   int64         `json:"version"`
	Name      string        `json:"name"`
	Checksum  string        `json:"checksum"`
	Direction Direction     `json:"direction"`
	At        time.Time     `json:"at"`
	Took      time.Duration `json:"-"`
	By        string        `json:"by"`
	Host      string        `json:"host"`
}

// MarshalJSON writes Took as milliseconds.
func (r Record) MarshalJSON() ([]byte, error) {
	type plain Record
	return json.Marshal(struct {
		plain
		TookMS int64 `json:"took_ms"`
	}{plain(r), r.Took.Milliseconds()})
}

// Applied folds the history into the migrations in force now: for each
// version, its latest row, if that row is an up.
func Applied(history []Record) map[int64]Record {
	out := map[int64]Record{}
	for _, r := range history {
		if r.Direction == Up {
			out[r.Version] = r
		} else {
			delete(out, r.Version)
		}
	}
	return out
}

// Holder is the session holding the migration lock.
type Holder struct {
	PID    int       `json:"pid"`
	App    string    `json:"app"`
	User   string    `json:"user"`
	Client string    `json:"client"`
	Since  time.Time `json:"since"`
	State  string    `json:"state"`
}

func (h *Holder) String() string {
	s := fmt.Sprintf("pid %d", h.PID)
	if h.App != "" {
		s += " (" + h.App + ")"
	}
	if h.User != "" {
		s += " as " + h.User
	}
	if h.Client != "" {
		s += " from " + h.Client
	}
	if !h.Since.IsZero() {
		s += ", connected " + h.Since.Format(time.RFC3339)
	}
	return s
}

// LockedError says another runner holds the lock.
type LockedError struct {
	Holder *Holder
	Waited time.Duration
}

func (e *LockedError) Error() string {
	who := "another session"
	if e.Holder != nil {
		who = e.Holder.String()
	}
	return fmt.Sprintf("another migration run holds the lock: %s; waited %s", who, e.Waited.Round(time.Millisecond))
}

// ErrLocked matches a *LockedError with errors.Is.
var ErrLocked = errors.New("locked")

// Is lets errors.Is(err, ErrLocked) work.
func (e *LockedError) Is(target error) bool { return target == ErrLocked }

// Step is one migration to run in one direction.
type Step struct {
	Migration *migration.Migration
	Direction Direction
	By        string
	Host      string
	// LockTimeout bounds how long a statement waits for a table lock
	// before it gives up, so a migration cannot queue behind a long query
	// and stall every other query behind itself.
	LockTimeout      time.Duration
	StatementTimeout time.Duration
	// OnStatement, if set, hears about each statement as it starts, in
	// migrations that run without a transaction.
	OnStatement func(i, n int, st migration.Statement)
}

// SQL is the section the step runs.
func (s Step) SQL() (string, int) {
	if s.Direction == Down {
		return s.Migration.Down, s.Migration.DownLine
	}
	return s.Migration.Up, s.Migration.UpLine
}

// StepError says where a step failed.
type StepError struct {
	Version   int64
	File      string
	Direction Direction
	Line      int // file line, 0 if unknown
	Column    int
	// Done counts statements that committed before the failure, in a
	// migration without a transaction. They stay applied.
	Done int
	NoTx bool
	Err  error
}

func (e *StepError) Error() string {
	where := e.File
	if e.Line > 0 {
		where = fmt.Sprintf("%s:%d:%d", e.File, e.Line, e.Column)
	}
	s := fmt.Sprintf("%s (%s): %v", where, e.Direction, e.Err)
	switch {
	case e.NoTx && e.Done > 0:
		s += fmt.Sprintf("; %d statement(s) before it stay applied, and the migration is not recorded", e.Done)
	case !e.NoTx:
		s += "; rolled back, nothing changed"
	}
	return s
}

func (e *StepError) Unwrap() error { return e.Err }

// Target is somewhere migrations run.
type Target interface {
	// Describe names the target without secrets.
	Describe() string
	// Init creates the history table if it is missing.
	Init(ctx context.Context) error
	// Lock takes the migration lock, waiting up to wait for it. The
	// returned func releases it.
	Lock(ctx context.Context, wait time.Duration) (func() error, error)
	// Holder reports who holds the lock now, or nil.
	Holder(ctx context.Context) (*Holder, error)
	History(ctx context.Context) ([]Record, error)
	// Run applies one step and records it, both or neither where the
	// migration allows a transaction.
	Run(ctx context.Context, s Step) (Record, error)
	Close() error
}
