# Migration files

A migration is one `.sql` file in the migrations directory (`-dir`,
`migrations` by default). Its name is a number, an underscore and words:

```
0001_create_customers.sql
0002_create_products.sql
20260301093000_add_order_notes.sql
```

The number is the version. Migrations run in version order; leading zeros
only keep the directory sorted. Use small numbers or timestamps, not both.
`migrato new add order notes` creates the next file with the right number
and an empty template. Other files in the directory, and directories, are
ignored.

## Sections

```sql
-- Comments above the first marker describe the migration.
-- migrate:up
ALTER TABLE orders ADD COLUMN gift_note text;

-- migrate:down
ALTER TABLE orders DROP COLUMN gift_note;
```

`-- migrate:up` is required and comes once. `-- migrate:down` is optional;
a migration without one, or with only comments in it, cannot be rolled
back, and `down` and `redo` refuse to pass it. Only comments may come
before `-- migrate:up`, and the only other marker is
`-- migrate:no-transaction`, which goes above it. A misspelt marker is an
error rather than a comment, so a typo cannot quietly change what runs.

## Transactions

By default a section runs inside one transaction together with the row
that records it in the history. If any statement fails, nothing changes
and nothing is recorded; the error names the file, line and column the
server pointed at:

```
migrato up: 0003_cmd_broken.sql:3:8 (up): ERROR: column "nope" does not exist (SQLSTATE 42703); rolled back, nothing changed
```

Some statements refuse to run inside a transaction: `CREATE INDEX
CONCURRENTLY`, `DROP INDEX CONCURRENTLY`, `REINDEX CONCURRENTLY`,
`VACUUM`. Mark their file with `-- migrate:no-transaction`. migrato then
splits the section at semicolons (outside strings, quoted names, dollar
quotes and comments) and runs each statement on its own, recording the
migration once they have all succeeded. If one fails, the statements
before it stay done and the migration is not recorded, so keep such files
to a single statement, ideally one that tolerates being run again
(`IF NOT EXISTS`).

## Timeouts

`-lock-timeout` (5 s by default) is set for every migration. A statement
that waits longer than that for a table lock fails instead of waiting. This
matters more than it looks: an `ALTER TABLE` queued behind a long-running
query also blocks every query that arrives after it, so a migration that
waits politely can take the application down. Failing fast and retrying
later is kinder. `-statement-timeout` limits how long a statement may run
at all; it is off by default.

## The history

The history table (`migrato_history`, or `-table`, which may be
schema-qualified) is created on the first run. Every apply and every roll
back adds a row: version, name, checksum of the up section, direction,
time, duration, who (`-by`, `$MIGRATO_BY` or the login name) and the host.
Rows are never updated or deleted; a migration is applied if its latest
row says up.

## Checksums

The checksum covers the up section, with line endings and trailing blanks
evened out so a checkout on Windows matches one on Linux. Editing the up
section of an applied migration changes it, and `migrato verify` and
`migrato up` report the file as edited. Editing the down section, or the
comments above the first marker, does not.

When `verify` reports an edited file, decide which is right. If the
database matches the old SQL, put the file back and add a new migration.
If the edit was cosmetic, run with `-allow-changed` once. Either way, an
applied migration is history, not a draft.

## Out of turn

A pending migration numbered below one already applied usually comes from
a branch merged late. `up` refuses to apply it unless told
`-allow-out-of-turn`, because it may assume a schema that has moved on.

## Locking

Every run takes a session-level advisory lock in the database before it
reads the history, and keeps it until it is done. Two deploys that start
at once therefore run one after the other; the second waits `-lock-wait`
(30 s by default), then gives up and names who holds the lock:

```
migrato up: another migration run holds the lock: pid 4212 (migrato) as deploy from 10.0.3.7, connected 2026-03-01T09:00:00Z; waited 30s
```

The key is derived from the database name and the history table, so two
applications with their own tables in one database do not wait for each
other. If a runner dies, PostgreSQL drops its lock with its connection.
