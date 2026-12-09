# Security policy

## Reporting a vulnerability

Please report vulnerabilities privately through GitHub's
[security advisories](https://github.com/betulaydurmuss/migrato/security/advisories/new)
rather than a public issue.

## The database URL

The URL usually carries a password. Pass it in `$MIGRATO_DATABASE_URL`
rather than `-db` on a shared machine, where other users can read command
lines. A URL without a password takes it from `$PGPASSWORD`. migrato never
prints the password: everywhere it names the database it uses the URL
without it.

Give migrato a role that can change the schema and nothing more than the
migrations need; it does not need to be a superuser. Advisory locks and
`pg_stat_activity`, which `migrato lock` reads, work for ordinary roles,
though PostgreSQL hides another role's client address from them.

## Connections

`sslmode` follows libpq: `disable`, `prefer` (the default: encrypt if the
server offers it), `require` (encrypt, but do not check the certificate)
and `verify-full` (check the chain against the system roots and the host
name). Use `verify-full` across any network you do not trust. Passwords
are sent with SCRAM-SHA-256 when the server asks for it, as PostgreSQL does
by default; md5 and cleartext are supported only because older servers ask
for them.

## The panel

The panel shows the schema and its history, so it is not public:

- It listens on loopback unless `-listen-any` is given, and then it needs
  a token (`-token` or `$MIGRATO_TOKEN`), compared in constant time.
- It only looks unless started with `-allow-apply`. With it, a run needs
  the `X-Migrato-Action` header, which a page on another site cannot add
  to a form post, and a name for the history. The name is not
  authenticated: anyone with the token can type any name.
- Only one run from the panel goes at a time, and every run, from the panel
  or not, takes the same database lock.
- The pages are served under a strict content security policy with
  nothing inline. Request bodies are capped at 4 KB.

## Migrations are code

A migration runs with the privileges of the role in the URL. Review them
like code: `migrato lint` finds statements that lock or rewrite tables,
not statements that are malicious.
