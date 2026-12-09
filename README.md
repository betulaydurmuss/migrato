<p align="center">
  <picture>
    <source media="(prefers-color-scheme: dark)" srcset="docs/assets/wordmark-dark.svg">
    <img src="docs/assets/wordmark-light.svg" alt="migrato" width="460">
  </picture>
</p>

<p align="center">
  <a href="https://github.com/betulaydurmuss/migrato/actions/workflows/ci.yml"><img src="https://github.com/betulaydurmuss/migrato/actions/workflows/ci.yml/badge.svg" alt="ci"></a>
  <a href="https://github.com/betulaydurmuss/migrato/actions/workflows/codeql.yml"><img src="https://github.com/betulaydurmuss/migrato/actions/workflows/codeql.yml/badge.svg" alt="codeql"></a>
  <a href="go.mod"><img src="https://img.shields.io/badge/go-1.25-00add8" alt="go 1.25"></a>
  <a href="LICENSE"><img src="https://img.shields.io/badge/license-MIT-blue" alt="MIT"></a>
</p>

migrato applies SQL migrations to PostgreSQL. Migrations are plain `.sql`
files with an up and a down section. Each one runs in a transaction
together with the row that records it, so it either happens and is
written down, or neither. Runs take a lock in the database, so two
deploys that start at once go one after the other instead of both
applying the same migration.

It also reads the SQL before it runs: `migrato lint` points out the
statements that are quick on a laptop and lock a busy table for minutes,
and says what to do instead. And it notices when an applied file has been
edited since, or a migration from a late branch would land out of turn.

One binary, no dependencies; it speaks the PostgreSQL protocol itself.

![The migrations, with the database's place among them](docs/screenshots/ladder.png)

## Quick start

```sh
go install github.com/betulaydurmuss/migrato/cmd/migrato@latest

export MIGRATO_DATABASE_URL='postgres://app@localhost:5432/shop'

migrato new create customers      # migrations/0001_create_customers.sql
migrato up                        # apply what is pending
migrato status
migrato serve -demo               # the panel on http://127.0.0.1:8754/, an invented shop, no database needed
```

A migration:

```sql
-- migrate:up
CREATE TABLE customers (
    id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    email text NOT NULL
);

-- migrate:down
DROP TABLE customers;
```

## Commands

| Command | Does |
|---|---|
| `up` | Apply pending migrations, all of them or `-steps N` or `-to VERSION`. `-dry-run` lists them. |
| `down` | Roll back `-steps N`, or everything above `-to VERSION`. There is no default: say how far. |
| `redo` | Roll back the newest migration and apply it again, under one lock. |
| `status` | Every migration: applied, pending, edited since applied, or applied with its file gone. |
| `verify` | Exit 1 if an applied file was edited or deleted, or a pending one sorts below applied ones. |
| `history` | Who applied or rolled back what, when, from which host, and how long it took. |
| `lock` | Who holds the migration lock right now. |
| `lint` | Find statements that lock, rewrite or break things. `-format github` annotates pull requests. |
| `new` | Create the next migration file. |
| `serve` | The panel. Read-only unless `-allow-apply`. |

Every database command takes `-db` (or `$MIGRATO_DATABASE_URL`, then
`$DATABASE_URL`), `-dir` (`migrations`), `-table` (`migrato_history`) and
`-demo`.

## What a run does

```
$ migrato up
lock taken on postgres://app@db.internal:5432/shop (migrato_history)
0013  add_order_notes                up    6ms
0014  orders_shipped_at              up    2.4s
done: 2 step(s), now at 0014
```

1. Takes an advisory lock in the database, waiting up to `-lock-wait`
   (30 s) for another run to finish, then names who holds it.
2. Reads the history under the lock and refuses to start if an applied
   file was edited or deleted, or a pending one is out of turn.
3. Runs each migration in its own transaction with its history row.
   Every statement gets a `lock_timeout` (5 s), so a migration stuck
   behind a long query fails instead of blocking every query behind it.
4. On failure, rolls back and says where, as `file:line:column`.

Statements that cannot run in a transaction, such as `CREATE INDEX
CONCURRENTLY`, go in a file marked `-- migrate:no-transaction`.
[docs/migrations.md](docs/migrations.md) has the details.

## Lint

```
$ migrato lint
0014_orders_shipped_at.sql:4: warning: SET NOT NULL on orders.placed_at scans orders under an exclusive lock [set-not-null]
    ALTER TABLE orders ALTER COLUMN placed_at SET NOT NULL
    Add CHECK (col IS NOT NULL) NOT VALID, VALIDATE it in a later migration, then SET NOT NULL, which uses the check.
0014_orders_shipped_at.sql:5: warning: CREATE INDEX on orders without CONCURRENTLY blocks writes to it while the index builds [blocking-index]
    CREATE INDEX orders_shipped_idx ON orders (shipped_at)
    Use CREATE INDEX CONCURRENTLY in a -- migrate:no-transaction migration.
15 file(s): 0 error(s), 3 warning(s), 1 notice(s)
```

Eighteen rules, from `CONCURRENTLY` inside a transaction (which fails) to
renamed columns (which break the code still running). Errors stop `up`;
warnings stop `lint -strict`. Silence one statement with
`-- migrato:ignore rule-name` above it. See [docs/lint.md](docs/lint.md).

## The panel

`migrato serve` shows the migrations on one line with the database's
place marked, each migration's SQL with lint notes beside the lines they
are about, the history, and the lint report. It notices runs made
elsewhere within a few seconds.

| | |
|---|---|
| ![One migration](docs/screenshots/migration.png) | ![History](docs/screenshots/history.png) |
| ![A run, statement by statement](docs/screenshots/run.png) | ![Lint](docs/screenshots/lint.png) |

It follows the system's light or dark setting ([dark](docs/screenshots/dark.png)).
With `-allow-apply` it can also run migrations, showing each statement as
it starts. It listens on loopback unless `-listen-any` is given, which
then needs a token. See [SECURITY.md](SECURITY.md).

## In CI

[examples/github-actions.yml](examples/github-actions.yml) lints
migrations on pull requests and applies them on merge.
[deploy/docker-compose.yml](deploy/docker-compose.yml) runs migrations as
a one-shot service that the application can wait for.

## Building

```sh
make build     # bin/migrato
make test      # go test -race ./...
make test-db TEST_DB=postgres://postgres:secret@localhost:5432/migrato_test?sslmode=disable
make lint
```

[docs/architecture.md](docs/architecture.md) explains how the pieces fit.

## License

MIT
