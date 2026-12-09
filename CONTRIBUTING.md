# Contributing

Issues and pull requests are welcome.

- Keep to the standard library; migrato speaks the PostgreSQL protocol
  itself and should go on having no dependencies.
- Run `go test -race ./...` and `golangci-lint run` before opening a pull
  request. The tests that need a server run when
  `MIGRATO_TEST_DATABASE_URL` names a database they may create and drop
  tables in; CI runs them against PostgreSQL 14 and 17.
- A new lint rule belongs in `internal/lint`, with cases that should and
  should not trigger it, and a line in `docs/lint.md`. Rules look at words,
  not a full parse; prefer missing a case to crying wolf.
- The history table only ever gains rows. Do not change its columns
  without a way to upgrade tables that already exist.
- The panel is plain HTML, CSS and JavaScript under `internal/server/ui`.
  The content security policy forbids inline scripts and styles, including
  `style` attributes.
- Commit messages follow [Conventional Commits](https://www.conventionalcommits.org/).
