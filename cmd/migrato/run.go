package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/betulaydurmuss/migrato/internal/lint"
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
