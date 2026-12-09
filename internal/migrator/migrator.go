// Package migrator compares the files with the history, decides what to
// run, and runs it under the lock, one migration at a time.
package migrator

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/betulaydurmuss/migrato/internal/migration"
	"github.com/betulaydurmuss/migrato/internal/state"
)

// State of one migration.
type State string

// States.
const (
	Applied State = "applied"
	Pending State = "pending"
	// Changed: applied, but the file has been edited since.
	Changed State = "changed"
	// Missing: applied, but there is no file for it any more.
	Missing State = "missing"
)

// Status is one migration as the files and the history see it together.
type Status struct {
	Version   int64                `json:"version"`
	Name      string               `json:"name"`
	State     State                `json:"state"`
	File      *migration.Migration `json:"file,omitempty"`
	Record    *state.Record        `json:"record,omitempty"`
	OutOfTurn bool                 `json:"out_of_turn,omitempty"`
}

// Plan lines the files up with what is applied, by version.
func Plan(files []*migration.Migration, history []state.Record) []Status {
	applied := state.Applied(history)
	var top int64
	for v := range applied {
		top = max(top, v)
	}
	byVersion := map[int64]*Status{}
	for _, f := range files {
		s := &Status{Version: f.Version, Name: f.Name, State: Pending, File: f}
		if r, ok := applied[f.Version]; ok {
			s.Record = &r
			s.State = Applied
			if r.Checksum != f.Checksum {
				s.State = Changed
			}
		} else if f.Version < top {
			s.OutOfTurn = true
		}
		byVersion[f.Version] = s
	}
	for v, r := range applied {
		if _, ok := byVersion[v]; !ok {
			r := r
			byVersion[v] = &Status{Version: v, Name: r.Name, State: Missing, Record: &r}
		}
	}
	out := make([]Status, 0, len(byVersion))
	for _, s := range byVersion {
		out = append(out, *s)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Version < out[j].Version })
	return out
}

// Current is the highest applied version, 0 if none.
func Current(plan []Status) int64 {
	var v int64
	for _, s := range plan {
		if s.State != Pending {
			v = max(v, s.Version)
		}
	}
	return v
}

// Problem is something verify reports.
type Problem struct {
	Version int64  `json:"version"`
	Kind    State  `json:"kind"`
	Message string `json:"message"`
}

// Verify finds edited and deleted migrations, and pending ones that sort
// below what is already applied.
func Verify(plan []Status) []Problem {
	var out []Problem
	for _, s := range plan {
		switch {
		case s.State == Changed:
			out = append(out, Problem{s.Version, Changed, fmt.Sprintf("%s was edited after it was applied on %s", s.File.File, s.Record.At.Format("2006-01-02"))})
		case s.State == Missing:
			out = append(out, Problem{s.Version, Missing, fmt.Sprintf("%04d %s is applied but its file is gone", s.Version, s.Name)})
		case s.OutOfTurn:
			out = append(out, Problem{s.Version, Pending, fmt.Sprintf("%s is pending but sorts below migrations already applied", s.File.File)})
		}
	}
	return out
}

// Event tells a watcher how a run is going.
type Event struct {
	Kind      string          `json:"kind"` // waiting, locked, start, statement, done, failed, released
	Version   int64           `json:"version,omitempty"`
	Name      string          `json:"name,omitempty"`
	Direction state.Direction `json:"direction,omitempty"`
	Index     int             `json:"index,omitempty"`
	Of        int             `json:"of,omitempty"`
	Line      int             `json:"line,omitempty"`
	SQL       string          `json:"sql,omitempty"`
	TookMS    int64           `json:"took_ms,omitempty"`
	Error     string          `json:"error,omitempty"`
	At        time.Time       `json:"at"`
}

// Options configure a run.
type Options struct {
	Target state.Target
	Files  []*migration.Migration
	By     string
	Host   string
	// LockWait is how long to wait for another run to finish.
	LockWait         time.Duration
	LockTimeout      time.Duration
	StatementTimeout time.Duration
	// AllowChanged runs even though an applied file was edited.
	AllowChanged bool
	// AllowOutOfTurn applies pending migrations that sort below the
	// current version, instead of refusing.
	AllowOutOfTurn bool
	DryRun         bool
	OnEvent        func(Event)
}

func (o *Options) emit(e Event) {
	if o.OnEvent != nil {
		e.At = time.Now().UTC()
		o.OnEvent(e)
	}
}

// ErrNothing says there was nothing to do.
var ErrNothing = errors.New("nothing to do")

// Up applies pending migrations in order, up to and including version to
// (0 for all), and at most steps of them (0 for no limit).
func Up(ctx context.Context, opt Options, to int64, steps int) ([]state.Record, error) {
	return run(ctx, opt, func(plan []Status) ([]state.Step, error) {
		var problems []string
		for _, p := range Verify(plan) {
			switch {
			case p.Kind == Changed && !opt.AllowChanged, p.Kind == Missing && !opt.AllowChanged:
				problems = append(problems, p.Message)
			case p.Kind == Pending && !opt.AllowOutOfTurn:
				problems = append(problems, p.Message+" (pass -allow-out-of-turn to apply it anyway)")
			}
		}
		if len(problems) > 0 {
			return nil, fmt.Errorf("refusing to run:\n  %s", strings.Join(problems, "\n  "))
		}
		var out []state.Step
		for _, s := range plan {
			if s.State != Pending || (to > 0 && s.Version > to) {
				continue
			}
			if steps > 0 && len(out) == steps {
				break
			}
			out = append(out, state.Step{Migration: s.File, Direction: state.Up})
		}
		return out, nil
	})
}

// Down rolls back applied migrations, newest first: steps of them, or
// every one above version to.
func Down(ctx context.Context, opt Options, to int64, steps int) ([]state.Record, error) {
	if to <= 0 && steps <= 0 {
		return nil, errors.New("say how far: -steps N or -to VERSION")
	}
	return run(ctx, opt, func(plan []Status) ([]state.Step, error) {
		var out []state.Step
		for i := len(plan) - 1; i >= 0; i-- {
			s := plan[i]
			if s.State == Pending {
				continue
			}
			if (to > 0 && s.Version <= to) || (steps > 0 && len(out) == steps) {
				break
			}
			switch {
			case s.State == Missing:
				return nil, fmt.Errorf("%04d %s is applied but its file is gone, so there is no down section to run", s.Version, s.Name)
			case s.State == Changed && !opt.AllowChanged:
				return nil, fmt.Errorf("%s was edited after it was applied; its down section may not match what is in the database (pass -allow-changed if it does)", s.File.File)
			case !s.File.Reversible():
				return nil, fmt.Errorf("%s has no down section and cannot be rolled back", s.File.File)
			}
			out = append(out, state.Step{Migration: s.File, Direction: state.Down})
		}
		return out, nil
	})
}

// Redo rolls back the newest applied migration and applies it again,
// under one lock.
func Redo(ctx context.Context, opt Options) ([]state.Record, error) {
	return run(ctx, opt, func(plan []Status) ([]state.Step, error) {
		for i := len(plan) - 1; i >= 0; i-- {
			s := plan[i]
			if s.State == Pending {
				continue
			}
			if s.State == Missing {
				return nil, fmt.Errorf("%04d %s is applied but its file is gone", s.Version, s.Name)
			}
			if !s.File.Reversible() {
				return nil, fmt.Errorf("%s has no down section and cannot be redone", s.File.File)
			}
			return []state.Step{{Migration: s.File, Direction: state.Down}, {Migration: s.File, Direction: state.Up}}, nil
		}
		return nil, nil
	})
}

// run takes the lock, reads the history under it, plans, and runs.
func run(ctx context.Context, opt Options, decide func([]Status) ([]state.Step, error)) (done []state.Record, err error) {
	t := opt.Target
	if !opt.DryRun {
		if err := t.Init(ctx); err != nil {
			return nil, fmt.Errorf("creating the history table: %w", err)
		}
	}
	opt.emit(Event{Kind: "waiting"})
	release, err := t.Lock(ctx, opt.LockWait)
	if err != nil {
		return nil, err
	}
	opt.emit(Event{Kind: "locked"})
	defer func() {
		if rerr := release(); rerr != nil && err == nil {
			err = fmt.Errorf("releasing the lock: %w", rerr)
		}
		opt.emit(Event{Kind: "released"})
	}()
	history, err := t.History(ctx)
	if err != nil {
		return nil, err
	}
	steps, err := decide(Plan(opt.Files, history))
	if err != nil {
		return nil, err
	}
	if len(steps) == 0 {
		return nil, ErrNothing
	}
	if opt.DryRun {
		for _, s := range steps {
			opt.emit(Event{Kind: "planned", Version: s.Migration.Version, Name: s.Migration.Name, Direction: s.Direction})
			done = append(done, state.Record{Version: s.Migration.Version, Name: s.Migration.Name, Direction: s.Direction, Checksum: s.Migration.Checksum})
		}
		return done, nil
	}
	for _, s := range steps {
		if err := ctx.Err(); err != nil {
			return done, err
		}
		s.By, s.Host = opt.By, opt.Host
		s.LockTimeout, s.StatementTimeout = opt.LockTimeout, opt.StatementTimeout
		m := s.Migration
		_, first := s.SQL()
		s.OnStatement = func(i, n int, st migration.Statement) {
			opt.emit(Event{Kind: "statement", Version: m.Version, Name: m.Name, Direction: s.Direction, Index: i + 1, Of: n, Line: first + st.Line - 1, SQL: firstLine(st.SQL)})
		}
		opt.emit(Event{Kind: "start", Version: m.Version, Name: m.Name, Direction: s.Direction})
		r, err := t.Run(ctx, s)
		if err != nil {
			opt.emit(Event{Kind: "failed", Version: m.Version, Name: m.Name, Direction: s.Direction, Error: err.Error()})
			return done, err
		}
		opt.emit(Event{Kind: "done", Version: m.Version, Name: m.Name, Direction: s.Direction, TookMS: r.Took.Milliseconds()})
		done = append(done, r)
	}
	return done, nil
}

func firstLine(sql string) string {
	l, _, _ := strings.Cut(sql, "\n")
	if len(l) > 100 {
		l = l[:97] + "..."
	}
	return l
}
