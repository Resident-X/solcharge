# solcharge

Solar-aware scheduler for household loads: shares spare solar between controllable loads (an EV charger over
OCPP, a heat pump hot water system, …) by priority, while keeping grid import to a minimum.

**Status:** work in progress. The single-charger system runs end to end in simulation: it validates a site's
configuration, commissions an EV charger over OCPP, and controls it from the site's measurements on a message
broker. It is not yet trialled at a real site. [`docs/SETUP.md`](docs/SETUP.md) is the setup guide; `task release`
builds the release directory (the static linux/amd64 binary, the example configuration, the setup documentation
and a checksum file).

## Build checks

Go standard library only; `go test -short ./...` runs every fast test with nothing else installed.
The checks run through [task](https://taskfile.dev), locally and in CI alike:

- `task check:round` — a build's checks, run on every pull request and every push to `main` on Linux amd64
  and macOS arm64: vet and compile everything (slow tests included), build the static linux/amd64 binary, and
  run the whole fast suite through Go's test cache, which re-runs only the tests whose code, imports or the
  files they read changed. Fails on a failing check or test, or a test still running at the hard limit
  (`TEST_TIMEOUT`); never on time. Reports the checks' time, the fast suite's time (its tests' reported times
  added up) and its slowest tests against their targets (all in `Taskfile.yml`), marks times from the cache, and
  names each fast test over the per-test target as a candidate to mark slow. CI keeps the
  cache: each push to `main` saves it, and pull requests start from the newest one `main` saved.
- `task check:full` — every test, slow ones included, with no cached result reused; the daily run on `main`
  runs this.
- `task check:daily` — the verdict of the latest full run on `main`, scheduled or started by hand (so a
  re-run after a fix clears a red one): `green`, `red` (with the run link and the failing tests), `none` or
  `unknown`. Needs an authenticated `gh`.
- `task test:slow PKG=./internal/tools/...` — an area's slow tests, on demand.

A slow test skips under `testing.Short()`. Tests that need recorded site days read them only from
`$SOLCHARGE_REAL_DAYS` and skip when it is unset.
Pending and excluded parity differences are logged, not failed; `go test -v ./internal/oracle/` shows them.
