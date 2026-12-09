package main

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/betulaydurmuss/migrato/internal/lint"
	"github.com/betulaydurmuss/migrato/internal/pg"
)

func call(args ...string) (int, string, string) {
	var out, errb bytes.Buffer
	code := run(args, &out, &errb)
	return code, out.String(), errb.String()
}

func TestUsage(t *testing.T) {
	if code, _, stderr := call(); code != 2 || !strings.Contains(stderr, "verify") {
		t.Fatalf("%d %s", code, stderr)
	}
	if code, out, _ := call("version"); code != 0 || out != "migrato dev\n" {
		t.Fatal(out)
	}
	if code, _, stderr := call("sideways"); code != 2 || !strings.Contains(stderr, "unknown command") {
		t.Fatal(stderr)
	}
}

func TestDemoCommands(t *testing.T) {
	code, out, stderr := call("status", "-demo")
	if code != 0 || !strings.Contains(out, "0006     add_customer_phone") || !strings.Contains(out, "at 0012, 3 pending") || !strings.Contains(out, "1 problem(s)") {
		t.Fatalf("%d %s %s", code, out, stderr)
	}
	code, out, _ = call("status", "-demo", "-format", "json")
	var st struct {
		Current    int64
		Migrations []map[string]any
	}
	if code != 0 || json.Unmarshal([]byte(out), &st) != nil || st.Current != 12 || len(st.Migrations) != 15 {
		t.Fatalf("%d %s", code, out)
	}
	if code, out, _ := call("verify", "-demo"); code != 1 || !strings.HasPrefix(out, "changed: 0006_add_customer_phone.sql") {
		t.Fatalf("%d %s", code, out)
	}
	if code, out, _ := call("history", "-demo", "-n", "3"); code != 0 || strings.Count(out, "\n") != 4 || !strings.Contains(out, "customers_email_unique") {
		t.Fatalf("%d %s", code, out)
	}
	if code, out, _ := call("lock", "-demo"); code != 0 || !strings.HasPrefix(out, "free") {
		t.Fatal(out)
	}
	code, out, stderr = call("up", "-demo")
	if code != 1 || !strings.Contains(stderr, "refusing to run") {
		t.Fatalf("%d %s %s", code, out, stderr)
	}
	code, out, _ = call("up", "-demo", "-dry-run", "-allow-changed", "-steps", "2")
	if code != 0 || !strings.Contains(out, "0014  orders_shipped_at") || !strings.Contains(out, "2 migration(s) would run") {
		t.Fatalf("%d %s", code, out)
	}
	if code, _, stderr := call("down", "-demo"); code != 1 || !strings.Contains(stderr, "-steps N or -to VERSION") {
		t.Fatal(stderr)
	}
}

func write(t *testing.T, dir, name, src string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), []byte(src), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestLint(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, "0001_users.sql", "-- migrate:up\nCREATE TABLE users (id int);\n-- migrate:down\nDROP TABLE users;\n")
	code, out, _ := call("lint", "-dir", dir)
	if code != 0 || !strings.Contains(out, "0 error(s), 0 warning(s)") {
		t.Fatalf("%d %s", code, out)
	}
	write(t, dir, "0002_index.sql", "-- migrate:up\nCREATE INDEX users_id ON users (id);\n-- migrate:down\nDROP INDEX users_id;\n")
	if code, _, _ := call("lint", "-dir", dir); code != 0 {
		t.Fatal("a warning failed lint without -strict")
	}
	if code, _, _ := call("lint", "-dir", dir, "-strict"); code != 1 {
		t.Fatal("-strict passed a warning")
	}
	if code, _, _ := call("lint", "-dir", dir, "-strict", "-disable", "blocking-index"); code != 0 {
		t.Fatal("disabled rule still failed")
	}
	if code, _, stderr := call("lint", "-dir", dir, "-disable", "nope"); code != 1 || !strings.Contains(stderr, "no rule named") {
		t.Fatal(stderr)
	}
	write(t, dir, "0003_concurrently.sql", "-- migrate:up\nCREATE INDEX CONCURRENTLY a ON users (id);\n-- migrate:down\nDROP INDEX a;\n")
	code, out, _ = call("lint", "-dir", dir, "-format", "github")
	if code != 1 || !strings.Contains(out, "::error file=0003_concurrently.sql,line=2,title=concurrently-in-transaction::") {
		t.Fatalf("%d %s", code, out)
	}
	code, out, _ = call("lint", "-format", "json", filepath.Join(dir, "0002_index.sql"))
	var fs []lint.Finding
	if code != 0 || json.Unmarshal([]byte(out), &fs) != nil || len(fs) != 1 || fs[0].Line != 2 {
		t.Fatalf("%d %s", code, out)
	}
	if code, out, _ := call("lint", "-rules"); code != 0 || strings.Count(out, "\n") != len(lint.Rules) {
		t.Fatal(out)
	}
}

func TestNew(t *testing.T) {
	dir := t.TempDir()
	code, out, _ := call("new", "-dir", dir, "add", "user", "email")
	if code != 0 || filepath.Base(strings.TrimSpace(out)) != "0001_add_user_email.sql" {
		t.Fatalf("%d %q", code, out)
	}
	if code, _, _ := call("new", "-dir", dir); code != 2 {
		t.Fatal("no name accepted")
	}
}

func TestNoDatabase(t *testing.T) {
	t.Setenv("MIGRATO_DATABASE_URL", "")
	t.Setenv("DATABASE_URL", "")
	dir := t.TempDir()
	if code, _, stderr := call("status", "-dir", dir); code != 1 || !strings.Contains(stderr, "no database") {
		t.Fatal(stderr)
	}
}

func TestListenChecks(t *testing.T) {
	if checkListen("127.0.0.1:1", false) != nil || checkListen("localhost:1", false) != nil || checkListen("[::1]:1", false) != nil {
		t.Fatal("loopback refused")
	}
	if checkListen("0.0.0.0:1", false) == nil || checkListen("0.0.0.0:1", true) != nil {
		t.Fatal("-listen-any")
	}
	if code, _, stderr := call("serve", "-demo", "-addr", "0.0.0.0:0", "-listen-any"); code != 1 || !strings.Contains(stderr, "needs -token") {
		t.Fatal(stderr)
	}
	if u := panelURL("127.0.0.1:8754", "a b"); u != "http://127.0.0.1:8754/?token=a+b" {
		t.Fatal(u)
	}
	if short(300*time.Microsecond) != "<1ms" || short(1234*time.Millisecond) != "1.2s" || short(95*time.Second) != "1m35s" {
		t.Fatal(short(1234 * time.Millisecond))
	}
}

// TestPostgres runs the commands against a real database when
// MIGRATO_TEST_DATABASE_URL names one. It uses its own history table.
func TestPostgres(t *testing.T) {
	dsn := os.Getenv("MIGRATO_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("MIGRATO_TEST_DATABASE_URL not set")
	}
	cfg, err := pg.ParseURL(dsn)
	if err != nil {
		t.Fatal(err)
	}
	conn, err := pg.Connect(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	_, err = conn.Exec(context.Background(), "DROP TABLE IF EXISTS cmd_test_history, cmd_widgets")
	conn.Close()
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	write(t, dir, "0001_cmd_widgets.sql", "-- migrate:up\nCREATE TABLE cmd_widgets (id int);\n-- migrate:down\nDROP TABLE cmd_widgets;\n")
	write(t, dir, "0002_cmd_widgets_idx.sql", "-- migrate:no-transaction\n-- migrate:up\nCREATE INDEX CONCURRENTLY cmd_widgets_id ON cmd_widgets (id);\n-- migrate:down\nDROP INDEX CONCURRENTLY cmd_widgets_id;\n")
	write(t, dir, "0003_cmd_broken.sql", "-- migrate:up\nALTER TABLE cmd_widgets ADD COLUMN name text;\nSELECT nope FROM cmd_widgets;\n-- migrate:down\nALTER TABLE cmd_widgets DROP COLUMN name;\n")
	db := []string{"-db", dsn, "-dir", dir, "-table", "cmd_test_history"}
	with := func(args ...string) []string { return append(args, db...) }

	code, out, stderr := call(with("up", "-by", "test")...)
	if code != 1 || !strings.Contains(stderr, "0003_cmd_broken.sql:3:8 (up)") || !strings.Contains(stderr, "rolled back") || !strings.Contains(out, "0002  cmd_widgets_idx") {
		t.Fatalf("%d\n%s\n%s", code, out, stderr)
	}
	write(t, dir, "0003_cmd_broken.sql", "-- migrate:up\nALTER TABLE cmd_widgets ADD COLUMN name text;\n-- migrate:down\nALTER TABLE cmd_widgets DROP COLUMN name;\n")
	if code, out, stderr := call(with("up", "-by", "test")...); code != 0 || !strings.Contains(out, "now at 0003") {
		t.Fatalf("%d %s %s", code, out, stderr)
	}
	if code, out, _ := call(with("up")...); code != 0 || !strings.Contains(out, "nothing to do") {
		t.Fatal(out)
	}
	if code, out, _ := call(with("redo")...); code != 0 || !strings.Contains(out, "0003  cmd_broken                     down") {
		t.Fatal(out)
	}
	if code, out, _ := call(with("down", "-steps", "3")...); code != 0 || !strings.Contains(out, "now at 0000") {
		t.Fatal(out)
	}
	if code, out, _ := call(with("history", "-n", "0")...); code != 0 || strings.Count(out, "\n") != 9 {
		t.Fatal(out)
	}
}
