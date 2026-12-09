# How migrato is put together

```
cmd/migrato         up, down, redo, status, verify, history, lock, lint, new, serve
internal/pg         a PostgreSQL client: startup, TLS, SCRAM, queries, errors, cancel
internal/migration  migration files: names, sections, checksums, splitting SQL
internal/lint       the rules
internal/state      the history, the lock, running a step; PostgreSQL and memory
internal/migrator   planning against the history and running under the lock
internal/demo       an invented shop's migrations and four months of history
internal/server     the panel's API, its live stream, the embedded page
```

## Talking to PostgreSQL

migrato has no dependencies, so `internal/pg` speaks version 3 of the
wire protocol itself: the startup message, an optional TLS upgrade,
cleartext, md5 and SCRAM-SHA-256 authentication, the simple query
protocol for migrations (several statements in one message, which the
server runs in one implicit transaction unless told otherwise) and the
extended protocol for its own parameterised queries. Server errors keep
their fields, including the position, which is how a failure is reported
as `file:line:column`. When a context ends mid-query the client sends a
cancel request on a second connection, the way `psql` does on Ctrl-C.

## A run

`migrator.Up`, `Down` and `Redo` share one shape:

1. create the history table if it is missing;
2. take the advisory lock, waiting up to `-lock-wait`;
3. read the history under the lock, so two runners cannot plan from the
   same stale picture;
4. line the files up with the history (`migrator.Plan`) and decide the
   steps, refusing on edited, missing or out-of-turn files unless told;
5. run each step through the target and record it;
6. release the lock, even after a failure.

Each stage is reported as an `Event`, which the command line prints and
the panel streams.

## Targets

`state.Target` is the interface the migrator runs against. `Postgres`
keeps one connection: the lock is a session lock, so it must be held on
the connection that runs the SQL. `Memory` keeps the history in a slice,
pretends each statement takes a moment, and can be told to fail; the demo
and most tests use it.

## The panel

The server reads with one connection behind a mutex and opens a fresh one
for each run, so a long migration does not stall the pages. Files are read
again on each request, so an edit shows without a restart. A watcher polls
the history every few seconds and tells the page when a run made
elsewhere, by a deploy or a colleague, has changed it.
