package demo

import (
	"context"
	"testing"
	"time"

	"github.com/betulaydurmuss/migrato/internal/lint"
	"github.com/betulaydurmuss/migrato/internal/migration"
	"github.com/betulaydurmuss/migrato/internal/migrator"
	"github.com/betulaydurmuss/migrato/internal/state"
)

func TestTarget(t *testing.T) {
	now := time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC)
	mem, files, err := Target(now, 1)
	if err != nil {
		t.Fatal(err)
	}
	if len(files) != 15 {
		t.Fatalf("%d files", len(files))
	}
	ctx := context.Background()
	hist, _ := mem.History(ctx)
	plan := migrator.Plan(files, hist)
	states := map[migrator.State]int{}
	for _, s := range plan {
		states[s.State]++
	}
	if states[migrator.Applied] != 11 || states[migrator.Changed] != 1 || states[migrator.Pending] != 3 || states[migrator.Missing] != 0 {
		t.Fatalf("%v", states)
	}
	if migrator.Current(plan) != 12 || plan[5].State != migrator.Changed {
		t.Fatalf("current %d, 0006 %s", migrator.Current(plan), plan[5].State)
	}
	if hist[0].At.After(now) || hist[len(hist)-1].At.Before(now.Add(-4*day)) {
		t.Fatal("history out of range")
	}

	findings := lint.CheckAll(files, lint.Options{})
	byRule := map[string][]int64{}
	for _, f := range findings {
		byRule[f.Rule] = append(byRule[f.Rule], f.Version)
	}
	// The applied files are careful; the pending ones show what lint is for.
	want := map[string][]int64{"set-not-null": {14}, "blocking-index": {14}, "drop-column": {15}, "irreversible": {15}}
	if len(byRule) != len(want) {
		t.Fatalf("%v", byRule)
	}
	for r, vs := range want {
		if len(byRule[r]) != len(vs) || byRule[r][0] != vs[0] {
			t.Fatalf("%s: %v", r, byRule[r])
		}
	}
}

func TestApplyPending(t *testing.T) {
	mem, files, _ := Target(time.Now(), 2)
	mem.Delay = func(*migration.Migration, migration.Statement) time.Duration { return 0 }
	done, err := migrator.Up(context.Background(), migrator.Options{Target: mem, Files: files, AllowChanged: true, By: "demo"}, 0, 0)
	if err != nil || len(done) != 3 || done[2].Version != 15 || done[0].Direction != state.Up {
		t.Fatalf("%+v %v", done, err)
	}
}
