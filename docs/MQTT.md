# The home-automation view

The running system (`solcharge run <configuration file>`) publishes what it sees
and what it can reach to the site's message broker, over the connection it
already reads the site's measurements through. A home-automation system that
supports MQTT discovery (Home Assistant does) then shows it as devices without
any code of its own: one **site device**, and one **device per controlled load**.
The layout is this project's own; nothing here depends on any other system's
topics.

The view is read-only. The system subscribes to one topic of the home-automation
system, its birth message (see [Recovery](#recovery)), and accepts nothing else
from it. Publishing never holds up control: if the broker is slow, blocked or
failing, the system keeps deciding on time and the view catches up when the
broker answers, showing only the newest state, never a backlog.

## Names

Three installation settings name what is published; each has a default. They are
the optional `home_automation` section of the installation configuration (see
`examples/ocpp-charger.yaml`).

| Setting | Default | Used for |
| --- | --- | --- |
| `home_automation.base_topic` | `solcharge` | The topic every state and availability message is published under (`<base>`). |
| `home_automation.discovery_prefix` | `homeassistant` | The prefix the home-automation system discovers devices under (`<prefix>`). |
| `home_automation.node_id` | `solcharge` | The node id of the site device and the first part of every entity's unique id (`<node>`). |

`<load>` is a load's name as the installation configuration gives it, in lower
case, with anything but letters, digits, `-` and `_` replaced by `_` (a load
named `Charger 1` is `charger_1`). Two loads whose names reduce to the same text
get a numeric suffix (`_2`, `_3`) in the order the file lists them.

The values below are written for the defaults and a load named `charger`.

## Availability: is the system there?

| Topic | Payload | Retained |
| --- | --- | --- |
| `<base>/status` | `online` or `offline` | yes |

`offline` is the system's **last will**, set when it connects: the broker
publishes it by itself if the system's connection ends without a clean
disconnect (the process crashed or was killed, the host lost power or its
network). A dropped connection fires it at once; a connection that goes silent
fires it once the broker has heard nothing for one and a half times the
keepalive, `tuning.broker_keepalive` (default `30s`, so within 45 s). A clean
stop publishes `offline` itself, waiting a bounded time for the broker, before it
disconnects, since a clean disconnect fires no will. `online` is published on
each connection, after the freshness and availability topics below, so what the
broker kept from before is never shown as current.

Every entity below lists `<base>/status` in its availability, so when it reads
`offline` the site and every load show as unavailable.

## The site device

Device `<node>` (named "Solcharge site"). Four measurements, each a sensor with
its own freshness topic and a diagnostic binary sensor that shows whether it is
fresh.

| Entity | Value topic | Meaning |
| --- | --- | --- |
| `real_grid_w` (Grid power) | `<base>/site/real_grid_w` | The grid power reading as the meter gives it, in watts, positive for import. |
| `control_grid_w` (Grid power used for control) | `<base>/site/control_grid_w` | The grid figure the system decided on. It equals the real grid reading except where simulated draw is added to the real reading. |
| `solar_w` (Solar generation) | `<base>/site/solar_w` | Solar generation in watts. Present only when the installation configuration binds a solar measurement. |
| `surplus_w` (Surplus) | `<base>/site/surplus_w` | The solar generation left after the house load, in watts: the loads' fresh draw less the grid reading, with a declared site battery's charging counted in and its discharge taken off. Only a load whose own draw is fresh counts. |

Values are plain decimal text with one decimal place (`-3000.0`), retained.

Each measurement's freshness topic:

| Topic | Payload | Retained |
| --- | --- | --- |
| `<base>/site/<entity>/freshness` | `online` (fresh) or `offline` (stale) | yes |

A reading is stale when it is older than its configured freshness bound, is
missing, was delivered by the broker as retained or redelivered, is not a number,
or lies outside its plausible range. The surplus is stale whenever the grid
reading, or a declared battery's power, is stale. The system judges freshness
again every decision bound on its own clock, from the last readings it saw, so
the view shows stale within that time even if deciding itself has stopped.

An entity's availability lists two topics, with `availability_mode: all`: the
system status and its own freshness topic. A stale value therefore shows as
**unavailable**, never as its last value. The binary sensor
`<entity>_fresh` reads its state from the freshness topic (`online` is on) and
lists only the system status, so it shows **off** while stale.

## A load's device

Device `<node>_<load>`, named for the load, attached to the site device. One
entity per load:

| Entity | Topic | Meaning |
| --- | --- | --- |
| `draw_w` (Draw) | `<base>/load/<load>/draw_w` | The load's own measured draw in watts, one decimal, retained. |
| freshness | `<base>/load/<load>/draw_w/freshness` | `online` or `offline`, judged as for a site measurement. |
| availability | `<base>/load/<load>/availability` | `online` or `offline`, retained: whether the system can reach the load. |

The entity lists, with `availability_mode: all`, the system status, the load's
own availability and its draw's freshness. A load's availability is `offline`
when the system has not heard from it within the configured loss bound
(`tuning.loss_bound`), or when it has no link to it. One unreachable load shows
unavailable alone: the site and every other load keep their state. This is the
load's reachability, not whether a vehicle is plugged in, which is a different
report.

### A load's state and reason

Two more entities on the same device say what the load is doing and why, in
words a household member can read:

| Entity | Topic | Meaning |
| --- | --- | --- |
| `state` (State, an enum sensor) | `<base>/load/<load>/state` | One of `faulted`, `not responding`, `under commissioning`, `reached`, `idle`, `running`, `held` or `off`, retained. The first that applies wins, in that order. `reached`: the load's demands have reached their target (a request in force masks it: a forced run is held, a stop is off). `idle`: the load reports itself satisfied, which is never a fault. `running`: it is commanded above zero. `off`: a stop request, or no demand covers the time, or the load has no standing demand at all. `held`: command zero while a demand or a forced run governs it. A lost load shows unavailable, not a state. |
| `reason` (Reason) | `<base>/load/<load>/reason` | The reason for the load's current command in plain words, retained. Where it is longer than 255 characters, the state is cut at a word boundary to at most 255 characters and ends with `…`. |
| attributes | `<base>/load/<load>/reason/attributes` | JSON `{"reason": "<the whole reason>"}`, retained: the reason is always here in full. |
| freshness | `<base>/load/<load>/decision/freshness` | `online` or `offline`, retained: `offline` once the latest decision is older than the decision bound (`tuning.decision_bound`); a decision exactly that old is still `online`. |

Both entities list, with `availability_mode: all`, the system status, the
load's own availability and the decision freshness, so each shows
**unavailable**, never its last value, while the load is lost or the decision
is too old. They go unavailable on the publisher's tick, so up to one tick (one decision bound) after the decision goes stale, the same granularity as the load's other entities. When the battery is covering the site's draw and a demand is kept
off it, the reason says so and names the battery.

## A simulated run

A run of `solcharge simulate` adds to the view, so a trial is never taken for a live system.

| Entity | Topic | Meaning |
| --- | --- | --- |
| `run_mode` (Run mode), diagnostic, on the site device | `<base>/site/run_mode` | `simulated devices on scripted site measurements` or `simulated devices on real site measurements`, retained. Absent from a run with no simulated device. |

Each simulated load's device is named `<load> (simulated)` and carries the controls that set what a household sets on it. A simulated charger carries two, which set its vehicle:

| Entity | Command topic | State topic | Payload |
| --- | --- | --- | --- |
| `vehicle_connected` (switch) | `<base>/load/<load>/vehicle_connected/set` | `<base>/load/<load>/vehicle_connected` | `ON` or `OFF` |
| `state_of_charge` (number, %) | `<base>/load/<load>/state_of_charge/set` | `<base>/load/<load>/state_of_charge` | a number from 0 to 100 |

A simulated on/off load driven by a device profile that reports the device satisfied carries one control instead; a continuous load, or a load whose profile reports no satisfied state, carries none:

| Entity | Command topic | State topic | Payload |
| --- | --- | --- | --- |
| `satisfied` (switch, "Has all it needs") | `<base>/load/<load>/satisfied/set` | `<base>/load/<load>/satisfied` | `ON` (it has all it needs: it draws nothing whatever it is commanded and reports itself satisfied) or `OFF` (in need: it draws as commanded; the state a load starts in when nothing is kept) |

A command is acted on only if it is published while the system runs: a retained or redelivered one is ignored, as
is a payload that is not one of the above or is out of range. The state topics are retained and show the device's
state, which is kept across a restart of the run.

## Discovery

Each entity is announced, retained, as JSON on

```
<prefix>/sensor/<node>/<entity>/config              site sensors
<prefix>/binary_sensor/<node>/<entity>_fresh/config site fresh/stale indicators
<prefix>/sensor/<node>_<load>/draw_w/config         a load's draw
<prefix>/sensor/<node>_<load>/state/config          a load's state
<prefix>/sensor/<node>_<load>/reason/config         a load's reason
<prefix>/sensor/<node>/run_mode/config              a simulated run's mode
<prefix>/switch/<node>_<load>/vehicle_connected/config   a simulated load's controls
<prefix>/number/<node>_<load>/state_of_charge/config
```

The JSON carries `name`, `unique_id` (`<node>_<entity>`, `<node>_<load>_draw_w`,
`<node>_<entity>_fresh`), `state_topic`, `availability` (a list of `{"topic":
...}`), `availability_mode`, `payload_available` / `payload_not_available`
(`online` / `offline`), the unit and device class for sensors, and `device`
(`identifiers`, `name`, and for a load `via_device`, the site node).

## Recovery

The view recovers without anyone acting:

- **The system's link to the broker returns.** On every connection the system
  publishes every announcement, then every freshness and availability topic,
  then every value, then `online` on `<base>/status`.
- **The home-automation system restarts.** It announces itself on
  `<prefix>/status` with the payload `online`. The system subscribes to that
  topic and, on each such message received while it runs, announces everything
  again as above. A retained copy of the message, which every connection delivers,
  needs nothing: the connection's own announcement already covered it.
- **The broker is slow or blocked.** Nothing waits for it; when it answers, the
  newest state is published and only what changed.

What the home-automation system recorded while the link was down is not
recovered: the view shows the state from the return onward.

If the system cannot publish, it says so once in its log and again when it can.
