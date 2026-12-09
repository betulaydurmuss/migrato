package lint

import (
	"strings"
	"testing"

	"github.com/betulaydurmuss/migrato/internal/migration"
)

func mig(t *testing.T, src string) *migration.Migration {
	t.Helper()
	m, err := migration.Parse("0042_test.sql", []byte(src))
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func rules(fs []Finding) string {
	var out []string
	for _, f := range fs {
		out = append(out, f.Rule)
	}
	return strings.Join(out, " ")
}

func TestRules(t *testing.T) {
	cases := []struct {
		name, up, want string
	}{
		{"new table and its index", "CREATE TABLE IF NOT EXISTS notes (id bigint);\nCREATE INDEX notes_id ON notes (id);", ""},
		{"index on an existing table", "CREATE INDEX orders_customer ON public.orders (customer_id);", "blocking-index"},
		{"unique index on only", "CREATE UNIQUE INDEX x ON ONLY orders (a);", "blocking-index"},
		{"concurrently in a transaction", "CREATE INDEX CONCURRENTLY x ON orders (a);", "concurrently-in-transaction"},
		{"drop concurrently in a transaction", "DROP INDEX CONCURRENTLY x;", "concurrently-in-transaction"},
		{"own transaction", "BEGIN;\nSELECT 1;\nCOMMIT;", "transaction-control transaction-control"},
		{"not null without default", "ALTER TABLE users ADD COLUMN plan text NOT NULL;", "not-null-without-default"},
		{"not null with default", "ALTER TABLE users ADD COLUMN plan text NOT NULL DEFAULT 'free';", ""},
		{"nullable column", "ALTER TABLE users ADD COLUMN nickname text;", ""},
		{"volatile default", "ALTER TABLE users ADD COLUMN token uuid DEFAULT gen_random_uuid();", "volatile-default"},
		{"stable default", "ALTER TABLE users ADD COLUMN seen_at timestamptz DEFAULT now();", ""},
		{"type change", "ALTER TABLE orders ALTER COLUMN total TYPE numeric(12,2);", "column-type-change"},
		{"set data type", "ALTER TABLE orders ALTER total SET DATA TYPE bigint;", "column-type-change"},
		{"set not null", "ALTER TABLE orders ALTER COLUMN placed_at SET NOT NULL;", "set-not-null"},
		{"drop not null", "ALTER TABLE orders ALTER COLUMN placed_at DROP NOT NULL;", ""},
		{"foreign key", "ALTER TABLE orders ADD CONSTRAINT fk FOREIGN KEY (customer_id) REFERENCES customers (id);", "constraint-not-valid"},
		{"foreign key not valid", "ALTER TABLE orders ADD CONSTRAINT fk FOREIGN KEY (customer_id) REFERENCES customers (id) NOT VALID;", ""},
		{"check", "ALTER TABLE orders ADD CHECK (total >= 0);", "constraint-not-valid"},
		{"column with reference", "ALTER TABLE orders ADD COLUMN coupon_id bigint REFERENCES coupons (id);", "constraint-not-valid"},
		{"unique", "ALTER TABLE users ADD CONSTRAINT users_email UNIQUE (email);", "unique-constraint"},
		{"unique using index", "ALTER TABLE users ADD CONSTRAINT users_email UNIQUE USING INDEX users_email_idx;", ""},
		{"drop column", "ALTER TABLE users DROP COLUMN IF EXISTS legacy_flag;", "drop-column"},
		{"drop constraint", "ALTER TABLE users DROP CONSTRAINT users_email;", ""},
		{"drop default", "ALTER TABLE users ALTER COLUMN plan DROP DEFAULT;", ""},
		{"two actions", "ALTER TABLE users ADD COLUMN a int NOT NULL, DROP COLUMN b, ALTER COLUMN c TYPE text;", "not-null-without-default drop-column column-type-change"},
		{"numeric in an action", "ALTER TABLE t ADD COLUMN p numeric(10, 2) NOT NULL DEFAULT 0;", ""},
		{"rename", "ALTER TABLE users RENAME COLUMN name TO full_name;", "rename"},
		{"drop table", "DROP TABLE IF EXISTS old_sessions;", "drop-table"},
		{"truncate", "TRUNCATE audit_log;", "truncate"},
		{"update all", "UPDATE users SET plan = 'free';", "unbounded-dml"},
		{"update some", "UPDATE users SET plan = 'free' WHERE plan IS NULL;", ""},
		{"delete all", "DELETE FROM sessions;", "unbounded-dml"},
		{"vacuum full", "VACUUM FULL orders;", "table-rewrite"},
		{"lock", "LOCK TABLE orders IN SHARE MODE;", "lock-table"},
		{"words inside strings", "INSERT INTO notes (body) VALUES ('DROP TABLE users; TRUNCATE x');", ""},
		{"ignored", "-- migrato:ignore drop-table\nDROP TABLE old_sessions;", ""},
		{"ignore covers listed rules only", "-- migrato:ignore truncate, rename\nDROP TABLE old_sessions;", "drop-table"},
		{"fresh table alterations", "CREATE TABLE t (a int);\nALTER TABLE t ADD COLUMN b int NOT NULL;\nALTER TABLE t ALTER COLUMN a SET NOT NULL;", ""},
	}
	for _, c := range cases {
		m := mig(t, "-- migrate:up\n"+c.up+"\n-- migrate:down\nSELECT 1;\n")
		if got := rules(Check(m, Options{})); got != c.want {
			t.Errorf("%s: got %q, want %q", c.name, got, c.want)
		}
	}
}

func TestFileLevel(t *testing.T) {
	m := mig(t, "-- migrate:no-transaction\n-- migrate:up\nCREATE INDEX CONCURRENTLY a ON t (a);\nCREATE INDEX CONCURRENTLY b ON t (b);\n")
	fs := Check(m, Options{})
	if got := rules(fs); got != "several-without-transaction irreversible" {
		t.Fatalf("%q", got)
	}
	if fs[0].Line != 2 || fs[1].Line != 2 {
		t.Fatalf("lines %+v", fs)
	}
	m = mig(t, "-- migrate:up\nSELECT 1;\n-- migrate:down\n-- migrato:ignore irreversible\n")
	if fs := Check(m, Options{}); len(fs) != 0 {
		t.Fatalf("%+v", fs)
	}
	m = mig(t, "-- migrate:up\nTRUNCATE t;\n")
	if got := rules(Check(m, Options{Disabled: []string{"irreversible"}})); got != "truncate" {
		t.Fatalf("%q", got)
	}
}

func TestFindingPlace(t *testing.T) {
	m := mig(t, "-- A comment.\n-- migrate:up\nCREATE TABLE a (id int);\n\n-- slow on a big table\nCREATE INDEX x\n  ON orders (customer_id);\n-- migrate:down\nDROP INDEX x;\nDROP TABLE a;\n")
	fs := Check(m, Options{})
	if len(fs) != 1 {
		t.Fatalf("%+v", fs)
	}
	f := fs[0]
	if f.Line != 6 || f.File != "0042_test.sql" || f.Version != 42 || f.SQL != "CREATE INDEX x" || f.Severity != Warning || f.Advice == "" {
		t.Fatalf("%+v", f)
	}
	if !strings.HasPrefix(f.String(), "0042_test.sql:6: warning: CREATE INDEX on orders") {
		t.Fatal(f.String())
	}
}

func TestSummaries(t *testing.T) {
	seen := map[string]bool{}
	for _, r := range Rules {
		if seen[r.Name] || r.Summary == "" || r.Advice == "" || r.Severity.rank() > 2 {
			t.Errorf("rule %+v", r)
		}
		seen[r.Name] = true
	}
	fs := []Finding{{Severity: Notice}, {Severity: Error}, {Severity: Warning}, {Severity: Warning}}
	if Worst(fs) != Error || Count(fs)[Warning] != 2 || Worst(nil) != "" {
		t.Fatal("tally")
	}
}
