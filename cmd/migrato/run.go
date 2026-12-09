package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"syscall"
	"text/tabwriter"
	"time"

	"github.com/betulaydurmuss/migrato/internal/lint"
	"github.com/betulaydurmuss/migrato/internal/migration"
	"github.com/betulaydurmuss/migrato/internal/migrator"
	"github.com/betulaydurmuss/migrato/internal/state"
)

func init() {
	register(command{"up", "apply pending migrations", func(args []string, stdout, stderr io.Writer) error {
		return change("up", args, stdout, stderr)
	}})
	register(command{"down", "roll back applied migrations", func(args []string, stdout, stderr io.Writer) error {
		return change("down", args, stdout, stderr)
	}})
	register(command{"redo", "roll back the newest migration and apply it again", func(args []string, stdout, stderr io.Writer) error {
		return change("redo", args, stdout, stderr)
	}})
	register(command{"status", "list migrations, applied and pending", statusCmd})
	register(command{"verify", "check that applied files are unchanged and none are missing", verifyCmd})
	register(command{"history", "show who applied and rolled back what, and when", historyCmd})
	register(command{"lock", "show who holds the migration lock", lockCmd})
	register(command{"new", "create an empty migration file", newCmd})
}

func change(action string, args []string, stdout, stderr io.Writer) error {
	fs := newFlags(action, stderr, "")
	c := addCommon(fs)
	to := fs.Int64("to", 0, "up: apply up to and including this version; down: roll back every migration above it")
	steps := fs.Int("steps", 0, "how many migrations at most")
	dry := fs.Bool("dry-run", false, "say what would run, run nothing")
	by := fs.String("by", "", "name to record in the history (default $MIGRATO_BY, then the login name)")
	lockWait := fs.Duration("lock-wait", 30*time.Second, "how long to wait for another run to finish")
	lockTimeout := fs.Duration("lock-timeout", 5*time.Second, "give up a statement that waits this long for a table lock (0: no limit)")
	stmtTimeout := fs.Duration("statement-timeout", 0, "give up a statement that runs this long (0: no limit)")
	allowChanged := fs.Bool("allow-changed", false, "run even though an applied file was edited or is gone")
	allowOutOfTurn := fs.Bool("allow-out-of-turn", false, "apply pending migrations that sort below ones already applied")
	strict := fs.Bool("lint", true, "refuse to apply a migration that lint finds an error in")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() > 0 {
		fs.Usage()
		return errUsage
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	t, files, err := c.open(ctx)
	if err != nil {
		return err
	}
	defer t.Close()
	if action == "up" && *strict {
		var bad []lint.Finding
		for _, f := range lint.CheckAll(files, lint.Options{}) {
			if f.Severity == lint.Error {
				bad = append(bad, f)
			}
		}
		if len(bad) > 0 {
			hist, err := t.History(ctx)
			if err != nil {
				return err
			}
			applied := state.Applied(hist)
			for _, f := range bad {
				if _, ok := applied[f.Version]; !ok {
					fmt.Fprintln(stderr, f.String())
					fmt.Fprintln(stderr, "  "+f.Advice)
					return fmt.Errorf("lint found an error in a pending migration; fix it, or pass -lint=false")
				}
			}
		}
	}
	line := func(e migrator.Event, what string) {
		fmt.Fprintf(stdout, "%04d  %-30s %-5s %s\n", e.Version, e.Name, e.Direction, what)
	}
	opt := migrator.Options{
		Target: t, Files: files, By: who(*by), Host: hostname(),
		LockWait: *lockWait, LockTimeout: *lockTimeout, StatementTimeout: *stmtTimeout,
		AllowChanged: *allowChanged, AllowOutOfTurn: *allowOutOfTurn, DryRun: *dry,
		OnEvent: func(e migrator.Event) {
			switch e.Kind {
			case "locked":
				fmt.Fprintf(stdout, "lock taken on %s\n", t.Describe())
			case "planned":
				line(e, "would run")
			case "done":
				line(e, short(time.Duration(e.TookMS)*time.Millisecond))
			case "failed":
				line(e, "failed")
			}
		},
	}
	var done []state.Record
	switch action {
	case "up":
		done, err = migrator.Up(ctx, opt, *to, *steps)
	case "down":
		done, err = migrator.Down(ctx, opt, *to, *steps)
	case "redo":
		done, err = migrator.Redo(ctx, opt)
	}
	if errors.Is(err, migrator.ErrNothing) {
		fmt.Fprintln(stdout, "nothing to do")
		return nil
	}
	if err != nil {
		return err
	}
	if *dry {
		fmt.Fprintf(stdout, "dry run: %d migration(s) would run\n", len(done))
		return nil
	}
	hist, err := t.History(ctx)
	if err != nil {
		return err
	}
	cur := migrator.Current(migrator.Plan(files, hist))
	fmt.Fprintf(stdout, "done: %d step(s), now at %04d\n", len(done), cur)
	return nil
}

func statusCmd(args []string, stdout, stderr io.Writer) error {
	fs := newFlags("status", stderr, "")
	c := addCommon(fs)
	format := fs.String("format", "text", "text or json")
	if err := fs.Parse(args); err != nil {
		return err
	}
	ctx := context.Background()
	t, files, err := c.open(ctx)
	if err != nil {
		return err
	}
	defer t.Close()
	hist, err := t.History(ctx)
	if err != nil {
		return err
	}
	plan := migrator.Plan(files, hist)
	problems := migrator.Verify(plan)
	if *format == "json" {
		for i := range plan {
			plan[i].File = nil
		}
		enc := json.NewEncoder(stdout)
		enc.SetIndent("", "  ")
		return enc.Encode(map[string]any{"current": migrator.Current(plan), "migrations": plan, "problems": problems})
	}
	tw := tabwriter.NewWriter(stdout, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "VERSION\tNAME\tSTATE\tAPPLIED\tBY")
	pending := 0
	for _, s := range plan {
		at, who := "", ""
		if s.Record != nil {
			at, who = s.Record.At.Local().Format("2006-01-02 15:04"), s.Record.By
		}
		st := string(s.State)
		if s.OutOfTurn {
			st += " (out of turn)"
		}
		if s.State == migrator.Pending {
			pending++
		}
		fmt.Fprintf(tw, "%04d\t%s\t%s\t%s\t%s\n", s.Version, s.Name, st, at, who)
	}
	_ = tw.Flush()
	fmt.Fprintf(stdout, "\n%s: at %04d, %d pending\n", t.Describe(), migrator.Current(plan), pending)
	if n := len(problems); n > 0 {
		fmt.Fprintf(stdout, "%d problem(s); run migrato verify\n", n)
	}
	return nil
}

func verifyCmd(args []string, stdout, stderr io.Writer) error {
	fs := newFlags("verify", stderr, "")
	c := addCommon(fs)
	if err := fs.Parse(args); err != nil {
		return err
	}
	ctx := context.Background()
	t, files, err := c.open(ctx)
	if err != nil {
		return err
	}
	defer t.Close()
	hist, err := t.History(ctx)
	if err != nil {
		return err
	}
	problems := migrator.Verify(migrator.Plan(files, hist))
	for _, p := range problems {
		fmt.Fprintf(stdout, "%s: %s\n", p.Kind, p.Message)
	}
	if len(problems) > 0 {
		return errFailed
	}
	fmt.Fprintf(stdout, "ok: %d file(s) match the history of %s\n", len(files), t.Describe())
	return nil
}

func historyCmd(args []string, stdout, stderr io.Writer) error {
	fs := newFlags("history", stderr, "")
	c := addCommon(fs)
	n := fs.Int("n", 20, "how many rows, newest first (0: all)")
	format := fs.String("format", "text", "text or json")
	if err := fs.Parse(args); err != nil {
		return err
	}
	ctx := context.Background()
	t, _, err := c.open(ctx)
	if err != nil {
		return err
	}
	defer t.Close()
	hist, err := t.History(ctx)
	if err != nil {
		return err
	}
	if *n > 0 && len(hist) > *n {
		hist = hist[len(hist)-*n:]
	}
	if *format == "json" {
		enc := json.NewEncoder(stdout)
		enc.SetIndent("", "  ")
		return enc.Encode(hist)
	}
	tw := tabwriter.NewWriter(stdout, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "WHEN\tVERSION\tNAME\tDIRECTION\tTOOK\tBY\tHOST")
	for i := len(hist) - 1; i >= 0; i-- {
		r := hist[i]
		fmt.Fprintf(tw, "%s\t%04d\t%s\t%s\t%s\t%s\t%s\n", r.At.Local().Format("2006-01-02 15:04"), r.Version, r.Name, r.Direction, short(r.Took), r.By, r.Host)
	}
	return tw.Flush()
}

func lockCmd(args []string, stdout, stderr io.Writer) error {
	fs := newFlags("lock", stderr, "")
	c := addCommon(fs)
	if err := fs.Parse(args); err != nil {
		return err
	}
	ctx := context.Background()
	t, _, err := c.open(ctx)
	if err != nil {
		return err
	}
	defer t.Close()
	h, err := t.Holder(ctx)
	if err != nil {
		return err
	}
	if h == nil {
		fmt.Fprintln(stdout, "free: no run holds the lock")
		return nil
	}
	fmt.Fprintf(stdout, "held by %s\n", h)
	return nil
}

func newCmd(args []string, stdout, stderr io.Writer) error {
	fs := newFlags("new", stderr, "<name>")
	dir := fs.String("dir", "migrations", "directory of migration files")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() == 0 {
		fs.Usage()
		return errUsage
	}
	name := fs.Arg(0)
	for _, a := range fs.Args()[1:] {
		name += "_" + a
	}
	p, err := migration.Create(*dir, name, time.Now())
	if err != nil {
		return err
	}
	fmt.Fprintln(stdout, p)
	return nil
}
