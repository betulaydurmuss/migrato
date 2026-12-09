package main

import (
	"context"
	"errors"
	"flag"
	"os"
	"strings"
	"time"

	"github.com/betulaydurmuss/migrato/internal/demo"
	"github.com/betulaydurmuss/migrato/internal/migration"
	"github.com/betulaydurmuss/migrato/internal/pg"
	"github.com/betulaydurmuss/migrato/internal/state"
)

// common are the flags every database command takes.
type common struct {
	db    *string
	dir   *string
	table *string
	demo  *bool
}

func addCommon(fs *flag.FlagSet) *common {
	def := os.Getenv("MIGRATO_DATABASE_URL")
	if def == "" {
		def = os.Getenv("DATABASE_URL")
	}
	return &common{
		db:    fs.String("db", def, "postgres:// URL (default $MIGRATO_DATABASE_URL, then $DATABASE_URL)"),
		dir:   fs.String("dir", "migrations", "directory of migration files"),
		table: fs.String("table", state.DefaultTable, "history table, may be schema-qualified"),
		demo:  fs.Bool("demo", false, "use the invented shop's migrations and history, in memory"),
	}
}

func (c *common) files() ([]*migration.Migration, error) {
	if *c.demo {
		return demo.Files()
	}
	return migration.LoadDir(*c.dir)
}

func (c *common) config() (pg.Config, error) {
	if *c.db == "" {
		return pg.Config{}, errors.New("no database: pass -db postgres://... or set $MIGRATO_DATABASE_URL")
	}
	return pg.ParseURL(*c.db)
}

// open connects to the target and reads the files.
func (c *common) open(ctx context.Context) (state.Target, []*migration.Migration, error) {
	if *c.demo {
		mem, files, err := demo.Target(time.Now(), uint64(time.Now().UnixNano())) //nolint:gosec // a seed
		return mem, files, err
	}
	files, err := c.files()
	if err != nil {
		return nil, nil, err
	}
	cfg, err := c.config()
	if err != nil {
		return nil, nil, err
	}
	t, err := state.OpenPostgres(ctx, cfg, *c.table)
	if err != nil {
		return nil, nil, err
	}
	return t, files, nil
}

// who is the name recorded in the history: -by, or the login name.
func who(by string) string {
	if by != "" {
		return by
	}
	for _, k := range []string{"MIGRATO_BY", "USER", "USERNAME"} {
		if v := os.Getenv(k); v != "" {
			return v
		}
	}
	return "unknown"
}

func hostname() string {
	h, err := os.Hostname()
	if err != nil {
		return "unknown"
	}
	return h
}

func splitList(s string) []string {
	var out []string
	for _, p := range strings.Split(s, ",") {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

func short(d time.Duration) string {
	switch {
	case d < time.Millisecond:
		return "<1ms"
	case d < time.Second:
		return d.Round(time.Millisecond).String()
	case d < time.Minute:
		return d.Round(100 * time.Millisecond).String()
	}
	return d.Round(time.Second).String()
}
