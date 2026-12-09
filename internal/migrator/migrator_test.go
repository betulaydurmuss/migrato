package migrator

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/betulaydurmuss/migrato/internal/migration"
	"github.com/betulaydurmuss/migrato/internal/state"
)

func files(t *testing.T, n int) []*migration.Migration {
	t.Helper()
	var out []*migration.Migration
	for i := 1; i <= n; i++ {
		m, err := migration.Parse(fmt.Sprintf("%04d_step_%d.sql", i, i), []byte(fmt.Sprintf("-- migrate:up\nCREATE TABLE t%d ();\n-- migrate:down\nDROP TABLE t%d;\n", i, i)))
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, m)
	}
	return out
}

func versions(rs []state.Record) string {
	var out []string
	for _, r := range rs {
		out = append(out, fmt.Sprintf("%d%s", r.Version, map[state.Direction]string{state.Up: "+", state.Down: "-"}[r.Direction]))
	}
	return strings.Join(out, " ")
}

func TestUpDownRedo(t *testing.T) {
	ctx := context.Background()
	mem := state.NewMemory("test")
	var events []string
	opt := Options{Target: mem, Files: files(t, 4), By: "ada", Host: "laptop", OnEvent: func(e Event) { events = append(events, e.Kind) }}

	done, err := Up(ctx, opt, 0, 2)
	if err != nil || versions(done) != "1+ 2+" {
		t.Fatalf("%s %v", versions(done), err)
	}
	if got := strings.Join(events, ","); got != "waiting,locked,start,statement,done,start,statement,done,released" {
		t.Fatal(got)
	}
	done, _ = Up(ctx, opt, 3, 0)
	if versions(done) != "3+" {
		t.Fatal(versions(done))
	}
	opt.DryRun = true
	done, _ = Up(ctx, opt, 0, 0)
	if versions(done) != "4+" {
		t.Fatal(versions(done))
	}
	opt.DryRun = false
	done, _ = Up(ctx, opt, 0, 0)
	if versions(done) != "4+" || done[0].By != "ada" || done[0].Host != "laptop" {
		t.Fatalf("%+v", done)
	}
	if _, err := Up(ctx, opt, 0, 0); !errors.Is(err, ErrNothing) {
		t.Fatalf("%v", err)
	}
	if _, err := Down(ctx, opt, 0, 0); err == nil {
		t.Fatal("down without a limit")
	}
	done, _ = Down(ctx, opt, 0, 1)
	if versions(done) != "4-" {
		t.Fatal(versions(done))
	}
	done, _ = Down(ctx, opt, 1, 0)
	if versions(done) != "3- 2-" {
		t.Fatal(versions(done))
	}
	done, _ = Redo(ctx, opt)
	if versions(done) != "1- 1+" {
		t.Fatal(versions(done))
	}
	hist, _ := mem.History(ctx)
	plan := Plan(opt.Files, hist)
	if Current(plan) != 1 || plan[1].State != Pending || plan[0].Record.Direction != state.Up {
		t.Fatalf("%+v", plan)
	}
}

func TestPlanAndVerify(t *testing.T) {
	fs := files(t, 4)
	at := time.Date(2026, 2, 1, 0, 0, 0, 0, time.UTC)
	hist := []state.Record{
		{Version: 1, Name: "step_1", Checksum: fs[0].Checksum, Direction: state.Up, At: at},
		{Version: 3, Name: "step_3", Checksum: "edited-since", Direction: state.Up, At: at},
		{Version: 9, Name: "gone", Checksum: "x", Direction: state.Up, At: at},
	}
	plan := Plan(fs, hist)
	got := ""
	for _, s := range plan {
		got += fmt.Sprintf("%d:%s:%v ", s.Version, s.State, s.OutOfTurn)
	}
	if got != "1:applied:false 2:pending:true 3:changed:false 4:pending:true 9:missing:false " {
		t.Fatal(got)
	}
	if Current(plan) != 9 {
		t.Fatal(Current(plan))
	}
	ps := Verify(plan)
	if len(ps) != 4 || ps[0].Kind != Pending || ps[1].Kind != Changed || !strings.Contains(ps[1].Message, "2026-02-01") || ps[3].Kind != Missing {
		t.Fatalf("%+v", ps)
	}
}

func TestRefusals(t *testing.T) {
	ctx := context.Background()
	fs := files(t, 3)
	mem := state.NewMemory("test")
	mem.Seed(state.Record{Version: 2, Name: "step_2", Checksum: fs[1].Checksum, Direction: state.Up})
	opt := Options{Target: mem, Files: fs}
	_, err := Up(ctx, opt, 0, 0)
	if err == nil || !strings.Contains(err.Error(), "0001_step_1.sql is pending but sorts below") {
		t.Fatalf("%v", err)
	}
	opt.AllowOutOfTurn = true
	done, err := Up(ctx, opt, 0, 0)
	if err != nil || versions(done) != "1+ 3+" {
		t.Fatalf("%s %v", versions(done), err)
	}

	mem.Seed(state.Record{Version: 3, Name: "step_3", Checksum: "old", Direction: state.Up})
	if _, err := Down(ctx, opt, 0, 1); err == nil || !strings.Contains(err.Error(), "edited after") {
		t.Fatalf("%v", err)
	}
	extra, _ := migration.Parse("0004_one_way.sql", []byte("-- migrate:up\nDROP TABLE t1;\n"))
	opt.Files = append(append([]*migration.Migration{}, fs...), extra)
	opt.AllowChanged = true
	if _, err := Up(ctx, opt, 0, 0); err != nil {
		t.Fatal(err)
	}
	if _, err := Down(ctx, opt, 0, 1); err == nil || !strings.Contains(err.Error(), "no down section") {
		t.Fatalf("%v", err)
	}
	if _, err := Redo(ctx, opt); err == nil {
		t.Fatal("redo of an irreversible migration")
	}
	opt.Files = fs
	if _, err := Down(ctx, opt, 0, 1); err == nil || !strings.Contains(err.Error(), "file is gone") {
		t.Fatalf("%v", err)
	}
}

func TestFailureAndLock(t *testing.T) {
	ctx := context.Background()
	fs := files(t, 3)
	mem := state.NewMemory("test")
	mem.Fail = func(m *migration.Migration, _ state.Direction, _ migration.Statement) error {
		if m.Version == 2 {
			return errors.New("permission denied for schema public")
		}
		return nil
	}
	var failed Event
	opt := Options{Target: mem, Files: fs, OnEvent: func(e Event) {
		if e.Kind == "failed" {
			failed = e
		}
	}}
	done, err := Up(ctx, opt, 0, 0)
	var se *state.StepError
	if !errors.As(err, &se) || se.Version != 2 || versions(done) != "1+" || !strings.Contains(failed.Error, "permission denied") {
		t.Fatalf("%v %s %+v", err, versions(done), failed)
	}
	if h, _ := mem.Holder(ctx); h != nil {
		t.Fatal("lock kept after a failure")
	}
	release := mem.Hold(state.Holder{PID: 99, App: "deploy"})
	defer release()
	opt.LockWait = 30 * time.Millisecond
	if _, err := Up(ctx, opt, 0, 0); !errors.Is(err, state.ErrLocked) {
		t.Fatalf("%v", err)
	}
}
