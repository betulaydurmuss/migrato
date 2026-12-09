package migration

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"testing/fstest"
	"time"
)

const ordersIndex = `-- Speeds up the customer page.
-- migrate:no-transaction
-- migrate:up
CREATE INDEX CONCURRENTLY orders_customer_idx ON orders (customer_id);

-- migrate:down
DROP INDEX CONCURRENTLY orders_customer_idx;
`

func TestParse(t *testing.T) {
	m, err := Parse("0007_orders_customer_idx.sql", []byte(strings.ReplaceAll(ordersIndex, "\n", "\r\n")))
	if err != nil {
		t.Fatal(err)
	}
	if m.Version != 7 || m.Name != "orders_customer_idx" || !m.NoTx || m.UpLine != 4 || m.DownLine != 7 || !m.Reversible() {
		t.Fatalf("%+v", m)
	}
	if strings.Contains(m.Up, "\r") || !strings.Contains(m.Down, "DROP INDEX") {
		t.Fatalf("sections %q %q", m.Up, m.Down)
	}
	if m.Title() != "0007 orders_customer_idx" {
		t.Fatal(m.Title())
	}
	unix, _ := Parse("0007_orders_customer_idx.sql", []byte(ordersIndex))
	if unix.Checksum != m.Checksum {
		t.Fatal("line endings change the checksum")
	}
	edited, _ := Parse("0007_orders_customer_idx.sql", []byte(strings.Replace(ordersIndex, "customer_id", "customer_id, placed_at", 1)))
	if edited.Checksum == m.Checksum {
		t.Fatal("an edit kept the checksum")
	}
	downOnly, _ := Parse("0007_orders_customer_idx.sql", []byte(strings.Replace(ordersIndex, "DROP INDEX CONCURRENTLY orders_customer_idx;", "-- cannot be undone", 1)))
	if downOnly.Checksum != m.Checksum || downOnly.Reversible() {
		t.Fatal("down section affects the checksum or reversibility")
	}
}

func TestParseErrors(t *testing.T) {
	cases := map[string][2]string{
		"no marker":        {"0001_a.sql", "CREATE TABLE a();"},
		"sql before up":    {"0001_a.sql", "CREATE TABLE a();\n-- migrate:up\nSELECT 1;"},
		"down first":       {"0001_a.sql", "-- migrate:down\nDROP TABLE a;"},
		"two ups":          {"0001_a.sql", "-- migrate:up\nSELECT 1;\n-- migrate:up\nSELECT 2;"},
		"late directive":   {"0001_a.sql", "-- migrate:up\n-- migrate:no-transaction\nSELECT 1;"},
		"typo":             {"0001_a.sql", "-- migrate:no-transactions\n-- migrate:up\nSELECT 1;"},
		"empty up":         {"0001_a.sql", "-- migrate:up\n-- nothing yet\n-- migrate:down\n"},
		"bad name":         {"create_users.sql", "-- migrate:up\nSELECT 1;"},
		"capitals":         {"0001_Create.sql", "-- migrate:up\nSELECT 1;"},
		"version zero":     {"0000_init.sql", "-- migrate:up\nSELECT 1;"},
		"huge version":     {"9999999999999999999_x.sql", "-- migrate:up\nSELECT 1;"},
		"double extension": {"0001_a.sql.sql", "-- migrate:up\nSELECT 1;"},
	}
	for name, c := range cases {
		if _, err := Parse(c[0], []byte(c[1])); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestLoad(t *testing.T) {
	fsys := fstest.MapFS{
		"db/0002_b.sql":    {Data: []byte("-- migrate:up\nSELECT 2;")},
		"db/0010_c.sql":    {Data: []byte("-- migrate:up\nSELECT 10;")},
		"db/0001_a.sql":    {Data: []byte("-- migrate:up\nSELECT 1;")},
		"db/README.md":     {Data: []byte("notes")},
		"db/seed/0001.sql": {Data: []byte("ignored, a directory")},
	}
	ms, err := Load(fsys, "db")
	if err != nil {
		t.Fatal(err)
	}
	var got []int64
	for _, m := range ms {
		got = append(got, m.Version)
	}
	if !reflect.DeepEqual(got, []int64{1, 2, 10}) {
		t.Fatal(got)
	}
	fsys["db/02_b_again.sql"] = &fstest.MapFile{Data: []byte("-- migrate:up\nSELECT 2;")}
	fsys["db/0003_broken.sql"] = &fstest.MapFile{Data: []byte("SELECT 3;")}
	_, err = Load(fsys, "db")
	if err == nil || !strings.Contains(err.Error(), "also used by") || !strings.Contains(err.Error(), "0003_broken.sql") {
		t.Fatalf("%v", err)
	}
}

func TestCreate(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "migrations")
	now := time.Date(2026, 3, 1, 9, 30, 0, 0, time.UTC)
	p, err := Create(dir, "Create Users!", now)
	if err != nil {
		t.Fatal(err)
	}
	if filepath.Base(p) != "0001_create_users.sql" || err != nil {
		t.Fatal(p)
	}
	p, _ = Create(dir, "add email", now)
	if filepath.Base(p) != "0002_add_email.sql" {
		t.Fatal(p)
	}
	src, _ := os.ReadFile(p)
	if _, err := Parse(filepath.Base(p), []byte(strings.Replace(string(src), "-- migrate:up\n", "-- migrate:up\nSELECT 1;", 1))); err != nil {
		t.Fatalf("template does not parse once filled: %v", err)
	}
	stamped := t.TempDir()
	if err := os.WriteFile(filepath.Join(stamped, "20260101120000_init.sql"), []byte("-- migrate:up\nSELECT 1;"), 0o600); err != nil {
		t.Fatal(err)
	}
	p, _ = Create(stamped, "next", now)
	if filepath.Base(p) != "20260301093000_next.sql" {
		t.Fatal(p)
	}
	if _, err := Create(dir, "!!!", now); err == nil {
		t.Fatal("empty name accepted")
	}
}

func TestSplit(t *testing.T) {
	sql := `-- the table
CREATE TABLE notes (body text DEFAULT 'a;b', "odd;name" int);

/* a block; comment /* nested; */ still */
CREATE FUNCTION f() RETURNS trigger AS $body$
BEGIN
  RAISE NOTICE 'x;y';
  RETURN NEW;
END;
$body$ LANGUAGE plpgsql;
INSERT INTO notes VALUES (E'it\'s; fine', 1);
  ;
-- migrato:ignore drop-table
-- because nobody reads it
DROP TABLE old_notes`
	st := Split(sql)
	if len(st) != 4 {
		for _, s := range st {
			t.Logf("%d: %q", s.Line, s.SQL)
		}
		t.Fatalf("%d statements", len(st))
	}
	if st[0].Line != 2 || !reflect.DeepEqual(st[0].Comments, []string{"the table"}) || !strings.HasSuffix(st[0].SQL, `"odd;name" int)`) {
		t.Fatalf("%+v", st[0])
	}
	if st[1].Line != 5 || !strings.HasSuffix(st[1].SQL, "LANGUAGE plpgsql") {
		t.Fatalf("%+v", st[1])
	}
	if !strings.Contains(st[2].SQL, `it\'s; fine`) {
		t.Fatalf("%+v", st[2])
	}
	if st[3].Line != 15 || !reflect.DeepEqual(st[3].Comments, []string{"migrato:ignore drop-table", "because nobody reads it"}) {
		t.Fatalf("%+v", st[3])
	}
	if got := Split("  -- only a comment\n;;\n"); len(got) != 0 {
		t.Fatalf("%+v", got)
	}
}

func TestWords(t *testing.T) {
	got := Words(`alter table "Orders" add column note text default 'x y' not null; -- drop table`)
	want := []string{"ALTER", "TABLE", `"Orders"`, "ADD", "COLUMN", "NOTE", "TEXT", "DEFAULT", "'", "NOT", "NULL", ";"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("%q", got)
	}
	got = Words("create index on public.orders using btree (a, b) where x = $$y$$")
	if !reflect.DeepEqual(got, []string{"CREATE", "INDEX", "ON", "PUBLIC.ORDERS", "USING", "BTREE", "(", "A", ",", "B", ")", "WHERE", "X", "=", "$"}) {
		t.Fatalf("%q", got)
	}
}

func TestLocate(t *testing.T) {
	text := "SELECT 1;\nSELEC 2;\n-- ü\nX"
	cases := map[int][2]int{1: {1, 1}, 11: {2, 1}, 13: {2, 3}, 25: {4, 1}}
	for pos, want := range cases {
		if l, c := Locate(text, pos); l != want[0] || c != want[1] {
			t.Errorf("%d: %d:%d, want %v", pos, l, c, want)
		}
	}
}

func TestStripComments(t *testing.T) {
	got := StripComments("SELECT '--not' /* gone */ -- gone\n, 1")
	if strings.Contains(got, "gone") || !strings.Contains(got, "'--not'") {
		t.Fatalf("%q", got)
	}
}
