# The home-automation view

The running system (`solcharge run <configuration file>`) publishes what it sees
and what it can reach to the site's message broker, over the connection it
already reads the site's measurements through. A home-automation system that
supports MQTT discovery (Home Assistant does) then shows it as devices without
any code of its own: one **site device**, and one **device per controlled load**.
The layout is this project's own; nothing here depends on any other system's
topics.

People act on the system through its commands: a one-off request to a load and
a change of the standing policy, each answered (see [One-off
requests](#one-off-requests-ask-a-load-and-see-the-answer) and [The standing
policy](#the-standing-policy-change-it-and-read-what-is-in-force)), and the plain
controls on each load's device. Besides those command topics, the system
subscribes only to the home-automation system's birth message (see
[Recovery](#recovery)). Publishing never holds up control: if the broker is slow, blocked or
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

The site device also announces `time_zone` (Time zone), diagnostic, on `<base>/site/time_zone`, retained: the
site's time zone as the standard time zone database names it (such as `Europe/London`). The card shows and takes
every time in it.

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

Two entities on each load's device say what the load is doing and why, in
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

A forced run, one-off or scheduled, that a limit holds below the power it asks
for runs at the highest step that fits, from off too, goes back up as room
returns, and says so: `The forced run is limited to 2.415 kW by the site's
import limit.` With no room for the load's floor it is off: `The forced run is
not running. The site's import limit leaves no room for it.` A one-off run
keeps its `It holds until…` sentence after either. The level is in whole watts
and the limit is the one giving the lowest level: `the site's hard limit`, `the
site's import limit`, `the policy's peak-import cap`, or the load's own maximum,
named for what sets it (`the load's hard limit`, `the site's hard limit` or
`the device's maximum`). Where two give the same level a hard limit is named
before an import limit, and the site's import limit before the policy's cap. No
other load is lowered to make room for the run. Stale data, a fault, a lost
link, a device protection and an unconfirmed fail-safe are said in place of
these words.

A load held off by a stop request says so in its reason, whatever else
also holds it (a load that is lost or faulted shows that instead):
`Stopped at the household's request. It holds until 17:30 on Sat 3 Jan.` for a stop
with an end (minutes, never seconds, as today, tomorrow or a dated day, and the year only for an end a year or more away),
`… It holds until its session ends or it is withdrawn.` for a stop with no end on a load with
sessions, and `… It holds until withdrawn.` for one on a load without. A stop with an end
adds the other ways it can finish sooner: `… It holds until 17:30 on Sat 3 Jan, or sooner if
its session ends or it is withdrawn.` on a load with sessions, and `… or sooner
if it is withdrawn.` on a load without. The reason changes at the decision the
stop lapses or is withdrawn. A stop that a device's minimum on time defers is
not yet holding the load off, so the reason keeps that protection's words and
adds when the stop takes effect, in the site's time zone: `… The stop asked for
takes effect at 14:05:00 GMT on 3 Jan.` The stop is named from the first
decision at or after that time. That sentence is shown only while the stop would
still be in force when the protection ends: a stop whose stated end is at or
before the protection's end, or that is withdrawn first, shows the protection's
own words alone, from the decision it lapses or is withdrawn. A stop with no end
is shown as pending, since the end of its session is not known beforehand.

### What a load serves and has done

Each load's device also shows the demand the latest decision served and what the
load has done. Every entity below is announced on the load's device and lists,
with `availability_mode: all`, the system status, the load's own availability
and its own availability topic `<base>/load/<load>/<entity>/availability`
(`online` or `offline`, retained). An entity whose value does not apply (a
target the demand does not have, a deadline it does not have) or cannot be kept
current (the load is unreachable) shows **unavailable**, never its last value.
Times are ISO 8601 in the site's local zone; energy is in watt-hours with one
decimal; a standing demand is named as the standing policy names it.

| Entity | Topic | Meaning |
| --- | --- | --- |
| `demand` (Demand) | `<base>/load/<load>/demand` | The name of the demand in force, or `none` when the load serves none. A one-off forced run does not change it; with no demand it reads `one-off forced run`, with no target. |
| `demand_source` (Demand source) | `<base>/load/<load>/demand_source` | `standing policy`, `scheduled forced run` or `one-off request` (a one-off target replacing a standing target, or served as a demand of its own; its target and delivered energy are the request's), or `none`. While a one-off forced run is in force it reads `one-off request`, whatever else is in force. |
| `target_wh` (Target) | `<base>/load/<load>/target_wh` | The energy that reaches the demand's target. Only while the demand has a target. |
| `delivered_wh` (Delivered toward target) | `<base>/load/<load>/delivered_wh` | The energy delivered toward the target in the demand's occurrence. |
| `progress_pct` (Progress) | `<base>/load/<load>/progress_pct` | Delivered as a percentage of the target, at most 100. |
| `deadline` (Deadline) | `<base>/load/<load>/deadline` | When the target is to be reached by. Only for a deadline demand. |
| `expected_completion` (Expected completion) | `<base>/load/<load>/expected_completion` | When the target is predicted to be reached. While the load is drawing and has made progress it is worked out from the rate the load is achieving (energy delivered over the time spent drawing, never above what the load can draw now); before then, and whenever the draw is stale, missing or zero or the demand or its occurrence has changed, it is worked out from the load's learned time to target. Unavailable when it is not expected at all, and while a deadline demand's finish is not yet known (see `expectation`). |
| `expectation` (Expectation) | `<base>/load/<load>/expectation` | `expected by its deadline` (a predicted time equal to the deadline counts), `will miss its deadline`, `finish not yet known`, `expected` (a target with no deadline), `not expected`. A deadline demand is judged one of three ways, the same on every surface: it is missed when a known prediction is after the deadline or the target cannot be reached by the deadline even at the most the load can draw within its limits and any import cap; it is met when the prediction in force is not after it; and its finish is not yet known when only the cautious default, before the load has run the configured number of times and while it is not drawing and making progress, puts it after the deadline and full draw would meet it. While `finish not yet known` no `expected_completion` is shown, no miss is said and the deadline-will-be-missed alert is not raised. A miss, once declared for an occurrence, stands (through a pause in the draw and a restart) until a known prediction says the target will be met. The words, the alert, today's plan and the preview of a request follow the same judgement; the latest start and `grid_import_needed` also allow for the load's latest completed run where that was slower (see `grid_import_needed`), and the recorded deadline outcome is decided as before, on the learned time. |
| `grid_import_needed` (Grid import needed) | `<base>/load/<load>/grid_import_needed` | `ON` once the demand's latest start has passed with its target still short, `OFF` before. Only for a deadline demand. The latest start also allows for the load's latest completed run where that was slower than the rate in use, for the room the site's limits leave the load, for the recent mean house load under an import cap, for other loads' deadlines that the limits do not let run beside it, and for what the load managed when it last finished late, none of which `expected_completion` and `expectation` do. Allowing for another load's deadline is an attempt, not a promise: one of the two can still be missed, even where another order would have met both. If something finishes late, the next start is planned on what it actually managed, so the same slowness should not make it late again. It can return to `OFF` before the deadline when it came on only because the load's energy meter was overdue to move and the meter then shows the load on track. |
| `overdue` (Overdue) | `<base>/load/<load>/overdue` | `ON` while the deadline has passed with the target short and the demand is still being served; `OFF` otherwise, including at the decision where the target is reached or the window or session ends. |
| `solar_today_wh`, `intended_import_today_wh`, `other_import_today_wh` | `<base>/load/<load>/solar_today_wh`, `<base>/load/<load>/intended_import_today_wh`, `<base>/load/<load>/other_import_today_wh` | The load's energy for the local day so far, in the three classes: drawn from solar surplus, intended import and other load-caused import. They restart at local midnight and add up to the energy shown. |
| `solar_total_wh`, `intended_import_total_wh`, `other_import_total_wh` | `<base>/load/<load>/solar_total_wh`, `<base>/load/<load>/intended_import_total_wh`, `<base>/load/<load>/other_import_total_wh` | The same, in total. |
| `recent_sessions` (Recent sessions) | `<base>/load/<load>/recent_sessions` | The number of recent sessions listed, with the list as JSON on `<base>/load/<load>/recent_sessions/attributes` (the entity's `json_attributes_topic`, `<base>/load/<load>/<entity>/attributes`): `start`, `end`, `current`, `energy_wh`, `solar_wh`, `intended_import_wh`, `other_import_wh`, `solar_share_pct` and `cost`, the newest last. A session still open is listed with `current: true` and no `end`. |
| `deadline_outcomes` (Latest deadline outcome) | `<base>/load/<load>/deadline_outcomes` | `met`, `missed`, `stopped` (the household's stop ended it early, with the shortfall at the stop to one decimal of a kilowatt-hour and no cause) or `none` for the latest recent deadline occurrence, with the list as JSON on `<base>/load/<load>/deadline_outcomes/attributes`: `demand`, `deadline`, `met` (false for a stopped occurrence), `stopped` (present only when true), `shortfall_wh`, `cause` (the constraint that held the load back, in words) and `words`, the newest last. |

The site's device shows the energy exported while a demand could have absorbed
it, each listing only the system status:

| Entity | Topic | Meaning |
| --- | --- | --- |
| `missed_surplus_today_wh` (Missed surplus today) | `<base>/site/missed_surplus_today_wh` | Watt-hours, for the local day so far. |
| `missed_surplus_total_wh` (Missed surplus total) | `<base>/site/missed_surplus_total_wh` | Watt-hours, in total. |

## One-off requests: ask a load, and see the answer

A household member asks one load for something once, from the home-automation system, by publishing a JSON command on that load's command topic, and every command is answered. Nothing is applied in part and nothing is adjusted to fit: a request that is refused changes nothing, and the answer names every reason, in words, so the request can be corrected and sent again.

| What | Topic | Payload |
| --- | --- | --- |
| a command to one load | `<base>/load/<load>/command` | JSON, below. Not retained. |
| the answer to every command | `<base>/answer` | JSON, below. Not retained. |

Any Home Assistant user can send a load command: each load's device has a text entity, `command` ("Request command"), that writes what is set into it, exactly as given, on the load's command topic. Home Assistant's own MQTT publish action is for administrators only, so the card sends every load command through this entity. It is announced for every load while the system takes requests, whatever the standing policy allows, so a request in force can always be withdrawn.

| Entity | Command topic | State topic | Payload |
| --- | --- | --- | --- |
| `command` (text, "Request command"), discovery `<prefix>/text/<node>_<load>/command/config` | `<base>/load/<load>/command` | none | a command, as below, of at most 255 characters (the most Home Assistant lets a text entity take). Not retained |

Every command carries `id` (any text of the sender's own, unique to the command) and `command`, and then the fields of its kind. A field a command does not take is refused.

| `command` | Fields | What it asks |
| --- | --- | --- |
| `target` | `kwh` (a number above 0), or `level_percent` with `start_percent` (and optionally `capacity_kwh`); optionally `by`, a deadline written like `2026-01-02T15:04:05+10:00` | a target for the load's session. `level_percent` is for a quantity the load does not report, such as a vehicle's percent charge, with the value it starts from |
| `forced_run` | `power_w` (above 0), and `minutes` or `energy_kwh` or both | run the load at that power whatever the surplus until the minutes have passed or the energy has been delivered |
| `stop` | none | hold the load at zero |
| `withdraw` | `request`: `target`, `forced_run` or `stop` | end that request; withdrawing one that is not held is accepted and changes nothing |

The answer is JSON: `id` (the command's), `load` (absent for a change of the standing policy), `command` (what it asked, in words), `accepted` (`true` or `false`) and, when it is refused, `reasons`, a list of every problem found, never only the first. It is published within `tuning.answer_time` of the command reaching the system (5 seconds unless set), however slow the broker is. A command that has waited that long before the system could start judging it is not acted on and is answered asking to send it again; one already being judged when the time runs out is acted on and answered as soon as it is decided. A refused command's `id` may be used again: a resend under it, once the problem is corrected, is judged afresh. An accepted command's `id` is acted on once: a resend under it is ignored.

The reasons a command is refused, each in the words it is answered in. Each reason is one or more short sentences, each ending in a full stop. A power is written in kW from 1000 W up and in watts below it, as the card shows power, each figure exact (`1.399 kW`, never rounded to `1.4 kW`); the command fields stay in watts:

| Reason | When |
| --- | --- |
| `Forced runs are not allowed for <load>.` | the standing policy's `forced_runs_allowed` is `false` for the load |
| `Forced run power <power> is above the <load>'s <power> limit.` | above the standing policy's `forced_run_max_w` for the load, or, where it states none, the load's hard limit |
| `Forced run power <power> is below the <load>'s lowest running power of <power>.` | below the load's lowest running power |
| `Forced run power <power> is not above 0 W.` | a forced run's power of 0 or less |
| `No power was given. Give the power the <load> is to run at.` | a forced run with no power |
| `No target amount was given. Give the energy or the charge level the <load> is to reach.` | a target with neither an amount of energy nor a charge level |
| `Stop requests are not allowed for <load>.` | the standing policy's `stops_allowed` is `false` for the load |
| `Target <kWh> kWh is out of range. It must be above 0 and at most <kWh> kWh.` | above `standing_policy.max_target_kwh` (100 kWh where unset) |
| `Forced run energy <kWh> kWh is out of range. It must be above 0 and at most <kWh> kWh.` | a forced run's energy bound, against the same most |
| `Forced run minutes <n> are out of range. They must be above 0 and at most 10080.` | a forced run's duration |
| `No session is open, so the request has nothing to apply to. Make it once the load is available.` | a load that has sessions has none open |
| `A forced run needs an end. Give a duration, a stated end or an amount of energy.` | a forced run with neither `minutes` nor `energy_kwh` |
| `Target level <n> % must be above its start of <n> %, within 0 to 100 %.`, `No capacity is given with the request or configured for the load.` | a level target that cannot be converted to energy |
| `The deadline is not after the time of the request.` | a deadline already past |
| `The load "<load>" is being checked for commissioning. The check alone commands it. Ask again once the check has ended.` | a request while the installer's check runs; a withdrawal is still accepted |
| `There is no load called "<name>". Use a load's name as the home-automation system shows it.` | a command on the topic of a load the system does not know |
| `"<field>" must be a number.` (or `text`), `"<field>" is not a field of a <command> command.`, `"command" is missing. ...`, `"<name>" is not a command. ...`, `"request" must say what to withdraw. ...`, `"by" "<text>" is not a time. ...` | a field value that is not valid |
| `The id "<id>" is reserved for the plain controls, as it starts with "press-". Send the command again with another id.` | a command whose `id` starts with `press-` |
| `Too many requests arrived at once. This one was not handled and nothing changed. Send it again.` | requests arrived faster than they can be handled |
| `The request was not handled within <answer time> of arriving. Nothing changed. Send it again.` | the request waited longer than `tuning.answer_time` before it could be handled |

### The latest answers, on the site device

Every answer the answer topic carries, a refusal, a preview, a change of the standing policy and a press of a plain control included, is also shown on the site device, so anyone who can use the home-automation system reads the answer to what they sent without access to the broker. The card reads answers only from here.

| What | Topic | Payload |
| --- | --- | --- |
| `answers` (Latest answers), discovery `<prefix>/sensor/<node>/answers/config` | `<base>/site/answers` | the newest answer's `id`, cut to at most 255 characters, or `none` while there is none, retained |
| its attributes | `<base>/site/answers/attributes` | JSON `{"answers": [...]}`, retained: the newest 10 answers, **newest first**, each exactly as the answer topic carried it |

A new answer never replaces another: it is added first and the oldest of more than 10 is dropped. The answers are not kept across a restart of the system, and the entity is published on every start, empty included, so an answer from before the restart is never shown as current. Like the plan's, its attributes can exceed the 16 KB Home Assistant records of an entity's attributes (a policy preview carries today's plan); the topic always carries all of it.

A command is ignored, with no answer, no change and no command to any load, when it was retained on the broker before the system started, when the broker redelivers it, when its `id` was already accepted since the system started, when its payload cannot be read as JSON, or when it carries no `id`. A command published after the system started is acted on. A command whose `id` starts with `press-` is readable but takes an id reserved for the answers to the plain controls, so it is refused with an answer saying so (carrying its `load` and `command`), and nothing changes.

The standing policy sets, per load, what may be asked, in `standing_policy.one_off_requests`: `forced_runs_allowed`, `forced_run_max_w` and `stops_allowed`. A setting left out constrains nothing, and the installation configuration's hard limits always bind: a `forced_run_max_w` above the load's hard limit (the most it may be commanded to) is refused, and the previous policy stays in force.

### Plain controls on a load's device

The commonest actions are also controls on each load's device, so they can be used without writing a command. Each is announced only where the standing policy in force allows its action for that load (a stop that is not allowed is not offered, and a forced run is offered only when the most the policy allows is at least the lowest power the load runs at). When the owner changes the policy so that an action is no longer allowed, its control is withdrawn (its retained announcement is cleared), and it returns when a later change allows it again. A control whose request is in force stays announced, and a press of it is taken, until that request ends, so the household member can still cancel the run or the stop from it; a new start from it is refused with the reason. Each publishes the same command and gets the same answer on the answer topic under an id of its own for each press.

| Entity | Command topic | State topic | Payload |
| --- | --- | --- | --- |
| `stop` (switch) | `<base>/load/<load>/stop/set` | `<base>/load/<load>/stop` | `ON` holds a stop; `OFF` withdraws it. The state is `ON` while a stop is held |
| `forced_run_minutes` (number, minutes) | `<base>/load/<load>/forced_run_minutes/set` | `<base>/load/<load>/forced_run_minutes` | minutes from 1 to 10080. It starts nothing; it shows the minutes last asked for, not a countdown |
| `forced_run` (switch) | `<base>/load/<load>/forced_run/set` | `<base>/load/<load>/forced_run` | `ON` starts a forced run for the minutes last entered at the greatest power the standing policy allows the load (its hard limit where the policy states none); with no minutes entered it is refused, answering `Set the minutes for the forced run first, then turn it on.`, and the switch stays `OFF`. `OFF` withdraws the forced run. The state is `ON` while a forced run is held |
| `session_target_kwh` (number, kWh) | `<base>/load/<load>/session_target_kwh/set` | `<base>/load/<load>/session_target_kwh` | an energy to deliver in the session, up to the most `standing_policy.max_target_kwh` allows; power and level forms of a forced run or target are made by command |
| `request_answer` (sensor, "Latest request answer") | | `<base>/load/<load>/request_answer` | the latest request's answer: `Accepted: <what>` or `Refused.` followed by every reason, or `none` while the run has had no request answered (published every round, so an answer from before a restart is replaced), retained, cut at a word boundary to at most 255 characters and ending with `…`; the whole answer is in `<base>/load/<load>/request_answer/attributes` as `{"answer": "..."}`, empty while there is none |

A press that is not one of the payloads above is ignored.

### Seeing what a command would do first: `preview`

Any command to a load, and any change of the standing policy, may carry `"preview": true`. It is checked exactly as if it were applied and answered with what applying it would do now, and it changes nothing. `"preview": false` is no preview, and a `preview` that is not `true` or `false` (text, a number, `null`) is refused as malformed, on both kinds of command, with `"preview" must be true or false`.

A preview that is not refused is answered with `accepted: true`, `preview: true`, `words` (short sentences of one fact each: the outcome first, then what is expected, then what the person must act on) and `expected` (the same in detail). A refused preview is answered exactly as the real command's refusal is: `accepted: false`, every reason, no `preview`. `accepted: true` in a preview answer means the command would be accepted, not that it was: a consumer must key on `preview` and never treat `accepted` alone as committed.

| Command | `words`, for example | `expected` |
| --- | --- | --- |
| `target` with `by` | `Will meet the 07:00 deadline. 8 kWh expected by 05:30. No grid needed now. Grid from 05:10 if still short.` (`Needs grid import now.` once that time has passed); or `Will miss the 07:00 deadline on Sun 20 Dec. 40 kWh expected by 19:20 on Sun 20 Dec. Needs grid import now.` (`Grid import from 05:10 if still short.` where none is needed now)); or, while the finish of a load not yet known is not yet known, `Not yet known if it will be done by the 07:00 deadline. Needs grid import now.` (`Grid import from 05:10 if still short.` where none is needed now). What a deadline demand does if it is still short at its deadline is in `if_deadline_missed`, not in `words` | `outcome` (`met`, `expected to miss` or `finish not yet known`), `target_kwh`, `deadline`, `expected_at` (absent where the load can deliver nothing, and while the finish is not yet known), `met` (absent while the finish is not yet known), `grid_needed_now`, `grid_from` (absent when grid is needed now), `if_deadline_missed` |
| `target` with no deadline | `3 kWh expected by 13:00.`, `Target of 3 kWh already reached.` or `Target of 3 kWh not expected. The load can deliver nothing.` | `outcome` (`expected`, `reached` or `not expected`), `target_kwh`, `expected_at` |
| `forced_run` | the level the run is expected to run at with the house and the other loads as they read now, at the load's own step: `Runs at 7.4 kW for 45 min, until 11:40.`, or `Runs at 2 kW until 2 kWh is delivered.` when it is bounded by energy alone. Where a limit holds it below its power: `Runs at 2.415 kW for 45 min, until 11:40. The site's import limit holds it below 3.105 kW. It goes up as room returns.` (the last sentence is left out under the load's own maximum). With no room for it: `Does not run now. The site's import limit leaves no room for it. It starts if room returns before 11:40.` (`It starts when room returns.` when bounded by energy alone). Other loads may give way to the run, so it can rise above the level said. An import limit is not judged, or named, on a stale site reading. While the load is lost, reports a fault or is not available (judged in that order, ahead of the others), the preview says it does not run, the reason the status gives, then what has to clear: `The run does not go ahead now. The load has not reported. It is left to its own fail-safe. It starts once the load reports again, if that is before 11:40.`, or `Does not run now. The load reports a fault, so it is stopped. It starts once the fault clears, if that is before 11:40.` (`It starts once the load is available` for one that is not available). On a load that has sessions, a faulted or unavailable load's requested run lapses if the session ends first (the load stays unavailable for `tuning.session_absence`), so the sentence says that too: `It starts once the load is available, if that is before 11:40 and before its session ends.` (`…, if that is before its session ends.` when bounded by energy alone). The standing policy's scheduled run does not lapse with a session and is not said to. From the session's end the request is refused as no session is open. While an out-of-date reading or an unconfirmed fail-safe holds the load below its power, the outcome and the level it is held at come first, then the reason the status gives, then what has to clear: `Does not run now. A measurement it relies on is out of date. Nothing is started or raised. It starts once the measurement is current again, if that is before 11:40.`, or `Runs at 1.4 kW for 45 min, until 11:40. The load's fail-safe is not confirmed. It is held at its lowest running level. It goes up once the fail-safe is confirmed, if that is before 11:40.` (`and room returns` is added where a limit keeps it down too) | `outcome` (`runs` or `does not run`), `power_w` (the expected level in whole watts, zero where it does not run), `held_by` (only while a lost, faulted or unavailable load, an out-of-date reading or an unconfirmed fail-safe holds it: the reason, the out-of-date reading ahead of the fail-safe), `limited_by` (only where a limit holds it: the limit, named as the status names it), `until`, `energy_kwh` |
| `stop` | `Stops now.`; while a device protection delays it, `Stops no earlier than 09:29. Runs at 2 kW until then. The device's protection holds the load as it is. Its minimum on time has to pass before it is stopped.`; for a lost load, `The stop does not reach the load now.`, the reason and `It stops once the load reports again.` | `outcome` (`stops now`, `stops later` or `does not reach the load`), and unless it stops now `power_w` and `held_by` |
| `withdraw` | `Withdraws the <request>.` and then what the next decision would do, one sentence each. A forced run that remains: `The forced run at <power> goes on <what ends it>.`, followed, where a limit holds it below its power now, by `It is limited to <level> by <limit>.` or `It is not running. <Limit> leaves no room for it.`, or, while a lost, faulted or unavailable load, an out-of-date reading or an unconfirmed fail-safe holds it, by `It is held at <level>.`, `It does not run now.` or, for a lost load, `It does not go ahead now.`, the reason and what has to clear, as a `forced_run` preview says it, and nothing about standing demands. A scheduled forced run that remains and is so held is said after the standing demand's sentence, as `Its forced run is held at <level>.`, `Its forced run does not run now.` or `Its forced run does not go ahead now.`, the reason and what has to clear. Otherwise a one-off target that remains is said first (`A one-off target of <amount> stays in force.`, or `... has been reached.`), then the standing demand that would be served, urgent demands first (`The standing demand "<name>" then governs the load.`). With none served: a target that remains and is not reached is served as the load's own demand, and nothing more is said; after a reached target, `The load is off.`; with no request remaining, `Every standing demand in its window has reached its target or bound. The load is off.`, `No standing demand covers now. The load is off.`, or, for a load with no standing demand, `No standing demand governs it. It runs as the installation's own settings say.` | `outcome` `withdrawn`, `after` (the words without their first sentence); while a remaining forced run is held, `outcome` is `runs` or `does not run`, with `power_w`, `held_by` and `limited_by` as for `forced_run`; where the load is to be off and is lost, so that the withdrawal cannot switch it off, `outcome` is `does not reach the load`, with `power_w` (zero) and `held_by` |
| a `forced_run`, `target`, `withdraw` or policy change on a load that will not do what is asked | **What can hold a load.** One hold is named first, the first that applies of these: the load is lost, reports a fault, is not available; a commissioning check is under way (`The load is being checked for commissioning. The check alone commands it.`) or none has passed (`The load has no passing commissioning check, so it is neither started nor raised.`); a measurement is out of date; the fail-safe is unconfirmed (a running load held by both of these is told both); a device protection time is running (`The device's protection holds the load as it is.` and which time); it stopped by itself (`The load stopped by itself.`); it reports it wants nothing (`The load is idle.`). A household stop is a hold too (`Stopped at the household's request. It holds until 11:40.`); a `target` ends a stop, so its own preview is not held by one. Where the limits leave no room for the load's lowest level, the limit is named. For a demand or a target that is only where the lowest level does not fit beside the forced runs on other loads: under the site's hard limit, or under an import cap that is itself too small for it, once the decision itself is cut by a limit (so not while surplus serves it). House load, and room another load will give up or finish with, are waited for and hold nothing. A preview leads with what the load then does (`Does not run now.`, `Runs at 1.38 kW now.`), the reason, then when that may change: `It starts once ... , if that is before 11:40.`, `It starts no earlier than 09:29.`, `It is restarted no earlier than 09:29.`, `It is not restarted again.` or `It starts if the load asks for more.` The time given is the latest end of every timed hold that applies (a protection time, a restart wait, a stop in force), a stop's own time included, so a protection time still running is said where a limit leaves no room, and a lost load's stop says `It stops once the load reports again, no earlier than 09:29.` A missing commissioning pass and spent restarts have no end, so nothing is promised under them. A start is promised (`It starts once ...`) only where nothing else known would still hold the load then. A household stop, a missing commissioning pass, a protection or restart time, spent restarts and a satisfied report outlast a returning condition: the preview then says each of them in place of the promise, such as `It is not started before 09:29.` or `Stopped at the household's request. It holds until 11:40.` An off load held by an unconfirmed fail-safe is told `It is raised no higher than its lowest level until the fail-safe is confirmed.` Times are rounded up to the minute. A held `target`, and a held demand's `today` in a policy preview, states no verdict and no expected time. A policy preview is judged with the candidate policy's own import cap. No preview of a plain control is given | `outcome` (`runs` or `does not run`), `power_w`, `held_by` (the reason, absent where only a limit holds it), `limited_by`; for a `target` also `target_kwh` and `deadline` |
| any command that would change nothing | `No change. The same stop is already in force.` or `No stop is in force to withdraw. Nothing would change.` | `outcome` `no change` |
| a policy change | `With this standing policy, 1 of 3 expected to miss today.`, or `This is what the standing policy would do today.` when no demand is judged today | `today`: the same document as the `plan` entity's attributes, under the candidate policy |

Times are the site's local clock in `words`, and RFC 3339 in `expected`, with the day added when it is not today. A preview records nothing: its `id` is not remembered (the same `id` may be previewed again, and then sent for real, and the real command is acted on), it sets no remembered target or minutes, it applies no request or policy, it is not the load's latest answer (`request_answer`), and it never feeds the load's learned rate. The plain controls commit when pressed and have no preview.

## The standing policy: change it, and read what is in force

The site owner changes the whole standing policy while the system runs, from the home-automation system, and reads back the policy in force. A change is one message carrying the whole policy; it replaces the policy in force, and nothing is applied in part. A policy is far longer than a text entity can take, so the card publishes a change through Home Assistant's MQTT publish action, and only a Home Assistant administrator can change the standing policy; anyone can read it.

| What | Topic | Payload |
| --- | --- | --- |
| a change of the standing policy | `<base>/site/policy/command` | JSON, below. Not retained. |
| the answer to every change | `<base>/answer` | JSON, as for a one-off request, with no `load` and `command` `policy change`. Not retained. |
| the policy in force | `<base>/site/policy` | JSON `{"policy": {...}}`, retained: the same document a change carries, so it can be edited and sent back with an `id`. |
| where the policy in force came from | `<base>/site/policy/source` | `the installation configuration` or `the owner's last accepted change`, retained. It is the state of the `policy` entity (Standing policy, on the site device, discovery `<prefix>/sensor/<node>/policy/config`), whose attributes are the document. |

A change is `{"id": "<any text of your own>", "policy": {...}}`. The policy document has the keys of the installation configuration's `standing_policy` section, written as JSON: `max_target_kwh`, `peak_import_cap_w` (watts, zero or more; left out, no cap), `demands` (each with `name`, `load`, `days`, `from`, `until`, and optionally `minimum_power_w`, `from_battery`, `target_kwh`, `deadline`), `forced_runs` (each with `name`, `load`, `days`, `from`, `until`, `power_w`, and optionally `bound`, `duration`, `energy_kwh`), `priority` (the one ordered list of every demand and forced run, highest first; `{"group": [...]}` puts the members in one share group, a member may carry a `weight` above 0, and `{"battery": {...}}` is the site battery's place and optional `threshold`) and `one_off_requests` (per load: `forced_runs_allowed`, `forced_run_max_w`, `stops_allowed`). A key left out is unset and constrains nothing.

The policy is checked by the very checks the installation configuration's own `standing_policy` section is read with, and bounded by the installation's hard limits and loads; the installation configuration itself is never changed over MQTT. A policy with any problem is refused whole: nothing changes, the previous policy stays in force, and the answer names every problem. Each reason names the item it is in by its kind and its own name, or its position where it has none (`The demand "overnight" of car`, `The second forced run`, `Place 2 in the priority list`, `Member 1 of place 2 in the priority list`, `The one-off limits of car`, `The import cap`), then a plain name for the field, then what is wrong. For example:

| Reason | When |
| --- | --- |
| `Member <m> of place <n> in the priority list, share weight: 0 is out of range: it must be above 0` | a weight that is not above 0 |
| `Place <n> in the priority list: "<demand>" of "<load>" is listed twice. List each once` / `The priority list: "<demand>" of "<load>" is not listed: list every demand and forced run once, highest first` | a demand listed twice, or left out of the priority list |
| `Place <n> in the priority list, share group: a share group is a list of at least two members, each naming a load and a demand` | a share group of fewer than two |
| `Place <n> in the priority list, share weight: a weight is for a member of a share group: put the entry in a group, or remove the weight`, and `The demands: "<demand>" of <load>: weight <w>: a weight is for a member of a share group` | a weight on an entry outside a group |
| `The demand "<demand>" of <load>, load: "<load>" is not one of the site's loads. The loads are ...` | an unknown load |
| `The demand "<demand>" of <load>: minimum power <W> W is outside the load's limits, <W> W to <W> W` | a power (or a target) beyond the load's hard limits |
| `The one-off limits of <load>, most power for a forced run: the forced-run limit <W> W for "<load>" is above the load's hard limit of <W> W. The most a one-off forced run of it may draw is <W> W` | a forced-run limit above the load's hard limit |
| `The demand "<demand>" of <load>, use of the battery: missing: whether the demand "<demand>" may draw from the battery ...` | on a site with a battery, a demand entitled to grid draw that leaves this unset (each such demand is named) |
| `The import cap: <n> is out of range: it must be at least 0` | a negative cap |
| `The policy could not be read. Send it as it is published.` | a policy that cannot be read at all |
| `"policy" is missing. ...`, `"<field>" is not a field of a policy change. ...` | the command itself |
| `the id "<id>" is reserved for the plain controls' answers ...`, `too many requests arrived at once ...`, `the request could not be handled within <answer time> of arriving ...` | as for a one-off request |

An accepted policy governs from the next decision, with no restart: the order, share groups and weights the allocator follows, the demands and scheduled forced runs of every load (a demand still listed under the same name keeps its window's progress, and one renamed or removed starts afresh), the peak-import cap and the battery's threshold. What it says of one-off requests decides only whether a new request is accepted: a request already in force runs to its end. It is kept in the state file and, after a restart, used in place of the configuration file's section. A kept policy that no longer fits the installation configuration (a load removed from it, say) is not used: the system starts from the file's section and raises the site alert `kept-policy`, naming why, until the next accepted change; no alert is raised for a kept policy that fits. A policy that cannot be written to the state file is still applied, and the failure is the state-file alert; it is then not in force after a restart.

### Standing policy and today's plan

One entity on the site device, "Standing policy and today's plan" (`plan`, discovery `<prefix>/sensor/<node>/plan/config`), presents every standing demand and scheduled forced run in priority order with what it does today. It is read-only: the editable policy document above is unchanged.

| What | Topic | Payload |
| --- | --- | --- |
| the entity's state | `<base>/site/plan/summary` | one line, retained: `1 of 3 expected to miss`, `none of 2 expected to miss`, or `no demand to judge today`; a demand whose finish is not yet known is counted neither as expected to miss nor as met and is added at the end (`none of 2 expected to miss, finish of 1 not yet known`, or `finish of 1 not yet known` alone) |
| its attributes | `<base>/site/plan` | JSON `{"summary": "...", "demands": [...]}`, retained |

Each of `demands` has `load`, `demand` (the names the installation and the policy give), `kind` (`demand` or `scheduled forced run`), `place` (its place in the one priority order), `share_group` and `weight` (in a share group), `days`, `window` (`09:00 to 20:00`), `deadline`, `target` and `grid` (what its grid allowance allows, in words), `today` (what it does today, in words) and, where it is judged, `verdict`. Times are the site's local clock, and no internal identifier is shown.

A demand with a deadline is judged at the load's rate, never above the most it can draw. The load's rate is the cautious rate until the load has completed the configured number of runs, then the rate learned from its runs (a slower load is learned from what it delivers when offered its most; a run offered less teaches no slower rate than the one expected, but it can still lower the learned rate by displacing a faster run from those kept), lowered in either period to the pace of the run in progress when that is slower (measured from one step of the load's energy meter to a later one, or once the meter is overdue to step); a load drawing and making progress is judged at the rate it achieves. So a verdict can change as the load is learned or runs slowly. The time the grid starts also allows for the latest completed run where that was slower than the load's rate, for the room the site's limits leave the load, for the recent mean house load under an import cap, for other loads' deadlines that the limits do not let run beside it, and for what the load managed when it last finished late, so it can be earlier than the verdict and expected time alone would give. If something finishes late, the next start is planned on what it actually managed, so the same slowness should not make it late again. The demand is `met` when its expected completion is not after its deadline, `expected to miss` when a known prediction is after it or full draw cannot reach the target by it, and `finish not yet known` when only the cautious default puts it after the deadline (its `today` then reads `Not yet known if it will be done by its 18:00 deadline.` with the grid sentence, and no time); a demand already in force shows the verdict and expected time its load shows; `today` says, in short sentences, when it is expected to run and finish, and "No grid needed now. Grid from 11:57 if still short." or "Needs grid from 11:00." A minimum-power demand with a target and no deadline is judged across its window at the lower of its minimum power and the load's rate; with no target it is shown with its minimum and no verdict. A surplus-only demand is shown with its window and that whether it is met depends on surplus, with no verdict; a scheduled forced run shows its start and when it is expected to stop, with no verdict: its window's end when it has no bound, and for a bound of a duration or an energy the time the duration still to run, or the energy still to draw at the load's rate (never above the run's power), needs from the later of now and its start, or its window's end if that is earlier (`Runs at 2 kW until 11:00.`). An energy bound whose time cannot be estimated reads by the energy and the window's end (`Runs at 2 kW until 2 kWh is drawn or 16:00.`). While a scheduled run in force is held below its power by a limit, its `today` is the reason's limited or off sentence, then `It runs until 16:00.` or, when off, `It is due to end at 16:00.`; an energy bound's end is then reckoned at no more than the level it is held at, and when off reads `It is due to end when 2 kWh is drawn or at 16:00.` A duration bound counts only time the load draws, so an off run with one reads `It is due to end when it has run for 1 h or at 16:00.` A run not yet started states the power it asks for. Once its bound is met while its window is open it reads as finished with no clock time (`Ran at 2 kW for 1 h.`). Once its window has ended nothing records when a bounded run stopped, so it reads the limit as set and claims no outcome (`Free power 2 kW, limited to 1 h, between 10:00 and 16:00.`). A demand whose days do not include today says `Does not apply today.` A deadline demand whose window ended today keeps its `outcome` in words and its `verdict` (`met`, `missed` or `stopped`). Any other demand whose window ended today is shown as `Ended at <time>.`, with no outcome and no verdict. Every deadline demand carries `if_deadline_missed`: `If short at its deadline, it keeps drawing, from the grid if needed. It stops when its target is reached or its window or session ends.` The plan follows each decision, so an accepted policy change shows at the next one. Each demand takes about 550 bytes of attributes, and Home Assistant records no more than 16 KB of an entity's attributes, so a policy of about thirty demands or more is not fully recorded there; the topic always carries all of it.

A change is answered within `tuning.answer_time` of reaching the system, like a request, and shares its ignore rules and one id memory: a change retained before the system started, a redelivered one, one whose `id` was already accepted (by a request or a change), and one whose payload cannot be read or has no `id` get no answer and change nothing. Changes and requests are judged one at a time in the order they were accepted, each against one whole policy, and answered in that order.

## Alerts

Every condition the system must tell the site owner of is an **alert**, shown
in plain words against the load or the site it concerns, within the configured
alert time (`tuning.alert_time`, 30 seconds by default, refused below the
decision bound `tuning.decision_bound`) of being detected. The conditions are:
a load that reports a fault, a load that cannot be read or whose device reports
a value as missing, a load lacking a capability its device type relies on, a
device fail-safe not confirmed armed, a load that should be drawing but does
not respond, a load that keeps stopping by itself (`keeps-stopping`: it stopped
by itself `tuning.self_stop_count` times, 3 by default, within
`tuning.self_stop_period`, an hour by default, and says when it will be
restarted; raised only for a load whose own report tells a finished cycle from a
trip, one that reports itself satisfied, and cleared once the period passes with
no further self-stop), a load that makes no progress (`no-progress`: it draws
as commanded and reports progress that passed its commissioning check, but the
progress has not advanced for `tuning.no_progress_time`, two hours by default,
which must exceed the time one step of the progress takes at the load's slowest
draw; quiet for a load that reports no progress, whose progress did not pass
commissioning, or that is not drawing as commanded, and cleared once the progress
advances), a load without a covering commissioning pass, stale site
measurements, a deadline expected to be missed, a state file that cannot be
written, and a stall in deciding. A lost link to a load is not itself an alert.

An alert is identified by the load or site it concerns and its kind. A cause
that persists is one alert, whose words update in place if its cause changes;
two conditions at once are two alerts; an alert stays until its cause no longer
holds, at the decision where that is so, and then moves to the history. A
stall's alert clears at the first decision taken within the decision bound
again. Each alert is a JSON object with `kind`, `words` and `since` (when it was
raised, an ISO time in the site's time zone). An alert's `words` are short sentences of one fact each, with a time said as a person says it (`Charger will miss its 18:00 deadline today.`), never a year or an ISO date.

| Entity | Topics | Meaning |
| --- | --- | --- |
| `alerts` (Alerts), on a load's device | `<base>/load/<load>/alerts`, `<base>/load/<load>/alerts/attributes`, discovery `<prefix>/sensor/<node>_<load>/alerts/config` | The number of the load's active alerts, with the list as JSON (`{"alerts": [...]}`) on the attributes topic, in the order raised. Its availability lists the system status and the decision's freshness (`<base>/load/<load>/decision/freshness`) but not the load's own, so a load that cannot be read shows its alert; the entity shows unavailable whenever it cannot be kept current. |
| `alerts` (Alerts), on the site device | `<base>/site/alerts`, `<base>/site/alerts/attributes`, discovery `<prefix>/sensor/<node>/alerts/config` | The number of the site's active alerts (stale measurements, state file, stall, a kept policy that did not fit), with the list on the attributes topic. It lists only the system status, so a stall shows while the view is up. |
| `alert_history` (Alert history), on the site device | `<base>/site/alert_history`, `<base>/site/alert_history/attributes`, discovery `<prefix>/sensor/<node>/alert_history/config` | The number of cleared alerts kept, with the list as JSON on the attributes topic: `load` (absent for a site alert), `kind`, `words`, `raised` and `cleared`, **newest first**, unlike `recent_sessions`, which lists the newest last. At most `tuning.alert_history_len` (20 by default) are kept, the oldest dropped when one more clears. The history is not kept across a restart of the system. |

All are retained, and are published and recovered as every other entity is.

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
<prefix>/sensor/<node>_<load>/<entity>/config       a load's progress and energy entities
<prefix>/binary_sensor/<node>_<load>/<entity>/config  a load's grid_import_needed and overdue
<prefix>/switch/<node>_<load>/stop/config           a load's plain stop control
<prefix>/switch/<node>_<load>/forced_run/config     a load's plain forced-run control
<prefix>/number/<node>_<load>/<entity>/config       a load's forced-run minutes and session target controls
<prefix>/sensor/<node>_<load>/request_answer/config a load's latest request answer
<prefix>/text/<node>_<load>/command/config          a load's request command
<prefix>/sensor/<node>/policy/config                the standing policy in force
<prefix>/sensor/<node>/time_zone/config             the site's time zone
<prefix>/sensor/<node>/answers/config               the latest answers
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
