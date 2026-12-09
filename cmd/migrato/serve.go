package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/betulaydurmuss/migrato/internal/lint"
	"github.com/betulaydurmuss/migrato/internal/logging"
	"github.com/betulaydurmuss/migrato/internal/migrator"
	"github.com/betulaydurmuss/migrato/internal/server"
	"github.com/betulaydurmuss/migrato/internal/state"
)

func init() {
	register(command{"serve", "host the panel", serveCmd})
}

func serveCmd(args []string, stdout, stderr io.Writer) error {
	fs := newFlags("serve", stderr, "")
	c := addCommon(fs)
	addr := fs.String("addr", "127.0.0.1:8754", "listen address")
	listenAny := fs.Bool("listen-any", false, "permit an address other than loopback")
	token := fs.String("token", os.Getenv("MIGRATO_TOKEN"), "panel token (default $MIGRATO_TOKEN)")
	allowApply := fs.Bool("allow-apply", false, "let the panel run migrations, not only show them")
	lockWait := fs.Duration("lock-wait", 30*time.Second, "for panel runs: how long to wait for another run")
	lockTimeout := fs.Duration("lock-timeout", 5*time.Second, "for panel runs: give up a statement waiting this long for a table lock")
	disable := fs.String("disable", "", "comma-separated lint rules to skip")
	poll := fs.Duration("poll", 3*time.Second, "how often to look for runs made elsewhere")
	logFormat := fs.String("log-format", "text", "log format: text or json")
	logLevel := fs.String("log-level", "info", "log level")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() > 0 {
		fs.Usage()
		return errUsage
	}
	if err := checkListen(*addr, *listenAny); err != nil {
		return err
	}
	if *listenAny && *token == "" {
		return errors.New("-listen-any needs -token (or $MIGRATO_TOKEN): the panel shows your schema")
	}
	log, err := logging.New(stderr, *logFormat, *logLevel)
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	reader, _, err := c.open(ctx)
	if err != nil {
		return err
	}
	defer reader.Close()
	mode, dir := "live", *c.dir
	if *c.demo {
		mode, dir = "demo", "(built in)"
	} else if abs, err := filepath.Abs(dir); err == nil {
		dir = abs
	}
	opt := server.Options{
		Reader: reader,
		Files:  c.files,
		Lint:   lint.Options{Disabled: splitList(*disable)},
		Run:    migrator.Options{Host: hostname(), LockWait: *lockWait, LockTimeout: *lockTimeout},
		Log:    log,
		Token:  *token,
		Poll:   *poll,
		Meta:   server.Meta{Version: version, Started: time.Now().UTC(), Mode: mode, Target: reader.Describe(), Dir: dir},
	}
	switch {
	case *c.demo:
		// The demo's past includes an edited file on purpose; let the
		// button work anyway.
		opt.Run.AllowChanged = true
		opt.Connect = func(context.Context) (state.Target, error) { return keepOpen{reader}, nil }
	case *allowApply:
		cfg, err := c.config()
		if err != nil {
			return err
		}
		opt.Connect = func(ctx context.Context) (state.Target, error) {
			return state.OpenPostgres(ctx, cfg, *c.table)
		}
	}
	if _, err := c.files(); err != nil {
		log.Warn("migration files", "error", err)
	}
	s := server.New(opt)
	go s.Watch(ctx)
	srv := &http.Server{Handler: s, ReadHeaderTimeout: 5 * time.Second, IdleTimeout: 2 * time.Minute}
	ln, err := net.Listen("tcp", *addr)
	if err != nil {
		return err
	}
	link := panelURL(ln.Addr().String(), *token)
	log.Info("panel", "url", link, "target", reader.Describe(), "mode", mode, "apply", opt.Connect != nil)
	fmt.Fprintf(stdout, "panel: %s\n", link)
	errc := make(chan error, 1)
	go func() { errc <- srv.Serve(ln) }()
	select {
	case err = <-errc:
		return err
	case <-ctx.Done():
	}
	shutdown, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	return srv.Shutdown(shutdown)
}

// keepOpen hands the demo's memory target to a run without letting the
// run close it.
type keepOpen struct{ state.Target }

func (keepOpen) Close() error { return nil }

// checkListen refuses an address outside loopback unless allowed.
func checkListen(addr string, any bool) error {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return fmt.Errorf("listen address %q: %w", addr, err)
	}
	if any || strings.EqualFold(host, "localhost") {
		return nil
	}
	if ip := net.ParseIP(host); ip != nil && ip.IsLoopback() {
		return nil
	}
	return fmt.Errorf("refusing to listen on %q: use a loopback address or pass -listen-any", addr)
}

func panelURL(addr, token string) string {
	u := url.URL{Scheme: "http", Host: addr, Path: "/"}
	if token != "" {
		u.RawQuery = url.Values{"token": {token}}.Encode()
	}
	return u.String()
}

func readFile(p string) ([]byte, error) { return os.ReadFile(p) } //nolint:gosec // a path the user named

func baseName(p string) string { return filepath.Base(p) }
