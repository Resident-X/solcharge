# The state file

The system keeps what it must not lose across a restart in one file,
`state.json`, in the directory the installation configuration names as
`state_dir`. It is separate from the installation configuration, which the
system never changes. It is JSON, written whole and replaced atomically, so a
reader sees the whole old file or the whole new one. Tools may read it; do not
edit it by hand: a file that cannot be read is reported once at start and the
system then starts with no commissioning passes, so no load is started or
raised until each is commissioned again. A file of a newer schema version than
the system reads is never overwritten.

The file holds the `commissioning` section: the latest check of each load,
written by the running system when a check it ran at the request of
`solcharge commission <configuration file> [load]` ends (the command is a
client of the running system and never writes the file), a check ended early
by its caller going away or the system stopping included, as a failed one; and the `energy`
section: the energy totals, written by the running system once per
`state_write_interval`, so a restart loses at most that much accounting. The
simulation mode never writes the file. A load with standing demands in the
installation configuration's `standing_policy` also has the `demand-windows`
section, and one with a demand that has a `deadline` the `time-to-target` and
`deadlines` sections. The `standing-policy` section holds the policy the site owner last changed from the
home-automation system, whole, in the document shape `docs/MQTT.md` gives; once it is there it is used in
place of the configuration file's `standing_policy` section at each start, unless it no longer fits the
installation configuration, when the file's section is used and a site alert says why. Later records join the same file as
further named sections.

## The energy section

`sections.energy` is the energy ledger: `At` (the last decision it counts),
`Loads` and `Site` (each load's and the site's energy in watt-hours by class,
for today and in total, with their cost and unintended import and missed surplus by binding
constraint), `Meters` (each load's device meter baseline, and the guaranteed
draw in force, `guaranteed_w`, and for a gap in progress the last decision inside it, `gap_at`, the guaranteed draw it set, `gap_guaranteed_w`, and the energy covered up to it, `gap_covered_wh`; a file without them reads as zero), `Open` and `Sessions` (each load's session in
progress and its ended sessions, the latest `session_history_len` of them, each
with its energy by class and its cost, and, for a session with a one-off target, `Target`: the energy that reaches
it, its words, `Reached` and when (`ReachedAt`); a file without `Target` reads as no target, and `AbsentSince` is
when an open session's load was first seen unavailable, so a gap shorter than `session_absence` keeps the session) and `Unaccounted` (the latest
`unaccounted_list_len` intervals no device meter could cover, each with its
load, start, end and reason). A missing or unreadable record restarts counting
from zero, which the system reports once in its log.

The binding constraint names a loss is filed under (the keys of the by-binding
unintended import and missed surplus) are these, and no others:

- `stale-measurements`
- `unavailable`
- `no-sustained-surplus`
- `latest-measurement`
- `rise-hysteresis`
- `load-maximum`
- `unconfirmed-change`
- `underdraw-headroom`
- `awaiting-load-reading`
- `import-cap`
- `import-cut`
- `cycling-house-load`
- `request`
- `scheduled-run`
- `no-demand`
- `device-protection`
- `alternative-reduction`
- `lost-link`
- `fault`
- `fail-safe-unconfirmed`
- `guaranteed-draw-first`
- `higher-ranked-demand`
- `shared-rank`
- `waiting-for-give-way`
- `one-change-per-step`
- `battery-covering-draw`
- `site-hard-limit`
- `not-commissioned`
- `stopped-by-itself`
- `idle`

## The demand-windows section

`sections.demand-windows.<load>` is the record of each standing demand's and
scheduled forced run's window occurrence, written with the energy section: `occurrences`
holds, by the demand's name, when the occurrence started (`start`), the energy
the load drew in it in watt-hours (`energy_wh`) and the time it ran in it
(`ran`, in nanoseconds); `last_at` and `last_wh` are the last reading it was
brought up to date by. A restart inside a window goes on toward the same
target and does not draw it again; a window that has ended leaves no
occurrence, so the next one starts from zero. A missing or unreadable record
starts every occurrence from zero.

## The observed-step section

`sections.observed-step.<load>` records that the load's charger has disagreed with a current it was commanded:
it rejected the command, or, while charging and later than its response time, reported offering another current
than it was sent on two readings in a row. `step_a` is the step in amps, always 1, and `at` when it was recorded.
The load is commanded only in whole amps, after a restart too; a record with a larger `step_a` is treated the
same. A load whose configured step is 1 A or coarser keeps it: none is recorded for it, and a record kept from a
finer configured step is not applied, though it stays in the file. A commissioning check passed
after `at` clears it. It is written when it changes; a missing or unreadable record starts with none.

## The time-to-target section

`sections.time-to-target.<load>` is what is known of the load's rate towards its
targets, written with the energy section: `samples` is the rate, in watts of
energy delivered, of each of its latest completed runs (at most
`deadline_runs`), oldest first. Until the load has completed `deadline_runs` runs
the rate it is predicted at is its `cautious_rate_w`; after them it is the mean
of `samples`. The latest start, and the urgency judged from it, also allow for the
last of `samples` where that is slower; the verdict and the expected time do not.

`held_share` and `held_ceiling_w` are what is remembered of a late finish: when a
deadline passes with the target short and no stop in force, the share of the
offer (the level an import cap or the site's hard limit held the load at, or else
its most) that the latest measured run of that occurrence delivered, and its
power in watts, each the lower of the whole run and its latest stretch long
enough to measure. Each is absent for none. `later_run` is the measured run since
then whose figures cover the most energy, in the fields of `last_run`; a new late
finish removes it. A demand with no more than its `wh` still to deliver is
planned on its `share` and `watts`, a larger one on `held_share` and
`held_ceiling_w`. The latest start assumes no more than the room, the room times
the share, and that power; none of them changes a rate. `last_run` is the latest measured run: its `share`
and power `watts` as a whole, `low_share` and `low_watts` the lower with its
latest stretch, the energy those
figures cover `wh` (all the run delivered where its measured steps are nearly all
of it, otherwise theirs alone), and `at`, when it was last seen. `held` is that
measurement for the run in progress: `span_for` and `span_wh` the offered time
and energy since the energy meter last moved, `for`, `allowed_wh` and
`delivered_wh` those of the steps wholly offered, `unsure` their timing
uncertainty (above the learning tolerance of the time, the run is not judged),
`open` whether the latest step was one, `latest` the latest of those steps,
`stretch_share` and `stretch_w` what the latest stretch long enough delivered,
`late` whether the run has finished late, and `run_wh` all the energy the run
has delivered.

`sections.house-load` is the site's house load over the recent time
(`house_load_mean_time`), written with the time-to-target section: `minutes`
holds, for each minute, `at`, the `sum_w` of its readings and their number `n`,
and `read` is when the latest grid reading counted was received. The mean is what
an import cap leaves a load for its latest start. After a restart the minutes no
older than the recent time are kept.

The run in progress is `in_run` and `run_for`, the time it has counted not held
back and not discarded. The load is offered its most when commanded less than a
step short of the most it can be commanded to, or when its offer came down from
there by the underdraw headroom alone. It is held back when sent nothing, or
offered less than its most and below its expected rate.

A rate is measured only from one movement of the energy register to a later one,
and each such span is one of three kinds: Full (offered the most and drawing what
it was sent), Smaller (offered less, at or above its expected rate, and drawing
what it was sent) or Low (offered the most, drawing below what was sent by more
than the tolerance, and still drawing). A span with any smaller offer in it is
Smaller, and otherwise one with any Low time is Low. The run teaches from the
first kind, in that order, that lasted `deadline_min_run` and whose timing
uncertainty is at most the tolerance of the time measured. Smaller teaches only a
rate at or above the expected one, so it never lowers it. The uncertainty adds,
before each unbroken stretch of a kind, the reading delay: the time between
register readings, for Full and Low at most a quarter of the time a step takes at
the expected rate. So a run must be long enough for the delay to be small beside
it, and a register that reports less often than four times a step promises no
accuracy.

`moved_wh` and `moved_for` are what the run's pace has measured, `sample_wh` and
`sample_for` what its sample has, all kinds together; `full_for` and
`full_unsure` are the Full time and uncertainty, and `smaller` and `low` (each
`run_for`, `wh`, `for`, `unsure`) those kinds' time, measured energy, time and
uncertainty. `last_kind` is the kind of the latest measured span, `anchor_gap`
the time between the readings before the one that began the span in progress.
When the first look at urgency raised by an overdue register (below) does not
show the load on track, the run's pace, overdue totals and sample start again
from that movement; the time it has counted stands.
`over_wh` and `over_expected_wh` are the energy measured and expected over every
counted span, those it was held back in included and those with Low time not.
`span_for` and `span_wh` are the time and the energy expected since the register
last moved (or since the run's first reading), `anchored` whether that span
began at a movement, `discarded` whether it can no longer be measured, `below`,
`span_smaller` and `span_low` whether the load was held back, offered less or
drawing Low in some of it, and `recent` the intervals (`end`, `for`, `wh`,
`discarded`, `below`, `smaller`, `low`) a later reading's receipt may fall
inside. `unmoved_wh` is the energy expected up to the receipt of the latest new
reading that showed no movement. `step_wh` is the largest single increase of the
register seen while observing a run. `counted_wh`, `counted_expected_wh` and
`counted_at` are the latest span counted whole. `last_at` is the last decision it
was brought up to date at; `last_wh`, `have_wh`, `reg_at` and `run_read` are the
last fresh register reading, when it was received and whether it was taken in the
run in progress.

The energy expected over an interval is what was sent to the load for it (the
level its driver accepted), never
above the expected rate: nothing while it was off, sent nothing, or its link was
lost or being established again. The register is overdue once `unmoved_wh`
exceeds `step_wh`. The load is then predicted at the expected rate times
`over_wh` plus `step_wh` over `over_expected_wh` plus `unmoved_wh`, never above
the expected rate. A register that stops arriving, or whose readings are stale,
is never overdue on that account, and with no step seen it never is.
A restart gives the same prediction. A missing or unreadable record starts the
load from the cautious rate.

## The deadlines section

`sections.deadlines.<load>` is the load's deadline occurrences, written with
the energy section. `pending` holds, by the demand's name, each occurrence not
yet ended: when it `start`ed, its `deadline`, its `target_wh`, whether it is
`urgent` and `urgent_at`, its `latest_start`, whether its deadline was `judged`
and `missed` with the `shortfall_wh`, `stopped` (judged while the household's stop held the load; neither met nor missed), `stopped_at` and `stop_shortfall_wh` (when the stop took hold and the shortfall then, optional), `held` (how long, by binding constraint,
the load was below the draw it needed after the latest start) and `done` once
its target was reached and its record written. `records` holds the ended
occurrences, newest last, the latest `deadline_record_len` of them. Each has the
demand's `name`, the occurrence's `start` and `deadline`, `met`, `stopped` and `stopped_at` (present only when the household's stop ended it early, with `shortfall_wh` the shortfall at the stop and no `cause`), `reached_at`
(when the target was reached, absent if it never was), for a miss `shortfall_wh`
and its `cause` (the binding constraint that held the load below the draw it
needed for longest, one of those listed above) with `cause_words`, `urgent_at`,
`ended_at`, `ended_by` and the whole outcome in plain `words`. A demand that is
urgent stays urgent after a restart. An occurrence made urgent only by an overdue
register carries `by_overdue` until it is judged, before its deadline, on the
next whole span counted: it stops being urgent if its latest start is then still
ahead. If not, `looked_at` records that span and the next one decides, after which
it stays urgent. Every such raise is judged this way. Urgency saved without
`by_overdue` holds. A missing or unreadable record starts
every occurrence afresh.

## Fields

Durations are text such as `30s`; powers are watts; times are RFC 3339. `<load>`
stands for a load's name.

| Field | Meaning |
| --- | --- |
| `schema_version` | The version of this layout. |
| `sections` | The named sections. |
| `sections.commissioning` | The commissioning section. |
| `sections.commissioning.loads` | The latest check of each load, by name. |
| `sections.commissioning.loads.<load>.device_type` | The load's device type when it was checked. |
| `sections.commissioning.loads.<load>.identity` | The identity its device reported (vendor / model / serial). |
| `sections.commissioning.loads.<load>.entry` | The load's validated configuration entry when it was checked. |
| `sections.commissioning.loads.<load>.entry.variant` | Its variant. |
| `sections.commissioning.loads.<load>.entry.hard_limit_a` | Its hard limit, in amps. |
| `sections.commissioning.loads.<load>.entry.fail_safe_after` | How soon its device fail-safe engages. |
| `sections.commissioning.loads.<load>.entry.fail_safe_confirm_time` | The time allowed to confirm its fail-safe. |
| `sections.commissioning.loads.<load>.entry.step_a` | The step it is commanded in, in amps. |
| `sections.commissioning.loads.<load>.entry.response_time` | The response time the load is judged by: the one its entry states, else its device type's. |
| `sections.commissioning.loads.<load>.entry.resolution` | The resolution the load is judged by, in the unit it is commanded in: the one its entry states, else its device type's. |
| `sections.commissioning.loads.<load>.entry.floor` | The lowest level it is commanded to run at, in the unit it is commanded in: the one its entry states, else its device type's lowest. |
| `sections.commissioning.loads.<load>.entry.draw_freshness` | How old a reading of its draw may be. |
| `sections.commissioning.loads.<load>.entry.draw_min_w` | The lowest plausible draw reading. |
| `sections.commissioning.loads.<load>.entry.draw_max_w` | The highest plausible draw reading. |
| `sections.commissioning.loads.<load>.entry.min_on` | Its minimum on time. |
| `sections.commissioning.loads.<load>.entry.min_off` | Its minimum off time. |
| `sections.commissioning.loads.<load>.entry.max_stops` | Its most stops within `stop_period`; 0 for no limit. |
| `sections.commissioning.loads.<load>.entry.stop_period` | The period `max_stops` is counted in. |
| `sections.commissioning.loads.<load>.entry.charge_point_id` | The charge point id it admits. |
| `sections.commissioning.loads.<load>.entry.pause_method` | How it pauses. |
| `sections.commissioning.loads.<load>.entry.declared` | What its device type declares. |
| `sections.commissioning.loads.<load>.entry.declared.min` | The lowest level it is commanded at, its floor. |
| `sections.commissioning.loads.<load>.entry.declared.max` | The highest level it is commanded at. |
| `sections.commissioning.loads.<load>.entry.declared.resolution` | The step it resolves a command to. |
| `sections.commissioning.loads.<load>.entry.declared.response_time` | How long after a change its draw may take to follow. |
| `sections.commissioning.loads.<load>.entry.declared.fail_safe_time` | How soon its fail-safe engages once refreshing stops. |
| `sections.commissioning.loads.<load>.entry.declared.fail_safe_max` | The most it draws under its fail-safe. |
| `sections.commissioning.loads.<load>.entry.declared.progress_unit` | The unit of the progress the device type declares it reports; absent for a device that reports none. |
| `sections.commissioning.loads.<load>.entry.profile` | The device profile the load selects, as parsed; absent for a load of a compiled driver. A pass covers what the profile says, so an edit to it other than one that only tightens its declaration withdraws the pass of every load that selects it. |
| `sections.commissioning.loads.<load>.entry.profile.name` | The profile's name. |
| `sections.commissioning.loads.<load>.entry.profile.base_topic` | The load's base topic, joined in front of each topic the profile gives. |
| `sections.commissioning.loads.<load>.entry.profile.declaration` | What the profile's declaration says that an edit may only tighten. |
| `sections.commissioning.loads.<load>.entry.profile.declaration.min` | The lowest level it is commanded at. |
| `sections.commissioning.loads.<load>.entry.profile.declaration.max` | The highest level it is commanded at. |
| `sections.commissioning.loads.<load>.entry.profile.declaration.resolution` | The step it resolves a command to. |
| `sections.commissioning.loads.<load>.entry.profile.declaration.response_time` | How long after a change its draw may take to follow. |
| `sections.commissioning.loads.<load>.entry.profile.declaration.fail_safe_time` | How soon its fail-safe engages once refreshing stops. |
| `sections.commissioning.loads.<load>.entry.profile.declaration.fail_safe_max` | The most it draws under its fail-safe. |
| `sections.commissioning.loads.<load>.entry.profile.declaration.min_on` | Its declared minimum on time. |
| `sections.commissioning.loads.<load>.entry.profile.declaration.min_off` | Its declared minimum off time. |
| `sections.commissioning.loads.<load>.entry.profile.declaration.max_stops` | Its declared most stops within `stop_period`; 0 for no limit. |
| `sections.commissioning.loads.<load>.entry.profile.declaration.stop_period` | The period `max_stops` is counted in. |
| `sections.commissioning.loads.<load>.entry.profile.shape` | Its control shape. |
| `sections.commissioning.loads.<load>.entry.profile.unit` | The unit it is commanded in. |
| `sections.commissioning.loads.<load>.entry.profile.reports` | Each state and measurement its declaration lists, as reported or not. |
| `sections.commissioning.loads.<load>.entry.profile.progress_unit` | The unit of the progress towards a target it reports, if any. |
| `sections.commissioning.loads.<load>.entry.profile.always_available` | Whether the load has no sessions. |
| `sections.commissioning.loads.<load>.entry.profile.alternative` | Whether it has an alternative means of reducing its draw. |
| `sections.commissioning.loads.<load>.entry.profile.variants` | Its variants. |
| `sections.commissioning.loads.<load>.entry.profile.variants[].name` | A variant's name. |
| `sections.commissioning.loads.<load>.entry.profile.variants[].nominal_v` | Its nominal voltage. |
| `sections.commissioning.loads.<load>.entry.profile.variants[].min_v` | The lowest plausible voltage. |
| `sections.commissioning.loads.<load>.entry.profile.variants[].max_v` | The highest plausible voltage. |
| `sections.commissioning.loads.<load>.entry.profile.roles` | Where each value is found and how it is sent, one entry per role. |
| `sections.commissioning.loads.<load>.entry.profile.roles[].role` | The role's name. |
| `sections.commissioning.loads.<load>.entry.profile.roles[].topic` | Its topic, with the base topic in front. |
| `sections.commissioning.loads.<load>.entry.profile.roles[].field` | The field of the payload that holds the value. |
| `sections.commissioning.loads.<load>.entry.profile.roles[].unit` | The unit a measurement is reported in. |
| `sections.commissioning.loads.<load>.entry.profile.roles[].scale` | What a measurement is multiplied by, and a command's level divided by. |
| `sections.commissioning.loads.<load>.entry.profile.roles[].states` | What each payload value of a state role means. |
| `sections.commissioning.loads.<load>.entry.profile.roles[].states[].value` | A payload value. |
| `sections.commissioning.loads.<load>.entry.profile.roles[].states[].meaning` | What it means. |
| `sections.commissioning.loads.<load>.entry.profile.roles[].on_payload` | What commands an on/off device on. |
| `sections.commissioning.loads.<load>.entry.profile.roles[].off_payload` | What commands it off. |
| `sections.commissioning.loads.<load>.entry.profile.roles[].payload` | What refreshes its fail-safe. |
| `sections.commissioning.loads.<load>.checked_at` | When the check ended. |
| `sections.commissioning.loads.<load>.passed` | Whether it passed. Only a passed check covers the load. |
| `sections.commissioning.loads.<load>.steps` | The steps the check commanded, in order. |
| `sections.commissioning.loads.<load>.steps[].requested_w` | The level asked of the gate. |
| `sections.commissioning.loads.<load>.steps[].commanded_w` | The level the gate passed. |
| `sections.commissioning.loads.<load>.steps[].expected_w` | The draw the load should settle at. |
| `sections.commissioning.loads.<load>.steps[].held_back_by` | The limit that held the step below the level asked; absent where none did. |
| `sections.commissioning.loads.<load>.steps[].measured_w` | Its draw at the first reading once the declared response time had passed. |
| `sections.commissioning.loads.<load>.steps[].followed` | Whether that draw was within the declared resolution of `expected_w`. |
| `sections.commissioning.loads.<load>.steps[].load_change_w` | The change in its reported draw across the step. |
| `sections.commissioning.loads.<load>.steps[].site_change_w` | The change at the site's grid measurement across the step. |
| `sections.commissioning.loads.<load>.steps[].site_compared` | Whether the two changes were compared; not where the step changed nothing to compare. |
| `sections.commissioning.loads.<load>.steps[].site_agrees` | Whether the two changes agree within `commission_site_tolerance_w`; meaningful only where `site_compared`. |
| `sections.commissioning.loads.<load>.steps[].measured_at` | When the reading `measured_w` is was taken; present only on a step the running system observed after the check ended (see below). |
| `sections.commissioning.loads.<load>.fail_safe` | What the check saw of the device's own fail-safe. |
| `sections.commissioning.loads.<load>.fail_safe.observed` | Whether it engaged within the declared time after refreshing stopped. |
| `sections.commissioning.loads.<load>.fail_safe.after` | How long after refreshing stopped it was seen to have engaged. |
| `sections.commissioning.loads.<load>.fail_safe.draw_w` | The draw it fell to. |
| `sections.commissioning.loads.<load>.energy` | Its reported energy against its measured draw integrated. |
| `sections.commissioning.loads.<load>.energy.reported_wh` | The increase in its reported cumulative energy over the check. |
| `sections.commissioning.loads.<load>.energy.integrated_wh` | Its measured draw integrated over the same time. |
| `sections.commissioning.loads.<load>.energy.compared` | Whether they were compared; not where the declaration says the load reports no energy. |
| `sections.commissioning.loads.<load>.energy.agrees` | Whether they agree within `commission_energy_tolerance`; meaningful only where `compared`. |
| `sections.commissioning.loads.<load>.unreached` | Present when a limit stopped the sweep short of the top of the range; progress is not compared where the sweep is held short. |
| `sections.commissioning.loads.<load>.unreached.from_w` | The level the sweep reached. |
| `sections.commissioning.loads.<load>.unreached.to_w` | The top of the configured range. |
| `sections.commissioning.loads.<load>.unreached.limit` | The limit that held it back. |
| `sections.commissioning.loads.<load>.findings` | Every mismatch or fault found; empty for a clean pass. |
| `sections.commissioning.loads.<load>.findings[].kind` | One of the kinds below. |
| `sections.commissioning.loads.<load>.findings[].step` | The step it is about, from 1; absent where it is about none. |
| `sections.commissioning.loads.<load>.findings[].measured_w` | The measured draw it names, where it is about a draw. |
| `sections.commissioning.loads.<load>.findings[].message` | It in plain words. |
| `sections.commissioning.loads.<load>.findings[].reached_after` | For a `slow-response` finding, how long after the command the load reached the commanded level, rounded up to the second; absent otherwise. |
| `sections.commissioning.loads.<load>.proposal` | The one change to this load's entry in the installation configuration that the findings a device characteristic resolves call for; absent where there is none. A later check, or a later measurement of a range the limits held back, replaces it, built again from every finding of the load's record. |
| `sections.commissioning.loads.<load>.proposal.id` | The proposal's identity, which the adopt command takes: `p-` and ten hexadecimal digits. |
| `sections.commissioning.loads.<load>.proposal.load` | The load whose entry it changes. |
| `sections.commissioning.loads.<load>.proposal.fingerprint` | A digest of the installation configuration, and of every device-profile file it names, that the measurement ran against, taken with every credential value blanked. A proposal is applied only to the configuration it is bound to. |
| `sections.commissioning.loads.<load>.proposal.changes` | The values it would change, in a fixed order: `response_time`, the resolution, the step, the floor, or for an on/off load `on_draw_w`. |
| `sections.commissioning.loads.<load>.proposal.changes[].path` | The key of the value in the load's entry: `response_time`, `resolution_a` or `resolution_w`, `step_a`, `floor_a` or `floor_w`, `on_draw_w`. |
| `sections.commissioning.loads.<load>.proposal.changes[].current` | The value as the entry states it now, or as its device type declares it where the entry does not, written as the configuration writes it. |
| `sections.commissioning.loads.<load>.proposal.changes[].proposed` | The value proposed: the measurement rounded up, with no margin (a response time to the second, a resolution to a hundredth of an amp or a whole watt, an on draw to a whole watt), or for `step_a` and a floor the next whole multiple of the proposed resolution. |
| `sections.commissioning.loads.<load>.proposal.changes[].class` | `characteristic` for a value that says how the installed device behaves; `limit-tightens` for a step or floor raised so the new resolution divides it, which only tightens. A proposal never lowers a limit or protection. |
| `sections.commissioning.loads.<load>.proposal.changes[].measurement` | The measurement that supports it, in words. |
| `sections.commissioning.loads.<load>.adopted` | The outcome of the latest adoption of a proposal of this load; absent where none was adopted. The proposal is then no longer pending, and the load is checked again before it is controlled on the adopted values. The next adoption replaces it. |
| `sections.commissioning.loads.<load>.adopted.proposal` | The identity of the proposal adopted. |
| `sections.commissioning.loads.<load>.adopted.at` | When it was adopted. |
| `sections.commissioning.loads.<load>.adopted.changes` | The values written to the load's entry, as the proposal carried them. |
| `sections.commissioning.loads.<load>.adopted.changes[].path` | The key of the value in the load's entry. |
| `sections.commissioning.loads.<load>.adopted.changes[].current` | The value before it was written. |
| `sections.commissioning.loads.<load>.adopted.changes[].proposed` | The value written. |
| `sections.commissioning.loads.<load>.adopted.changes[].class` | `characteristic` or `limit-tightens`, as in the proposal. |
| `sections.commissioning.loads.<load>.adopted.changes[].measurement` | The measurement that supported it, in words. |
| `sections.commissioning.loads.<load>.faults` | The findings no configuration change resolves, each with a statement saying so; absent where there are none. |
| `sections.commissioning.loads.<load>.faults[].kind` | The kind of the finding it is about. |
| `sections.commissioning.loads.<load>.faults[].step` | The step it is about, from 1; absent where it is about none. |
| `sections.commissioning.loads.<load>.faults[].statement` | That no change to the configuration resolves it without loosening a limit or protection, and the device or its wiring must be fixed. |

## Finding kinds

`not-ready`, `interrupted`, `slow-response`, `coarse-resolution`, `no-reading`,
`site-draw-disagrees`, `energy-disagrees`, `fail-safe-not-engaged`,
`no-step-above-floor`, `not-stopped`, `run-state-disagrees`, `progress-disagrees`,
`progress-did-not-move`.

## What a pass covers

A pass covers a load while its device type and its reported identity are those
it had, and every field of `entry` is equal or changed only in the tightening
direction: a lower `hard_limit_a`, a shorter `fail_safe_after`, a raised
`floor`, tighter protections. Any other change withdraws the pass until the
check is run again, a `response_time` or `resolution` changed in either
direction and a lowered `floor` included.
A sweep a limit stopped short of the top of the range still passes; `unreached`
and each step's `held_back_by` say what was not checked.

### Finishing a range the limits held back

The running system measures an `unreached` part itself, with no one running a
check. It never runs the load for the purpose: it only watches the commands
control gives a continuous load anyway, through the one command gate within
every limit, so a load that is off, or whose need is met, is not measured, and
the unreached part waits for a time the load would draw that much in any case.

- **When a step is observed.** Control passes a command above the level reached
  so far (`unreached.from_w`) and within the top, after a baseline like the
  check's (a grid measurement, taken once the level before had had its response
  time, between two reports of the load that agree), and holds it unchanged for
  as long as the check would hold a step. A step control changes before it is
  judged, or that a lost link, a condition on the load or stale data interrupts,
  is dropped unjudged: no finding, and the pass is unchanged.
- **How it is judged.** By the check's own comparison, in the same code: the
  draw at the first reading once the response time has passed against the
  commanded level, the change in the load's draw against the change at the
  grid, the run state it reports against its draw. A mismatch is a finding
  (kinds below) with the step number continuing from the check's. A load that
  passed keeps its pass unless the check's own rule would fail it, a finding
  now; a load whose check failed is not finished.
- **What is kept.** The step is appended to `steps` with `measured_at` set, and
  any findings to `findings`; `checked_at`, `fail_safe` and `energy` stand,
  progress and energy are not judged again. `unreached.from_w` moves up to the
  level judged, and `unreached` is removed once a step at the top of the load's
  current range (the lower of `unreached.to_w` and the entry's top) is judged.
  It is kept as the check's own is, by the running system, and a state file that
  must not be overwritten is left as it is.
- A new check, or a changed entry the kept pass no longer covers, drops a step
  being observed. Only a continuous load has an unreached range.

### Proposals and faults

Each mismatch the check reports, and each a later measurement of a range the
limits held back reports, is either resolved by a proposal or a fault.

- **A proposal** resolves a response time, a resolution or (for an on/off load)
  an on draw the device does not meet: `response_time` from a `slow-response`
  finding, `resolution_a` or `resolution_w` from the largest gap between the
  commanded and the settled level across the `coarse-resolution` findings, and
  `on_draw_w` from the draw an on/off load settled at. There is one proposal per
  load; several mismatches of one load join it, each value the most demanding
  measured, and a later check or measurement replaces it. Where the proposed
  resolution would leave the step or floor off a whole multiple of it, the
  proposal also carries that step or floor raised to the next whole multiple,
  as a `limit-tightens` change. It never loosens a limit or protection. The
  `solcharge commission` report prints each proposal's `id` and values and the
  command that adopts it, `solcharge adopt <configuration file> <id>`; a
  proposal a measurement of a held-back range made is named, with that command,
  in the reason the running system reports for the load. Adopting it ends it
  and records the outcome under `adopted`; see `SETUP.md`.
- **A fault** is every other mismatch: a failure to stop or to engage the
  fail-safe, a disagreement of site draw, energy, run state or progress, no
  reading, progress that did not move, no step above the floor, and a resolution
  or on draw coarser than any valid configuration can hold under the hard limit,
  a slow response no longer than the entry's own response time, values that
  the configuration's own strict validation would refuse only when proposed
  together, and any value the configuration's own strict validation would refuse in the
  load's entry (a response time that, with the reporting interval, would not
  fall short of the load's fail-safe time; a floor or on draw above the site's
  hard limit or the load's plausible draw ceiling).
  It carries a statement that no configuration change resolves it, and no
  proposal.
- **An incomplete check** (`not-ready`, `interrupted`) carries neither.

Passes are read once as `run` starts: a pass earned while `run` is running takes
effect when `run` next starts.
