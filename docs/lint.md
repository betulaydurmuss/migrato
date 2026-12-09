# Lint rules

`migrato lint` reads the up section of every migration and reports
statements that are fine on a laptop and hurt on a busy table. It works
from the words of each statement, not a full SQL parse, and it knows
nothing about table sizes, so it errs on the side of saying something.
`migrato up` refuses to apply a pending migration with an error-level
finding unless given `-lint=false`.

```
migrato lint                     # every file in ./migrations
migrato lint -strict             # fail on warnings too
migrato lint -format github      # annotations in a GitHub Actions log
migrato lint path/to/0014_x.sql  # just these files
migrato lint -rules              # the list below
```

Statements on a table created earlier in the same migration are not
reported: a new table has no rows and no readers.

## Silencing

Put `-- migrato:ignore rule-name` (several names separated by commas or
spaces) on a comment line directly above the statement. For `irreversible`
and `several-without-transaction`, which are about the whole file, the
comment may go anywhere in it. `-disable rule,rule` turns rules off for a
whole run.

## Rules

| Rule | Severity | What it catches |
|---|---|---|
| `concurrently-in-transaction` | error | CONCURRENTLY cannot run inside a transaction. Add -- migrate:no-transaction above -- migrate:up and keep the statement alone in its file. |
| `transaction-control` | error | BEGIN, COMMIT or ROLLBACK inside a migration. migrato opens and closes the transaction itself; remove these, or use -- migrate:no-transaction. |
| `not-null-without-default` | error | A NOT NULL column without a default fails on a table with rows. Add the column as NULL, backfill it, then SET NOT NULL in a later migration; or give it a DEFAULT. |
| `blocking-index` | warning | CREATE INDEX without CONCURRENTLY blocks writes to the table while it builds. Use CREATE INDEX CONCURRENTLY in a -- migrate:no-transaction migration. |
| `volatile-default` | warning | A volatile DEFAULT rewrites the whole table under an exclusive lock. Add the column without a default, set the default after, and backfill in batches. |
| `column-type-change` | warning | Changing a column's type usually rewrites the table under an exclusive lock. Add a new column, backfill it, switch the code over, then drop the old one. |
| `set-not-null` | warning | SET NOT NULL scans the whole table under an exclusive lock. Add CHECK (col IS NOT NULL) NOT VALID, VALIDATE it in a later migration, then SET NOT NULL, which uses the check. |
| `constraint-not-valid` | warning | A new foreign key or check is verified row by row under a lock. Add it with NOT VALID, then ALTER TABLE ... VALIDATE CONSTRAINT in a later migration. |
| `unique-constraint` | warning | A new UNIQUE or PRIMARY KEY constraint builds its index under an exclusive lock. Build a unique index CONCURRENTLY first, then ADD CONSTRAINT ... USING INDEX. |
| `drop-column` | warning | Dropping a column breaks code that still reads it. Stop using the column in the code and deploy that first. |
| `drop-table` | warning | Dropping a table breaks code that still reads it and loses its data. Make sure nothing reads it; keep a dump if the data may be wanted. |
| `rename` | warning | Renaming a table or column breaks code that uses the old name. Add the new name alongside (a view or a new column), move the code, then remove the old one. |
| `truncate` | warning | TRUNCATE empties a table. Make sure that is meant; it cannot be rolled back once committed. |
| `unbounded-dml` | warning | UPDATE or DELETE without WHERE touches every row in one transaction. Add a WHERE clause, or backfill in batches outside migrations. |
| `table-rewrite` | warning | VACUUM FULL and CLUSTER rewrite the table under an exclusive lock. Run maintenance outside migrations, at a quiet hour, or use pg_repack. |
| `lock-table` | notice | LOCK TABLE holds a lock until the migration commits. Keep the rest of the migration short. |
| `several-without-transaction` | warning | Several statements without a transaction can stop half way. Give each CONCURRENTLY statement its own migration. |
| `irreversible` | notice | No down section: this migration cannot be rolled back. Write a down section, or add -- migrato:ignore irreversible to say it is deliberate. |

## Doing it the slow, safe way

Most warnings have the same cure: split one blocking step into several
that each hold a lock briefly, across separate migrations and deploys.

Making a column required on a big table:

```sql
-- 0020: cheap, takes a lock only for a moment
ALTER TABLE orders ADD CONSTRAINT orders_placed_at_not_null
    CHECK (placed_at IS NOT NULL) NOT VALID;

-- 0021: scans the table, but lets reads and writes go on
ALTER TABLE orders VALIDATE CONSTRAINT orders_placed_at_not_null;

-- 0022: PostgreSQL 12 and later see the valid check and skip the scan
ALTER TABLE orders ALTER COLUMN placed_at SET NOT NULL;
ALTER TABLE orders DROP CONSTRAINT orders_placed_at_not_null;
```

An index on a busy table:

```sql
-- migrate:no-transaction
-- migrate:up
CREATE INDEX CONCURRENTLY IF NOT EXISTS orders_shipped_idx ON orders (shipped_at);

-- migrate:down
DROP INDEX CONCURRENTLY IF EXISTS orders_shipped_idx;
```

If a concurrent build fails it leaves an invalid index behind; the
`IF NOT EXISTS` would then skip it. Drop it and run again.
