// Package demo is an invented shop's migrations and four months of their
// history, run against memory so the panel can be tried without a
// database.
package demo

import (
	"embed"
	"math/rand/v2"
	"strings"
	"sync"
	"time"

	"github.com/betulaydurmuss/migrato/internal/migration"
	"github.com/betulaydurmuss/migrato/internal/state"
)

//go:embed migrations/*.sql
var embedded embed.FS

// Files are the shop's migrations.
func Files() ([]*migration.Migration, error) {
	return migration.Load(embedded, "migrations")
}

// FS is the directory the files come from, for commands that read it.
func FS() embed.FS { return embedded }

// Name is how the demo target describes itself.
const Name = "demo: the shop's database, kept in memory"

// originalPhone is 0006 as it was when it was applied, before someone
// added the comment line to the file. The demo shows the drift.
const originalPhone = "ALTER TABLE customers ADD COLUMN phone text;"

type event struct {
	ago      time.Duration
	by, host string
	version  int64
	dir      state.Direction
	took     time.Duration
}

const day = 24 * time.Hour

func history() []event {
	ci, runner := "ci", "runner-4f2a"
	return []event{
		{118*day + 3*time.Hour, ci, runner, 1, state.Up, 41 * time.Millisecond},
		{118*day + 3*time.Hour, ci, runner, 2, state.Up, 38 * time.Millisecond},
		{118*day + 3*time.Hour, ci, runner, 3, state.Up, 52 * time.Millisecond},
		{118*day + 3*time.Hour, ci, runner, 4, state.Up, 77 * time.Millisecond},
		{96*day + 5*time.Hour, ci, runner, 5, state.Up, 41200 * time.Millisecond},
		{81*day + 2*time.Hour, ci, "runner-9c01", 6, state.Up, 18 * time.Millisecond},
		{64*day + 4*time.Hour, ci, "runner-9c01", 7, state.Up, 33 * time.Millisecond},
		{64*day + 4*time.Hour, ci, "runner-9c01", 8, state.Up, 24 * time.Millisecond},
		{63*day + 20*time.Hour, "grace", "grace-mbp", 8, state.Down, 31 * time.Millisecond},
		{62*day + 6*time.Hour, ci, "runner-9c01", 8, state.Up, 22 * time.Millisecond},
		{50*day + 1*time.Hour, ci, "runner-b7e3", 9, state.Up, 12400 * time.Millisecond},
		{33*day + 23*time.Hour, "ken", "ken-thinkpad", 10, state.Up, 95100 * time.Millisecond},
		{12*day + 2*time.Hour, ci, "runner-b7e3", 11, state.Up, 61 * time.Millisecond},
		{3*day + 4*time.Hour, ci, "runner-1d88", 12, state.Up, 28300 * time.Millisecond},
	}
}

// Target is a memory target holding the shop's past, with statements
// that take a second or two when the panel applies them.
func Target(now time.Time, seed uint64) (*state.Memory, []*migration.Migration, error) {
	files, err := Files()
	if err != nil {
		return nil, nil, err
	}
	byVersion := map[int64]*migration.Migration{}
	for _, f := range files {
		byVersion[f.Version] = f
	}
	mem := state.NewMemory(Name)
	for _, e := range history() {
		f := byVersion[e.version]
		sum := f.Checksum
		if e.version == 6 {
			sum = migration.Checksum(originalPhone)
		}
		mem.Seed(state.Record{Version: f.Version, Name: f.Name, Checksum: sum, Direction: e.dir, At: now.Add(-e.ago).Truncate(time.Second), Took: e.took, By: e.by, Host: e.host})
	}
	var mu sync.Mutex
	rng := rand.New(rand.NewPCG(seed, seed^0x5eed)) //nolint:gosec // pretend timings
	mem.Delay = func(_ *migration.Migration, st migration.Statement) time.Duration {
		mu.Lock()
		defer mu.Unlock()
		d := 500*time.Millisecond + time.Duration(rng.IntN(1200))*time.Millisecond
		if strings.Contains(strings.ToUpper(st.SQL), "INDEX") || strings.HasPrefix(strings.ToUpper(st.SQL), "UPDATE") {
			d *= 2
		}
		return d
	}
	return mem, files, nil
}
