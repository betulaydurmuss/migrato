package state

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/betulaydurmuss/migrato/internal/migration"
	"github.com/betulaydurmuss/migrato/internal/pg"
)

func mig(t *testing.T, file, src string) *migration.Migration {
	t.Helper()
	m, err := migration.Parse(file, []byte(src))
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func TestApplied(t *testing.T) {
	h := []Record{
		{Version: 1, Direction: Up},
		{Version: 2, Direction: Up},
		{Version: 3, Direction: Up},
		{Version: 3, Direction: Down},
		{Version: 2, Direction: Down},
		{Version: 2, Direction: Up, Checksum: "again"},
	}
	a := Applied(h)
	if len(a) != 2 || a[2].Checksum != "again" {
		t.Fatalf("%+v", a)
	}
	if _, ok := a[3]; ok {
		t.Fatal("rolled back migration still applied")
	}
	b, _ := json.Marshal(Record{Version: 1, Took: 1500 * time.Millisecond})
	if !strings.Contains(string(b), `"took_ms":1500`) || !strings.Contains(string(b), `"version":1`) {
		t.Fatal(string(b))
	}
}

func TestMemory(t *testing.T) {
	ctx := context.Background()
	m := NewMemory("demo")
	m.Delay = func(*migration.Migration, migration.Statement) time.Duration { return time.Millisecond }
	m.Fail = func(_ *migration.Migration, _ Direction, st migration.Statement) error {
		if strings.Contains(st.SQL, "boom") {
			return errors.New("relation \"boom\" does not exist")
		}
		return nil
	}
	release, err := m.Lock(ctx, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := m.Lock(ctx, 20*time.Millisecond); !errors.Is(err, ErrLocked) {
		t.Fatalf("second lock: %v", err)
	}
	h, _ := m.Holder(ctx)
	if h == nil || h.App != "migrato" {
		t.Fatalf("%+v", h)
	}
	ok := mig(t, "0001_a.sql", "-- migrate:up\nCREATE TABLE a ();\nCREATE TABLE b ();\n")
	var seen []int
	r, err := m.Run(ctx, Step{Migration: ok, Direction: Up, By: "ada", OnStatement: func(i, n int, _ migration.Statement) { seen = append(seen, i, n) }})
	if err != nil || r.ID != 1 || r.By != "ada" || len(seen) != 4 {
		t.Fatalf("%+v %v %v", r, err, seen)
	}
	bad := mig(t, "0002_b.sql", "-- migrate:no-transaction\n-- migrate:up\nCREATE INDEX CONCURRENTLY x ON a (id);\n\nCREATE INDEX CONCURRENTLY y ON boom (id);\n")
	_, err = m.Run(ctx, Step{Migration: bad, Direction: Up})
	var se *StepError
	if !errors.As(err, &se) || se.Line != 5 || se.Done != 1 || !strings.Contains(se.Error(), "stay applied") {
		t.Fatalf("%v", err)
	}
	if err := release(); err != nil {
		t.Fatal(err)
	}
	unhold := m.Hold(Holder{PID: 7, App: "deploy-42"})
	_, err = m.Lock(ctx, 10*time.Millisecond)
	var le *LockedError
	if !errors.As(err, &le) || le.Holder.PID != 7 || !strings.Contains(err.Error(), "pid 7 (deploy-42)") {
		t.Fatalf("%v", err)
	}
	unhold()
	hist, _ := m.History(ctx)
	if len(hist) != 1 {
		t.Fatalf("%+v", hist)
	}
}

func TestStepErrorText(t *testing.T) {
	e := &StepError{File: "0003_x.sql", Direction: Up, Line: 4, Column: 9, Err: errors.New("syntax error")}
	if e.Error() != "0003_x.sql:4:9 (up): syntax error; rolled back, nothing changed" {
		t.Fatal(e.Error())
	}
	h := &Holder{PID: 1, App: "migrato", User: "app", Client: "10.0.0.5", Since: time.Date(2026, 3, 1, 9, 0, 0, 0, time.UTC)}
	if h.String() != "pid 1 (migrato) as app from 10.0.0.5, connected 2026-03-01T09:00:00Z" {
		t.Fatal(h.String())
	}
}

// TestPostgres runs against a real server when MIGRATO_TEST_DATABASE_URL
// is set.
func TestPostgres(t *testing.T) {
	dsn := os.Getenv("MIGRATO_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("MIGRATO_TEST_DATABASE_URL not set")
	}
	cfg, err := pg.ParseURL(dsn)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	table := "state_test_history"
	p, err := OpenPostgres(ctx, cfg, table)
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	if _, err := p.conn.Exec(ctx, "DROP TABLE IF EXISTS state_test_history, state_test_items"); err != nil {
		t.Fatal(err)
	}
	if h, err := p.History(ctx); err != nil || len(h) != 0 {
		t.Fatalf("missing table: %v %v", h, err)
	}
	if err := p.Init(ctx); err != nil {
		t.Fatal(err)
	}
	release, err := p.Lock(ctx, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	other, err := OpenPostgres(ctx, cfg, table)
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()
	_, err = other.Lock(ctx, 300*time.Millisecond)
	var le *LockedError
	if !errors.As(err, &le) || le.Holder == nil || le.Holder.PID != int(p.conn.PID()) {
		t.Fatalf("%v %+v", err, le)
	}

	create := mig(t, "0001_items.sql", "-- migrate:up\nCREATE TABLE state_test_items (id int);\nINSERT INTO state_test_items VALUES (1);\n-- migrate:down\nDROP TABLE state_test_items;\n")
	r, err := p.Run(ctx, Step{Migration: create, Direction: Up, By: "test", Host: "ci", LockTimeout: time.Second})
	if err != nil || r.ID == 0 || r.At.IsZero() {
		t.Fatalf("%+v %v", r, err)
	}
	broken := mig(t, "0002_broken.sql", "-- migrate:up\nALTER TABLE state_test_items ADD COLUMN note text;\n\nSELEC 1;\n")
	_, err = p.Run(ctx, Step{Migration: broken, Direction: Up})
	var se *StepError
	if !errors.As(err, &se) || se.Line != 4 || se.Column != 1 || !pg.IsCode(err, "42601") {
		t.Fatalf("%v %+v", err, se)
	}
	// The failed migration's first statement was rolled back too.
	if _, err := p.conn.Exec(ctx, "SELECT note FROM state_test_items"); !pg.IsCode(err, "42703") {
		t.Fatalf("column survived the rollback: %v", err)
	}
	concurrent := mig(t, "0003_idx.sql", "-- migrate:no-transaction\n-- migrate:up\nCREATE INDEX CONCURRENTLY state_test_items_id ON state_test_items (id);\n-- migrate:down\nDROP INDEX CONCURRENTLY state_test_items_id;\n")
	if _, err := p.Run(ctx, Step{Migration: concurrent, Direction: Up, LockTimeout: time.Second, StatementTimeout: time.Minute}); err != nil {
		t.Fatal(err)
	}
	if _, err := p.Run(ctx, Step{Migration: concurrent, Direction: Down}); err != nil {
		t.Fatal(err)
	}
	if _, err := p.Run(ctx, Step{Migration: create, Direction: Down}); err != nil {
		t.Fatal(err)
	}
	hist, err := p.History(ctx)
	if err != nil || len(hist) != 4 || hist[3].Direction != Down || hist[0].By != "test" || hist[0].Checksum != create.Checksum {
		t.Fatalf("%+v %v", hist, err)
	}
	if len(Applied(hist)) != 0 {
		t.Fatal("everything was rolled back")
	}
	if err := release(); err != nil {
		t.Fatal(err)
	}
	if h, _ := p.Holder(ctx); h != nil {
		t.Fatalf("lock still held by %v", h)
	}
	r2, err := other.Lock(ctx, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	_ = r2()
}
