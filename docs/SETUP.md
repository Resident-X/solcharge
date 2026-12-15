# Setting up solcharge

This is written for someone who has only the release: the `solcharge` binary, the commented example
configuration in `examples/`, this guide, `STATE.md` and `MQTT.md`. `SHA256SUMS` lists the checksum of each file; check
them with `sha256sum -c SHA256SUMS` (or `shasum -a 256 -c SHA256SUMS`) before you install.

`solcharge` is one static program for Linux on amd64. It needs nothing installed beside it: no runtime, no
library, no service of its own. It reads one installation configuration file, and keeps what it must not lose
across a restart in one state file (see `STATE.md`), and publishes its site and loads to home automation over the
broker (see `MQTT.md`). It has four commands, in the order you use them:

```
solcharge validate <configuration file>
solcharge commission <configuration file> [load]
solcharge run <configuration file>
solcharge simulate <configuration file>
```

## 1. Write the configuration

Copy the example for your device type from `examples/` (today `ocpp-charger.yaml`, an EV charger driven over
OCPP) and change the values for your site. Each setting is described by the comment above it. The file is read
strictly: a misspelt or repeated item, a value out of range, or a missing value that bounds safety refuses the
whole file. Nothing in the file can be changed while the system runs; stop it, edit the file and start it again.

The settings you will certainly change:

- `broker.url`, `broker.username` and `broker.password_file`: your site's message broker, where every site
  measurement is read from. The password is never written in the file: put it in the file `broker.password_file`
  names, or set the environment variable `SOLCHARGE_MQTT_PASSWORD`, which is used in its place.
- `site.zone`, `site.hard_limit_a`, `site.import_limit_w` and `site.grid`: your site's time zone, supply limit,
  import limit and where its grid power is published on the broker (topic, field, unit and how fresh it must be).
- `ocpp.listen`: the address and port the system listens on for chargers.
- `state_dir`: the directory the state file lives in; it is created if it is missing, and the account that runs
  `solcharge` must be able to write it.
- `loads`: each controlled load, with its `charge_point_id` and its `hard_limit_a`. A charger is set to dial
  `ws://<this host>:<port>/ocpp/<its charge point id>`.

Optionally, state what your own charger and car are like in the load's entry; each key left out takes the device
type's own value, and the keys of a load commanded in watts end `_w` instead of `_a`:

- `response_time`: how long the charger and car take to follow a new limit (the charger type declares 10s). The
  fail-safe time must be longer than it plus `tuning.report_interval`.
- `resolution_a`: the finest step, in amps, the charger resolves a limit in (declared 0.5 A). `step_a` must be a
  whole multiple of it.
- `floor_a`: the lowest current, in amps, the load is run at, for a charger that needs more than the 6 A the
  charging standard defines. It may only be raised: not below the declared 6 A, not above `hard_limit_a`, and a whole
  number of steps.

A charger may be given a `hard_limit_a` up to 80 A, the most its signalling can express; set it from the charger's
rating.

## 2. Check it: `validate`

```
solcharge validate site.yaml
```

Prints every problem in the file, one per line with its place in the file, and exits with failure when the file is
refused; otherwise it says the file is valid and exits 0. It reads the one file and controls nothing. `commission`,
`run` and `simulate` refuse the same files with the same report.

## 3. Commission each load: `commission`

```
solcharge commission site.yaml
solcharge commission site.yaml charger
```

Before the system will start or raise a load, the load must pass a commissioning check. The check steps the load
across its range within every limit, compares what it does with its device type's declaration and the site's own
measurements, proves the device's own fail-safe engages, and prints a report of each step. Run it with the load
connected and the broker delivering the site's measurements; it listens for chargers as `run` does, so stop `run`
first. It takes several minutes, because it waits for the device's fail-safe to engage.

It exits 0 when every load it checked passed and 1 otherwise, and keeps the result in the state file. A pass is
for the device and the configuration it was earned on: a different device, or a changed load entry in the file,
needs the check again. Changing `response_time` or `resolution_a` in either direction, or lowering `floor_a`, needs
it again; raising `floor_a` does not. When a charger follows a step more slowly or more coarsely than stated, the
report names the value measured and the key to set. After upgrading from a version that declared a charger's most as
32 A, every existing pass is withdrawn once: run `commission` again. A load without a covering pass is neither started nor raised, and the control mode says
so, naming this command.

## 4. Run it: `run`

```
solcharge run site.yaml
```

The control mode. It runs the control loop on the real clock over each load's driver, on the site's measurements
as the broker delivers them, until it is stopped (SIGINT or SIGTERM). It shares the spare solar between your loads
and keeps grid import to a minimum; a load is never raised on stale or missing data, so with no measurement it holds
each load at its floor or off. If the broker cannot be reached it keeps trying and holds the loads safe until
readings arrive.

Run it under your host's service manager so it restarts after a reboot. It reads the state file once as it starts:
a missing, unreadable or newer-versioned file is reported once, and no load is started or raised until it is
commissioned again. Nothing is carried across a restart but the commissioning passes.

## 5. Try it first: `simulate`

```
solcharge simulate site.yaml
```

The simulation mode runs the system on the same file, as one process on this host, against a simulated charger
for each charger load and a simulated site meter. It needs no broker and no real charger, and it never controls a
real device: it listens for chargers on this host's loopback address only (127.0.0.1, at the port of
`ocpp.listen`), and each simulated charger dials that address with the load's `charge_point_id` and password. It
commissions each simulated charger before controlling it, in real time, so expect the check to take minutes, and it
keeps those passes for that run only: it never writes the state file. The simulated site's meter reads every 5s
unless the file's optional `simulation.meter_interval` sets another, which must be above 0s. Use it to see the system work before a
charger is installed, or to try a configuration safely.

## What leaves the host

Only the connection to the broker `broker.url` names, and the chargers that connect to `ocpp.listen`. The system
has no feature that sends site data anywhere else, and nothing off site is needed for it to control a load.
