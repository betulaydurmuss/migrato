// Package lint looks for statements that are safe on a laptop and hurt
// in production: locks that stop writes, table rewrites, constraints
// checked under an exclusive lock, and changes that break code still
// running against the old schema.
package lint

import (
	"fmt"
	"slices"
	"sort"
	"strings"

	"github.com/betulaydurmuss/migrato/internal/migration"
)

// Severity orders findings. An error fails the migration on a real
// database or very likely will; a warning needs a person to agree.
type Severity string

// Severities, from worst.
const (
	Error   Severity = "error"
	Warning Severity = "warning"
	Notice  Severity = "notice"
)

func (s Severity) rank() int {
	switch s {
	case Error:
		return 0
	case Warning:
		return 1
	}
	return 2
}

// Rule describes one check.
type Rule struct {
	Name     string   `json:"name"`
	Severity Severity `json:"severity"`
	Summary  string   `json:"summary"`
	Advice   string   `json:"advice"`
}

// Rules lists every check, in the order the documentation gives them.
var Rules = []Rule{
	{"concurrently-in-transaction", Error, "CONCURRENTLY cannot run inside a transaction", "Add -- migrate:no-transaction above -- migrate:up and keep the statement alone in its file."},
	{"transaction-control", Error, "BEGIN, COMMIT or ROLLBACK inside a migration", "migrato opens and closes the transaction itself; remove these, or use -- migrate:no-transaction."},
	{"not-null-without-default", Error, "a NOT NULL column without a default fails on a table with rows", "Add the column as NULL, backfill it, then SET NOT NULL in a later migration; or give it a DEFAULT."},
	{"blocking-index", Warning, "CREATE INDEX without CONCURRENTLY blocks writes to the table while it builds", "Use CREATE INDEX CONCURRENTLY in a -- migrate:no-transaction migration."},
	{"volatile-default", Warning, "a volatile DEFAULT rewrites the whole table under an exclusive lock", "Add the column without a default, set the default after, and backfill in batches."},
	{"column-type-change", Warning, "changing a column's type usually rewrites the table under an exclusive lock", "Add a new column, backfill it, switch the code over, then drop the old one."},
	{"set-not-null", Warning, "SET NOT NULL scans the whole table under an exclusive lock", "Add CHECK (col IS NOT NULL) NOT VALID, VALIDATE it in a later migration, then SET NOT NULL, which uses the check."},
	{"constraint-not-valid", Warning, "a new foreign key or check is verified row by row under a lock", "Add it with NOT VALID, then ALTER TABLE ... VALIDATE CONSTRAINT in a later migration."},
	{"unique-constraint", Warning, "a new UNIQUE or PRIMARY KEY constraint builds its index under an exclusive lock", "Build a unique index CONCURRENTLY first, then ADD CONSTRAINT ... USING INDEX."},
	{"drop-column", Warning, "dropping a column breaks code that still reads it", "Stop using the column in the code and deploy that first."},
	{"drop-table", Warning, "dropping a table breaks code that still reads it and loses its data", "Make sure nothing reads it; keep a dump if the data may be wanted."},
	{"rename", Warning, "renaming a table or column breaks code that uses the old name", "Add the new name alongside (a view or a new column), move the code, then remove the old one."},
	{"truncate", Warning, "TRUNCATE empties a table", "Make sure that is meant; it cannot be rolled back once committed."},
	{"unbounded-dml", Warning, "UPDATE or DELETE without WHERE touches every row in one transaction", "Add a WHERE clause, or backfill in batches outside migrations."},
	{"table-rewrite", Warning, "VACUUM FULL and CLUSTER rewrite the table under an exclusive lock", "Run maintenance outside migrations, at a quiet hour, or use pg_repack."},
	{"lock-table", Notice, "LOCK TABLE holds a lock until the migration commits", "Keep the rest of the migration short."},
	{"several-without-transaction", Warning, "several statements without a transaction can stop half way", "Give each CONCURRENTLY statement its own migration."},
	{"irreversible", Notice, "no down section: this migration cannot be rolled back", "Write a down section, or add -- migrato:ignore irreversible to say it is deliberate."},
}

// RuleByName finds a rule.
func RuleByName(name string) (Rule, bool) {
	for _, r := range Rules {
		if r.Name == name {
			return r, true
		}
	}
	return Rule{}, false
}

// Finding is one problem in one statement.
type Finding struct {
	Rule     string   `json:"rule"`
	Severity Severity `json:"severity"`
	Message  string   `json:"message"`
	Advice   string   `json:"advice"`
	Version  int64    `json:"version"`
	File     string   `json:"file"`
	Line     int      `json:"line"`
	SQL      string   `json:"sql"`
}

func (f Finding) String() string {
	return fmt.Sprintf("%s:%d: %s: %s [%s]", f.File, f.Line, f.Severity, f.Message, f.Rule)
}

// Options adjust the checks.
type Options struct {
	// Disabled rules are not reported at all.
	Disabled []string
}

// Check looks at one migration's up section.
func Check(m *migration.Migration, opt Options) []Finding {
	c := &checker{m: m, opt: opt, created: map[string]bool{}}
	stmts := migration.Split(m.Up)
	for _, st := range stmts {
		c.statement(st)
	}
	sort.SliceStable(c.out, func(i, j int) bool { return c.out[i].Line < c.out[j].Line })
	return c.out
}

// CheckAll checks several migrations, worst findings first within a file.
func CheckAll(ms []*migration.Migration, opt Options) []Finding {
	var out []Finding
	for _, m := range ms {
		out = append(out, Check(m, opt)...)
	}
	return out
}

// Count tallies findings by severity.
func Count(fs []Finding) map[Severity]int {
	out := map[Severity]int{}
	for _, f := range fs {
		out[f.Severity]++
	}
	return out
}

// Worst is the most severe of the findings, or "".
func Worst(fs []Finding) Severity {
	var w Severity
	for _, f := range fs {
		if w == "" || f.Severity.rank() < w.rank() {
			w = f.Severity
		}
	}
	return w
}

type checker struct {
	m       *migration.Migration
	opt     Options
	created map[string]bool
	out     []Finding
}

func (c *checker) ignored(rule string, comments []string) bool {
	if slices.Contains(c.opt.Disabled, rule) {
		return true
	}
	return false
}

func (c *checker) report(rule string, st migration.Statement, message string) {
	if c.ignored(rule, st.Comments) {
		return
	}
	r, _ := RuleByName(rule)
	if message == "" {
		message = r.Summary
	}
	c.out = append(c.out, Finding{
		Rule: rule, Severity: r.Severity, Message: message, Advice: r.Advice,
		Version: c.m.Version, File: c.m.File, Line: c.m.UpLine + st.Line - 1, SQL: firstLine(st.SQL),
	})
}

func firstLine(sql string) string {
	line, _, _ := strings.Cut(sql, "\n")
	if len(line) > 120 {
		line = line[:117] + "..."
	}
	return line
}

// name normalises a table name for comparison: quotes off, schema kept.
func name(w string) string {
	return strings.ToLower(strings.ReplaceAll(w, `"`, ""))
}

// at reports whether ws starts with the given words.
func at(ws []string, words ...string) bool {
	if len(ws) < len(words) {
		return false
	}
	for i, w := range words {
		if ws[i] != w {
			return false
		}
	}
	return true
}

// skipIfExists moves past IF EXISTS / IF NOT EXISTS.
func skipIfExists(ws []string) []string {
	if at(ws, "IF", "NOT", "EXISTS") {
		return ws[3:]
	}
	if at(ws, "IF", "EXISTS") {
		return ws[2:]
	}
	return ws
}

func (c *checker) statement(st migration.Statement) {
	ws := migration.Words(st.SQL)
	if len(ws) == 0 {
		return
	}
	switch {
	case at(ws, "BEGIN") || at(ws, "START", "TRANSACTION") || at(ws, "COMMIT") || at(ws, "END") || at(ws, "ROLLBACK") || at(ws, "SAVEPOINT"):
		if !c.m.NoTx {
			c.report("transaction-control", st, "")
		}
	case at(ws, "CREATE", "TABLE") || at(ws, "CREATE", "UNLOGGED", "TABLE"):
		rest := ws[2:]
		if rest[0] == "TABLE" {
			rest = rest[1:]
		}
		rest = skipIfExists(rest)
		if len(rest) > 0 {
			c.created[name(rest[0])] = true
		}
	case at(ws, "CREATE", "INDEX") || at(ws, "CREATE", "UNIQUE", "INDEX"):
		c.createIndex(st, ws)
	case at(ws, "DROP", "INDEX") || at(ws, "REINDEX"):
		if slices.Contains(ws, "CONCURRENTLY") && !c.m.NoTx {
			c.report("concurrently-in-transaction", st, "")
		}
	case at(ws, "DROP", "TABLE"):
		c.report("drop-table", st, "")
	case at(ws, "TRUNCATE"):
		c.report("truncate", st, "")
	case at(ws, "UPDATE") || at(ws, "DELETE", "FROM"):
		if !slices.Contains(ws, "WHERE") {
			c.report("unbounded-dml", st, "")
		}
	case at(ws, "VACUUM") && slices.Contains(ws, "FULL"), at(ws, "CLUSTER"):
		c.report("table-rewrite", st, "")
	case at(ws, "LOCK"):
		c.report("lock-table", st, "")
	}
}

func (c *checker) createIndex(st migration.Statement, ws []string) {
	concurrently := slices.Contains(ws, "CONCURRENTLY")
	if concurrently {
		if !c.m.NoTx {
			c.report("concurrently-in-transaction", st, "")
		}
		return
	}
	i := slices.Index(ws, "ON")
	if i < 0 || i+1 >= len(ws) {
		return
	}
	table := ws[i+1]
	if table == "ONLY" && i+2 < len(ws) {
		table = ws[i+2]
	}
	if c.created[name(table)] {
		return
	}
	c.report("blocking-index", st, fmt.Sprintf("CREATE INDEX on %s without CONCURRENTLY blocks writes to it while the index builds", name(table)))
}
