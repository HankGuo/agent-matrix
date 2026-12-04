# Contributing

Thanks for helping. Agent Matrix is small on purpose — please keep it that way.

## Setup

```bash
git clone https://github.com/HankGuo/agent-matrix.git
cd agent-matrix
go build -o agent-matrix .
./agent-matrix
```

Then open <http://localhost:26817>. The first visit forces administrator
bootstrap; afterwards the WebUI generates the exact `setup.sh` command an agent
needs to self-register.

## Before a PR

```bash
go test -race ./...   # unit tests, including the security-hardening suite
go vet ./...
gofmt -l .            # must print nothing
CGO_ENABLED=0 go build -o agent-matrix .
```

CI runs all of the above on every push, plus `go mod tidy` to catch a drifted
`go.mod` / `go.sum`.

## Design rules

- **Target machines run no daemon.** The agent side is outbound-only by
  contract. Do not introduce an inbound connection or a background service on
  the target host — that is the property that makes onboarding cheap.
- **One Go binary.** SQLite, not a database server. Keep the deployment to a
  single file plus its data directory.
- **Authentication is mandatory for anything privileged.** The bootstrap flow
  must stay intact: no unauthenticated endpoint may register an agent, read
  state, or dispatch a task.
- **Do not weaken the trusted-proxy logic.** `clientIP` in `security_test.go`
  pins the contract: `X-Forwarded-For` is honoured only from configured proxy
  addresses. If you change it, extend that test first.
- **Keep the WebUI dependency-free.** It is served as static files; do not
  introduce a build step for the server side.

## Commit messages

Use conventional prefixes, e.g. `feat:`, `fix:`, `docs:`, `test:`, `refactor:`.
One logical change per commit.

## Reporting security issues

Please follow [SECURITY.md](./SECURITY.md) instead of opening a public issue.

## License

MIT — see [LICENSE](./LICENSE).
