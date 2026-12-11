# solcharge

Solar-aware scheduler for household loads: shares spare solar between controllable loads (an EV charger over
OCPP, a heat pump hot water system, …) by priority, while keeping grid import to a minimum.

**Status:** work in progress; nothing usable yet.

## Build checks

Go standard library only; `go test -short ./...` runs every fast test with nothing else installed.
The checks run through [task](https://taskfile.dev), locally and in CI alike:

- `task check:round` — a build's checks, run on every pull request on Linux amd64 and macOS arm64: vet and
  compile everything (slow tests included), build the static linux/amd64 binary, and run the fast tests of the
  packages the change affects relative to `origin/main`. Fails a fast test over the per-test budget and checks
  over the build budget (both in `Taskfile.yml`).
- `task check:full` — every test, slow ones included; the scheduled daily run on `main` runs this.
- `task check:daily` — the latest scheduled run's verdict: `green`, `red` (with the run link and the failing
  tests), `none` or `unknown`. Needs an authenticated `gh`.
- `task test:slow PKG=./internal/tools/...` — an area's slow tests, on demand.

A slow test skips under `testing.Short()`. Tests that need recorded site days read them only from
`$SOLCHARGE_REAL_DAYS` and skip when it is unset.
Pending and excluded parity differences are logged, not failed; `go test -v ./internal/oracle/` shows them.
