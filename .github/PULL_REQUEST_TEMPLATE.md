## Summary

## Checklist

- [ ] `go test -race ./...` passes, and with `MIGRATO_TEST_DATABASE_URL` set if the change touches `internal/pg` or `internal/state`
- [ ] `golangci-lint run` is clean
- [ ] A new lint rule has cases in `internal/lint/lint_test.go` and a line in `docs/lint.md`
- [ ] The history table's columns are unchanged, or the change says how existing tables are upgraded
- [ ] No new dependencies
