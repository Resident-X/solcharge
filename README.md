# solcharge

Solar-aware scheduler for household loads. It shares the surplus from your solar between the loads you can control (an EV charger
over OCPP, a heat pump hot water system, and others later) by priority, while keeping what you import from the grid
to a minimum. It is one static program that reads your grid and solar power, decides what each load may draw, drives
each load, and shows everything to Home Assistant over MQTT.

It is for people who run their own solar and want their loads to use it, and for the installers who set that up.

## Status

Work in progress. The system runs end to end in simulation: it validates a site's configuration, commissions an EV
charger over OCPP, and controls it from the site's measurements on a message broker. It is not yet trialled at a real
site. To install it, follow [`docs/SETUP.md`](docs/SETUP.md) from the top: it takes you from the release page to a running
system. The same guide is the setup reference, and [`docs/MQTT.md`](docs/MQTT.md) is the broker contract.
`task release` builds the release directory (the static linux/amd64 binary, the example configuration, the setup
documentation, the licence and a checksum file).

## Safety and no warranty

This software controls high-power loads such as an EV charger. It is licensed under the Apache License 2.0
([`LICENSE`](LICENSE)) and comes with **no warranty and no liability**, as that licence says. A load is only ever
raised on fresh data, falls to its floor or off when anything is uncertain, and never exceeds the limits in your
configuration file; none of that replaces a correctly rated installation, your own protective devices or a
qualified electrician. Commission each load and confirm its fail-safe before relying on it.

## Build and test

You need the Go toolchain and nothing else: `go test -short ./...` runs every fast test, and
`CGO_ENABLED=0 go build ./cmd/solcharge` builds the program. The requirement graph in `specs/` is readable YAML. The
engine that manages it is not yet public, so the `sc:*` tasks need it; building and testing do not.

## Reporting

Use the forms under **Issues**: a problem, a request or a question. They ask what you were trying to achieve, what
happened or got in your way, and how much it matters, in your own terms. Leave out anything that identifies your
site (addresses, hostnames, serial numbers, credentials).

A security problem is reported privately, never as an issue: see [`SECURITY.md`](.github/SECURITY.md).

Every report is judged for the need behind it, which may differ from what was asked, and is closed with one of these
outcomes and the reason:

- **accepted**: it will be taken up, and the reply says what it became.
- **accepted in part**: part of it will be taken up; the reply says which and why not the rest.
- **reframed**: the need behind it differs from what was asked, and the reply says what will be done about that need.
- **declined**: it does not fit the system's direction, holds only for one site's setup, or would weaken a safety rule.
- **already covered**: the system already does it, or it is already planned; the reply points to where.
- **needs information**: the only outcome that stays open, with a specific question.

**Pull requests are not accepted yet.** Changes here are planned and proven through the requirement graph, which
outsiders cannot run until its engine is public. Reports are the way to contribute.

## Build checks in detail

Go standard library only; `go test -short ./...` runs every fast test with nothing else installed.
The checks run through [task](https://taskfile.dev), locally and in CI alike:

- `task check:round` — a build's checks, run on every pull request and every push to `main` on Linux amd64
  and macOS arm64: vet and compile everything (slow tests included), build the static linux/amd64 binary, and
  run the whole fast suite through Go's test cache, which re-runs only the tests whose code, imports or the
  files they read changed. Fails on a failing check or test, or a test still running at the hard limit
  (`TEST_TIMEOUT`); never on time. Reports the checks' time, the fast suite's time (its tests' times, counting
  subtests run side by side, added up) and its slowest tests against their targets (all in `Taskfile.yml`), marks times from the cache, and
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
