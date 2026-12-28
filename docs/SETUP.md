# Setting up solcharge

This is written for someone who has only the release: the `solcharge` binary, the commented example
configuration in `examples/`, the schemas in `schema/`, this guide, `STATE.md` and `MQTT.md`.

`solcharge` is one static program for Linux on amd64. It needs nothing installed beside it: no runtime, no
library, no service of its own. It reads an installation configuration file, keeps what it must not lose
across a restart in one state file (see `STATE.md`), and publishes its site and loads to home automation over the
broker (see `MQTT.md`). It has five commands:

```
solcharge validate <configuration file>
solcharge commission <configuration file> [load]
solcharge adopt <configuration file> <proposal>
solcharge run <configuration file>
solcharge simulate <configuration file>
```

**Installing for the first time?** Do steps 1 to 8 in order. The reference after them explains every setting and
command. You need a Linux amd64 host, your message broker (with its address, user name and password), the topic your
meter publishes the grid power on, and Home Assistant. Run the host commands in a root shell (`sudo -i`, or `su -`).

## Verify your download

Step 1. Do this on any computer where GitHub's command-line tool, `gh`, is signed in. It does not have to be the
host. These steps apply to releases after v0.1.0. v0.1.0 was built differently and they do not work on it. Replace
`vX.Y.Z` with the release you want, here and everywhere below. Start in a new, empty folder.

A release publishes two files: the archive and a `SHA256SUMS` that lists the archive's checksum. The archive
unpacks into `release/`, which holds its own `release/SHA256SUMS`, a different file listing the checksum of
each unpacked file. Below, verify the published `SHA256SUMS` (beside the archive) and the program,
`release/solcharge`:

```
gh release download vX.Y.Z --repo Resident-X/solcharge
sha256sum -c SHA256SUMS        # on macOS: shasum -a 256 -c SHA256SUMS
commit=$(gh api repos/Resident-X/solcharge/commits/vX.Y.Z --jq .sha)
gh attestation verify solcharge-vX.Y.Z-linux-amd64.tar.gz --repo Resident-X/solcharge \
  --signer-workflow Resident-X/solcharge/.github/workflows/release-build.yml \
  --source-ref refs/heads/main --source-digest "$commit" --deny-self-hosted-runners
gh attestation verify SHA256SUMS --repo Resident-X/solcharge \
  --signer-workflow Resident-X/solcharge/.github/workflows/release-build.yml \
  --source-ref refs/heads/main --source-digest "$commit" --deny-self-hosted-runners
tar -xzf solcharge-vX.Y.Z-linux-amd64.tar.gz
gh attestation verify release/solcharge --repo Resident-X/solcharge \
  --signer-workflow Resident-X/solcharge/.github/workflows/release-build.yml \
  --source-ref refs/heads/main --source-digest "$commit" --deny-self-hosted-runners
```

Each `gh attestation verify` must succeed; if one fails, do not install that download.

Now copy the two downloaded files to the host (put your host's name in place of the example one):

```
scp solcharge-vX.Y.Z-linux-amd64.tar.gz SHA256SUMS root@host.example:/root/
```

If the host does not accept a root login, copy them to your own account there and move them to `/root/`. Then, **on the
host**, check the archive and then every file inside it. Every line must end in `OK`:

```
cd /root
sha256sum -c SHA256SUMS
tar -xzf solcharge-vX.Y.Z-linux-amd64.tar.gz
cd release
sha256sum -c SHA256SUMS
```

Stay in `/root/release` for the next steps.

What this shows: each of the three files is, byte for byte, one that the project's release workflow
(`release-build.yml`) produced from the main branch, on a runner GitHub hosts, at the commit the release's tag
names. It does not show that the code at that commit is free of faults.

The release is built with GitHub's SLSA Build L3 reusable-workflow arrangement. Two points of that level are
not claimed:

- The provenance does not record the version step (patch, minor or major) chosen when the release was started.
  It names the files and the release, and changes nothing the compiler is given.
- The release workflow lives in the project's own repository. It is kept apart from the code and dependencies
  being built, not from someone able to change the workflows on the main branch.

## Step 2: put the files in place

Create a user for the service. On Debian, Ubuntu and other systemd hosts:

```
useradd --system --user-group --no-create-home --home-dir /var/lib/solcharge --shell /usr/sbin/nologin solcharge
```

On Alpine and other OpenRC hosts with BusyBox:

```
addgroup -S solcharge
adduser -S -D -H -h /var/lib/solcharge -s /sbin/nologin -G solcharge solcharge
```

Then, on either, install the program and make the directories. The service user cannot create them itself. The last
one is only used if you turn on recording (see the reference):

```
install -m 0755 solcharge /usr/local/bin/solcharge
install -d -o solcharge -g solcharge -m 0750 /etc/solcharge
install -d -o solcharge -g solcharge -m 0750 /var/lib/solcharge
install -d -o solcharge -g solcharge -m 0750 /var/lib/solcharge-recordings
```

Put your broker password in a file only the service user can read. Run the second command, type the password, press
Enter, then press Ctrl-D:

```
install -o solcharge -g solcharge -m 0400 /dev/null /etc/solcharge/broker-password
cat > /etc/solcharge/broker-password
```

If your broker has no password, skip these two commands and leave `username` and `password_file` out in step 3.

## Step 3: write the configuration and check it

This is a small configuration for one EV charger. Paste the whole block:

```
cat > /etc/solcharge/site.yaml <<'EOF'
broker:
  url: tcp://broker.example:1883
  username: solcharge
  password_file: /etc/solcharge/broker-password
site:
  zone: Europe/London
  hard_limit_a: 63
  import_limit_w: 0
  import_limit_time: 30s
  fallback_grace: 2m
  import_value: 0.30
  export_value: 0.05
  grid:
    topic: site/grid
    unit: W
    freshness: 60s
    plausible:
      min_w: -30000
      max_w: 30000
ocpp:
  listen: ":8887"
state_dir: /var/lib/solcharge
loads:
  - name: charger
    type: ocpp-charger
    variant: single-phase
    hard_limit_a: 32
    fail_safe_confirm_time: 2m
    charge_point_id: wallbox
    draw:
      freshness: 30s
      plausible:
        min_w: -50
        max_w: 10800
standing_policy:
  demands:
    - name: solar charging
      load: charger
      days: [mon, tue, wed, thu, fri, sat, sun]
      from: "00:00"
      until: "23:59"
  priority:
    - load: charger
      demand: solar charging
EOF
chown solcharge:solcharge /etc/solcharge/site.yaml
chmod 0640 /etc/solcharge/site.yaml
```

Now change the values for your site with an editor (`vi /etc/solcharge/site.yaml`). Get these right:

- `broker.url` and `broker.username`: your broker.
- `site.zone`: your time zone. `site.hard_limit_a`: your main fuse or breaker, in amps.
- `site.grid`: the topic and unit (W or kW) of your grid power, positive for import (add `sign: inverted` if
  your meter reports export as positive). If the message is not a bare number, add `field:` with the name of the value in it.
- `loads`: `hard_limit_a` from your charger's rating and its circuit, and `charge_point_id`.
- The charger port is open on every address. To admit only your charger, add `password:` under its load and set
  the same password in the charger.

`examples/ocpp-charger.yaml` in the release explains every setting. Check the file, as the service user:

```
su -s /bin/sh solcharge -c '/usr/local/bin/solcharge validate /etc/solcharge/site.yaml'
```

It ends with `/etc/solcharge/site.yaml is valid`, or lists every problem. Fix them and run it again.

## Step 4: try it with simulated devices

No real charger is touched. If the service from step 5 is already running, stop it first, because a trial uses the same
port. The first trial uses a made-up house load and sun, and needs no broker:

```
su -s /bin/sh solcharge -c '/usr/local/bin/solcharge simulate /etc/solcharge/site.yaml'
```

It first checks the simulated charger, which takes about five minutes. A good run prints `commissioning check PASSED`
and then `controlling the simulated devices from the simulated site` (scroll back if broker errors bury them). Press Ctrl-C to stop. If your broker is
reachable, Home Assistant shows the trial too; if not, the log repeats that it cannot reach it, and the trial still
runs.

**Before you start a trial again:** the simulated car keeps its charge across a restart, and a car charged above 80%
fails the check. Either set **Vehicle state of charge** below 80 in Home Assistant (leave the vehicle connected)
before stopping, or stop the trial and clear its saved state:

```
rm -rf /var/lib/solcharge/simulation
```

**Then try it on your real grid power** (optional). Add these lines to the end of the file. If a real solcharge
already runs on the same broker, also read "`simulate`" in the reference and give the trial its own names.

```
cat >> /etc/solcharge/site.yaml <<'EOF'
simulation:
  live: true
EOF
su -s /bin/sh solcharge -c '/usr/local/bin/solcharge simulate /etc/solcharge/site.yaml'
```

The simulated charger is checked before it is controlled. The system adds its draw to your real grid power, and at each step the change in
that figure must be within `tuning.commission_site_tolerance_w` (300 W unless set) of the change in the charger's draw.
So the check fails if:

- something else in the house switches on or off, or a cloud passes, during a step;
- an import limit holds back the first step;
- your meter is not reporting (some sleep with the inverter after dark).

A failed check prints `commissioning check FAILED`. The program **stays running**, so read the log, not the service
status. The simulated load is then held at no more than its floor, and the trial checks it again by itself, each time
`tuning.retry_interval` (5 minutes unless set) has passed since its last check ended, until it passes. It is then
controlled, with nothing to restart. The log, the alert and the load's reason say it will be tried again, and a repeat
that finds the same kind of thing has a one-line result in the log.

A simulated car charged above 80% keeps failing, with retries, until you lower **Vehicle state of charge** from Home
Assistant. If ordinary house changes keep failing the check, you may widen the tolerance **for the trial only**, then
stop the trial and start it again:

```
cat >> /etc/solcharge/site.yaml <<'EOF'
tuning:
  commission_site_tolerance_w: 1500
EOF
```

**Remove it before using real devices** (step 8): it would weaken their real check.

## Step 5: run it as a service

Use the block for your host. With no commissioning pass yet, the service starts no charger.

### systemd

```
cat > /etc/systemd/system/solcharge.service <<'EOF'
[Unit]
Description=solcharge solar-aware load scheduler
Wants=network-online.target
After=network-online.target

[Service]
User=solcharge
Group=solcharge
ExecStart=/usr/local/bin/solcharge run /etc/solcharge/site.yaml
Restart=on-failure
RestartSec=10

[Install]
WantedBy=multi-user.target
EOF
systemctl daemon-reload
systemctl enable --now solcharge
```

Day to day:

```
systemctl status solcharge
systemctl restart solcharge
systemctl stop solcharge
systemctl start solcharge
journalctl -u solcharge -f
```

### OpenRC

```
cat > /etc/init.d/solcharge <<'EOF'
#!/sbin/openrc-run
description="solcharge solar-aware load scheduler"
supervisor=supervise-daemon
command="/usr/local/bin/solcharge"
command_args="run /etc/solcharge/site.yaml"
command_user="solcharge:solcharge"
output_log="/var/log/solcharge.log"
error_log="/var/log/solcharge.log"
respawn_delay=10

depend() {
	use net
	after net
}

start_pre() {
	checkpath -f -m 0640 -o solcharge:solcharge /var/log/solcharge.log
}
EOF
chmod 0755 /etc/init.d/solcharge
rc-update add solcharge default
rc-service solcharge start
```

Day to day:

```
rc-service solcharge status
rc-service solcharge restart
rc-service solcharge stop
rc-service solcharge start
tail -f /var/log/solcharge.log
```

The log file is not rotated; add it to your host's log rotation.

## Step 6: check it started well

Read the whole log with `journalctl -u solcharge` or `less /var/log/solcharge.log`. Each start begins with `/etc/solcharge/site.yaml is valid`. A load not yet
commissioned is reported as `uncommissioned`, and a charger that has not connected as `cannot be read`. Both are
expected now. If the log keeps saying the broker cannot be
reached, check `broker.url`, the user name and the password: the program keeps trying and does not exit. When it is
connected, the retained topic `solcharge/status` reads `online` and the **Solcharge site** device appears in Home
Assistant. A configuration it refuses makes it exit with code 1 (2 means a command was typed wrongly).

## Step 7: add the card to Home Assistant

The release carries `solcharge-card.js`, one card that shows the site and every load and takes each action, with
no build step and nothing else to install. Without it, every entity and the plain controls still work.

1. Copy `solcharge-card.js` into the `www` folder of your Home Assistant configuration (create the folder if it is
   missing; restart Home Assistant after creating it). The file is on the host at `/root/release/solcharge-card.js`,
   and in the archive on the computer you downloaded to. If your Home Assistant has no shell, use one of its
   add-ons that edits or shares its files to create the folder and upload the file. We have not tried that route.
2. In Home Assistant, open Settings, Dashboards, the three-dot menu, Resources, and add `/local/solcharge-card.js`
   as a JavaScript module.
3. Edit a dashboard, add a card, choose Manual, and enter:

   ```yaml
   type: custom:solcharge-card
   ```

   If your configuration sets `home_automation.base_topic` or `home_automation.node_id`, give the card the same
   values as `base_topic` and `node_id` (both default to `solcharge`).

After you copy a newer `solcharge-card.js`, change the resource to `/local/solcharge-card.js?v=2` (and `v=3` for the
next update). Browsers keep the old file otherwise, and the card keeps showing the old version.

Anyone who can use the dashboard can ask a load for something and read the answer, without access to the broker:
the card sends each load's request through that load's "Request command" entity. Changing the standing policy
needs a Home Assistant administrator, because it goes through Home Assistant's MQTT publish action, which only an
administrator may use; anyone else sees the standing policy and today's plan read-only. Each action shows what it
would do and asks to confirm before it is sent.

## Step 8: commission your real charger

If you ran a trial, first:

1. Stop the service (`systemctl stop solcharge`, or `rc-service solcharge stop`).
2. Remove the `simulation:` and `tuning:` lines you added to the file (`vi /etc/solcharge/site.yaml`).
3. Clear what the trial left on the broker (see "Clear what is left on the broker" below).
4. Check the file again, then start the service (`systemctl start solcharge`, or `rc-service solcharge start`):

```
su -s /bin/sh solcharge -c '/usr/local/bin/solcharge validate /etc/solcharge/site.yaml'
```

Set your charger to dial `ws://<this host>:8887/ocpp/wallbox` (your port and `charge_point_id`), and let the host's
firewall accept that port. With the charger connected, a car plugged in and your meter reporting, run:

```
su -s /bin/sh solcharge -c '/usr/local/bin/solcharge commission /etc/solcharge/site.yaml'
```

It takes several minutes and prints a report of each step. It exits 0 when every load passed; only then is the load
started. If it prints a proposal, see "`adopt`" in the reference.

## Upgrade, roll back, remove

**Upgrade.** Do all of step 1 for the new release, including both checksum checks. Then stop the service (`systemctl stop solcharge`, or
`rc-service solcharge stop`), back up, replace the program, check the file and start it again. If
`/root/solcharge-backup` is left from an earlier upgrade, rename it first. Run these in `/root/release`:

```
mkdir /root/solcharge-backup
cp -a /etc/solcharge /root/solcharge-backup/etc-solcharge
cp -a /var/lib/solcharge /root/solcharge-backup/var-solcharge
cp -a /usr/local/bin/solcharge /root/solcharge-backup/solcharge
install -m 0755 solcharge /usr/local/bin/solcharge
su -s /bin/sh solcharge -c '/usr/local/bin/solcharge validate /etc/solcharge/site.yaml'
```

Start it (`systemctl start solcharge`, or `rc-service solcharge start`), and copy the new card as in step 7.

**Roll back.** Stop the service, put the old program, configuration and state back, then start it:

```
install -m 0755 /root/solcharge-backup/solcharge /usr/local/bin/solcharge
cp -a /root/solcharge-backup/etc-solcharge/. /etc/solcharge/
cp -a /root/solcharge-backup/var-solcharge/. /var/lib/solcharge/
```

An older program that finds a newer state file starts with no commissioning passes and leaves the file alone.

**Remove.** On a systemd host:

```
systemctl disable --now solcharge
rm /etc/systemd/system/solcharge.service
systemctl daemon-reload
userdel solcharge
```

On an OpenRC host:

```
rc-service solcharge stop
rc-update del solcharge default
rm /etc/init.d/solcharge /var/log/solcharge.log
deluser solcharge
```

Then, on either. This deletes the configuration, the password, the state and any recorded days:

```
rm -rf /usr/local/bin/solcharge /etc/solcharge /var/lib/solcharge /var/lib/solcharge-recordings /root/solcharge-backup
```

Then clear the broker, as below.

### Clear what is left on the broker

The broker keeps the announcements after the program is gone, so Home Assistant still lists the devices. The same is
true of the simulated controls after a trial. With the service or trial stopped, install the broker's client tools
(`apt-get install mosquitto-clients`, or `apk add mosquitto-clients`).

Put your broker and user in the client's options file, in a private folder. For an `ssl://` broker or another port,
add a line `-p 8883` (your port), and for `ssl://` also `--cafile /etc/ssl/certs/ca-certificates.crt` (or your own
CA file). If your broker has no password, leave out `-u`:

```
dir=$(mktemp -d)
cat > "$dir/mosquitto_sub" <<'EOF'
-h broker.example
-u solcharge
EOF
```

Run this line by itself and type the password (or just press Enter if there is none). It is not shown or kept in
shell history:

```
printf 'Broker password: '; read -rs PASSWORD; echo
```

Then clear. The pattern matches the site and a load named `charger`. List all your load names there (in lower case, other
characters as `_`), as in
`(_(charger|heater))?`, so that another instance's devices are left alone. If you set `base_topic`, `node_id` or
`discovery_prefix` under `home_automation`, use yours in place of `solcharge` and `homeassistant`:

```
[ -z "$PASSWORD" ] || printf -- '-P %s\n' "$PASSWORD" >> "$dir/mosquitto_sub"
unset PASSWORD
cp "$dir/mosquitto_sub" "$dir/mosquitto_pub"
XDG_CONFIG_HOME="$dir" mosquitto_sub --retained-only -W 5 -F '%t' -t 'solcharge/#' -t 'homeassistant/+/+/+/config' |
  grep -E '^(solcharge/|homeassistant/[^/]+/solcharge(_charger)?/)' |
  while read -r topic; do
    XDG_CONFIG_HOME="$dir" mosquitto_pub -r -n -t "$topic"
  done
rm -rf "$dir"
```

## Reference: the configuration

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
- `capacity_kwh` and `efficiency`: the energy the car's battery holds, in kilowatt-hours, and the share of the energy
  delivered that reaches it (above 0, up to 1; left out is 1). They turn a one-off target given as a charge level
  into the energy to deliver. `tuning.session_absence` (default 30s) is how long the car must be gone before its
  session, and any one-off target set for it, ends.
- `cautious_rate_w`: the rate, in watts of energy delivered, a demand with a `deadline` is predicted to need until the
  load's own rate is learned from its runs (`tuning.deadline_runs` of them); left out, it is the load's lowest running
  power. A standing demand's `deadline` is a time of day after its window's start and no later than its end, and the
  demand needs a `target_kwh`; `tuning.deadline_margin` brings the grid's start forward of the latest moment that
  still reaches it. A `cautious_rate_w` you set must not be above what the load delivers; the lowest running power
  never is. A run that shows the load slower than the rate in use is allowed for at once: the next demand's latest
  start moves earlier, so the grid, if surplus has not met the target by then, is drawn sooner. The expected time and
  the will-miss alert keep the learned or cautious rate.
- Deadlines are supported only where the load's energy register moves in steps of 100 Wh or finer and is reported at
  least every 30 seconds, moved or not, and where a normal run delivers at least 500 Wh and lasts at least 10 minutes.
  Outside that a deadline may be missed, and nothing detects or warns of it. A shorter run may teach nothing.

A charger may be given a `hard_limit_a` up to 80 A, the most its signalling can express; set it from the charger's
rating.

## Device profiles and the schemas

A device that publishes its state and takes commands as messages on your broker, under topics of its own, is
described by a device profile: one file per device type, written by you or taken from the device's own project.
Name each profile and its file in the configuration (the path is relative to the configuration file's directory and
may not leave it), and have each load select one with `profile` instead of `type`, giving its own `base_topic`
if its device publishes under one (it is joined literally in front of each of the profile's topics; leave it out
and the profile's topics are used as written). Two loads of one device type share one profile and differ only in
their `base_topic`.

```
profiles:
  heater: heater.yaml
loads:
  - name: heater
    profile: heater
    base_topic: home/heater/
```

A profile can only say where each value is found (a topic and, if the payload is structured, a field), its unit and
scale, what each state value means, and how the device is commanded and its fail-safe refreshed. It holds no
expression, template or include, and any other key is refused. It holds the device type's declaration (control shape,
commandable range and resolution, response time, protections, fail-safe, the states and measurements the device
reports, its variants) and a role for the command, for every value the declaration says the device reports and for the
fail-safe refresh. A device of the on/off shape must declare its minimum on and off times. The validate command reads the
configuration and every profile it names as one unit, names the file and the item of each problem in the one report,
and refuses all of it on any one. A device that reports progress towards a target needs its plausible rate of progress
stated in the load's entry as `progress_rate` (a `min_per_hour` and a `max_per_hour`, above 0 and the first below the
second, in the progress unit the profile declares); it has no default.

The release carries one synthetic example profile, `examples/profiles/generic-device-profile.yaml`, and an example
configuration that binds it, `examples/profiles/generic-device.yaml`, in a subfolder the release copies separately
(the files directly under `examples` are configurations, each validated as one). Copy both beside each other, change the
topics and values to what your device publishes and accepts, and check them with `validate`. The example profile is the
one the simulation mode runs a simulated device by. A device must publish its fail-safe state to be controlled above its
floor: the profile names the topic of its `fail_safe_armed` role, and until an armed report follows each fail-safe
refresh the load is held at no more than its floor.

A profile may also give a `satisfied` role: the topic (and field) where the device reports that it has all it needs,
with the payload values that mean `satisfied` and `in-need` (either or both may be mapped). A load that stops by itself
while its device reports `satisfied` is idle, not a load that stopped responding: it is not commanded again to
resume, and it is commanded and draws again once the device reports `in-need` or stops reporting `satisfied`. A device
that publishes no such value is never taken as satisfied, and a report that is stale, replayed, from before the link
was established afresh or cannot be read is not taken as satisfied. Commissioning waits until the device is in need
before it measures the load's draw, and a load that stays satisfied for as long as the check waits is reported as not
tested.

A device without a `satisfied` role cannot be alerted on repeated self-stops: its own report cannot tell a finished cycle
from a trip, so a load that stops by itself over and over only shows on its card that it stopped by itself and when it
will be restarted, and no `keeps-stopping` alert is raised for it. A load restarted after it stopped by itself waits for
its declared minimum off time first. A load with no declared minimum off time and no satisfied report that trips and restarts is
shown as stopped by itself but not alerted.

A profile may also give an `identity` role: the topic (and field) where the device reports its own serial or
identifier. A commissioning pass is for the device that earned it, so a different value there withdraws the pass. A
device is never required to publish one: without the role, the load's identity is the profile's name with its base
topic, reported once a live message has arrived, and a unit swapped for another of the same type behind the same
topics is then not noticed; the fail-safe confirmed again on every link and the hard limits remain the safeguards.
Editing a profile is a change to every load that selects it: an edit that only tightens its declaration (a lower
maximum, a higher minimum, a shorter fail-safe time, a lower fail-safe level, longer protections) keeps the passes, and
any other edit withdraws them until each load is commissioned again.

At run time a device on the broker must publish its state, its own draw and, to be controlled above its floor, its
fail-safe state, on its own, not only as retained messages: a message the broker marks retained or redelivered is never
acted on. Each time the system's broker connection is made, the device's availability goes unavailable and then
available, the device stops reporting for the configured loss bound and then reports again, or it reports its
fail-safe not armed, the load's link starts afresh: the fail-safe refresh is sent again, the load is held at no more
than its floor (off, for an on/off load) until an armed report follows the refresh, and the device's state is read
again. A value the profile locates that is absent, of the wrong type, unmapped, or outside its plausible range is
treated as missing and named in the log with the load, the role and the topic.

`schema/solcharge.schema.json` and `schema/device-profile.schema.json` are JSON Schemas of the configuration and of
the profile format, for an editor, a configuration interface or an assistant that holds only the release to check what
it writes. They state the shape of each item and the sections and items that must be there; the validate command is the authority,
because it also judges values against each other (a minimum below its maximum, the minimum on and off times of an on/off
device, a role for each value the declaration says the device reports, a hard limit within what the device draws), which
a schema does not state. A document the schema admits can still be refused by validate; one the schema refuses for its
shape is always refused.

A test walks every item the reader accepts, removes each in turn from a valid document and gives each a value of the
wrong kind, and holds the schema to the reader's verdict; these are the rules only validate judges, because each
depends on another item or on how large a value is:

- a load names its device `type` or a `profile`, one of the two;
- the items the load's device needs: `ocpp.listen` and the load's `charge_point_id` for a charger reached over OCPP, `profiles` for a load that selects one;
- a load's `draw` binding has a `topic` and a `unit` only where its device does not report its own draw;
- `progress_rate` where the device reports progress;
- `max_stops` and `stop_period` together;
- the battery the priority list or a demand refers to (`site.battery`, its `state_of_charge`, a demand's `from_battery`);
- each demand and forced run is named in the priority list, and an entry there names a load and a demand, the battery or a group;
- the `duration` or `energy_kwh` the forced run's `bound` calls for;
- `retention_days` with a `location`;
- each role and declaration item the declaration's shape and reports call for (a role for each value reported, the minimum on and off times of an on/off device, `progress_unit` with a progress role);
- a duration of zero: the schema's pattern admits `0s`, and validate refuses it wherever a duration must be above zero.

## Reference: `validate`

```
solcharge validate site.yaml
```

Prints every problem in the file, one per line with its place in the file, and exits with failure when the file is
refused; otherwise it says the file is valid and exits 0. It reads the file, the profile files it names and the broker password file, and controls nothing. `commission`,
`run` and `simulate` refuse the same files with the same report.

## Reference: `commission`

```
solcharge commission site.yaml
solcharge commission site.yaml charger
```

Before the system will start or raise a load, the load must pass a commissioning check. The check steps the load
across its range within every limit, compares what it does with its device type's declaration and the site's own
measurements, proves the device's own fail-safe engages, and prints a report of each step. `commission` is a client
of the running system: start `run` first (step 5), with the load connected and the broker delivering the site's
measurements, and run `commission` as the user the system runs as, from the same configuration file. The system
runs the check itself, through the same command gate and within the same limits as its own control, while it keeps
controlling your other loads; only the check commands the load being checked, and the system reports that load as
under commissioning in its log and in this command's output until the check ends. Naming no load checks each load in
turn, one at a time; a request for a load already under a check is refused with that reason. It takes several
minutes, because it waits for the device's fail-safe to engage. It also waits out any protection the load's device
type declares (minimum on time, minimum off time, limit on stops) before it starts or stops the load, saying why and
for how long; you can interrupt it while it waits, which leaves a running load running. It can be repeated for one
load at any time without stopping the system.

The request travels over a local channel under `state_dir` (a `control` directory holding a socket and a token, each
readable only by the user the system runs as): a caller without that user's access to `state_dir` is refused, and
nothing reaches the channel through the broker or home automation. With no system running on the file, `commission`
checks nothing and says so. If the command is stopped, its connection drops or the system stops while a check runs,
the check ends as a failed check: the load is left at no more than its floor, the failure and its reason are kept in
the state file, and no pass comes of it; run `commission` again.

A load of the on/off shape is commanded off and then on, and its fail-safe is a stop. Where the device's declaration
says it reports its run state, the check compares it with the load's measured draw while it commands the load on and
off, and where it reports progress towards a target, the check holds the load at the top of its range until the
reported progress has changed twice, or the time the load's `progress_rate` minimum needs has passed, and compares it
with the plausible rate; it says so when the progress did not move. A value the declaration says the device does not
report (cumulative energy, for one) is not compared and is not a failure.

It exits 0 when every load it checked passed and 1 otherwise; the running system, not the command, keeps the result in
the state file, and controls the load afterwards only if a pass covers it. A pass is
for the device and the configuration it was earned on: a different device, or a changed load entry in the file,
needs the check again. Changing `response_time` or `resolution_a` in either direction, or lowering `floor_a`, needs
it again; raising `floor_a` does not. When a charger follows a step more slowly or more coarsely than stated, the
report names the value measured and the key to set. After upgrading from a version that declared a charger's most as
32 A, every existing pass is withdrawn once: run `commission` again. A load without a covering pass is neither started nor raised, and the control mode says
so, naming this command.

## Reference: `adopt`

When a check finds that the device follows a command more slowly or more coarsely than the entry states, the report
prints a proposal and the command that adopts it:

```
solcharge adopt site.yaml p-0123456789
```

`adopt` is, like `commission`, a client of the running system's local channel, and needs the same access. The system,
not the command, writes the file: it changes only that load's entry (the lines of the changed values, or one added
line), keeps every other byte of the file and its comments, replaces the file atomically and keeps the previous file
beside it as `<configuration file>.previous`, overwritten by the next adoption. That backup holds the file's
credentials, so it is never placed in the state directory. The system's user therefore needs write access to the
configuration file's directory; without it the adoption is refused before anything changes. The system then reads
the written file again with full strictness and puts it in force while it keeps controlling the other loads; the
adopted load is held until it is commissioned again, because adopting a characteristic withdraws its pass.

It is refused, and the file, the configuration in force and the state file stay as they were, when the proposal is
not the load's pending one (the refusal names the pending ones), when a check of the load is under way, when the
configuration file or a profile file it names was edited after the system loaded it or the proposal was made against
another configuration (restart the system on the file, commission the load again and adopt the new proposal), when it
would loosen a limit or protection, when the result fails the configuration's strict validation, or when the entry is
written in a form that cannot be rewritten line by line (flow style, an anchor, a quoted or multi-line value). If the
written file fails the re-read the system restores the previous file from the backup, keeps the previous
configuration in force and leaves the proposal pending; if the restore fails too it keeps the configuration it had
loaded, controls nothing on the written file and reports the fault, naming the backup to restore by hand. With no
system running the command refuses, saying so. Nothing offered through the broker or home automation adopts a
proposal.

## Reference: `run`

```
solcharge run site.yaml
```

The control mode. It runs the control loop on the real clock over each load's driver, on the site's measurements
as the broker delivers them, until it is stopped (SIGINT or SIGTERM). It shares the surplus between your loads
and keeps grid import to a minimum; a load is never raised on stale or missing data, so with no measurement it holds
each load at its floor or off. If the broker cannot be reached it keeps trying and holds the loads safe until
readings arrive.

Run it under your host's service manager so it restarts after a reboot. It reads the state file once as it starts:
a missing, unreadable or newer-versioned file is reported once, and no load is started or raised until it is
commissioned again. A restart keeps the commissioning passes, the energy totals, the last accepted standing policy, demand windows,
deadlines and learned rates (see `STATE.md`).

While it runs it serves the local channel `commission` uses, so one system serves a state directory at a
time, and `state_dir` needs a path short enough for a socket under it (about 80 characters or fewer). A system that
cannot serve the channel says so at start and keeps controlling; no load can then be commissioned until it is restarted.

## Reference: `simulate`

```
solcharge simulate site.yaml
```

The simulation mode runs the system on the same file, as one process on this host, against a simulated charger
for each charger load. It never controls a real device: it listens for chargers on this host's loopback address
only (127.0.0.1, at the port of `ocpp.listen`), and each simulated charger dials that address with the load's
`charge_point_id` and password. Every charger load in a run is simulated; a run that mixes real and simulated loads
is not supported. It commissions each simulated charger before controlling it, in real time, so expect the check to
take minutes, and it keeps those passes for that run only: it never writes the site's state file. Use it to see the
system work before a charger is installed, or to try a configuration safely.

A simulated load whose check does not pass is held at no more than its floor and checked again by the run itself, once
`tuning.retry_interval` (default 5m) has passed since its last check ended, one load at a time (the earliest due
first), until it passes; it is then controlled. The other loads stay controlled meanwhile. The log, the alert and the
load's reason in home automation say the check will be tried again, and name no command. The full report is printed
for a load's first check, when the kinds of finding change and on a pass; a repeat with the same kinds is one line. A
simulated vehicle above its taper point (`simulation.vehicle_taper_from_pct`) keeps failing until its state of charge
is lowered from home automation. The control mode starts no check by itself.

A load that selects a device profile is simulated too: the simulation mode starts a simulated device driven only by
the profile, which publishes and takes commands on the profile's own topics, reached inside the process and never on
your broker, so it cannot command a real device; it is commissioned with the real check before it is controlled.

A trial's load entry is the real device's entry, unchanged: it differs only in where the device is reached (the
simulation mode dials the loopback address), and nothing in the entry says it is simulated.

**Scripted (the default).** The site is a scripted house load and solar generation, and the meter reads every 5s
unless the optional `simulation.meter_interval` sets another, which must be above 0s. The run needs no broker. It
still shows its state in your home-automation system when it can reach the broker (it keeps trying). A
`password_file` that cannot be read refuses the whole file, as for every command; for a broker with no password,
leave the key out.

**Live.** Set `simulation.live: true` to run on the site's real grid power: the system controls on the grid
measurement the broker delivers, with each simulated charger's draw added, so you see how it would behave on your
site before the charger exists. It needs the broker and its password, and refuses to start without them. It never
changes a real measurement or publishes over one: it refuses to start, naming the clash, if anything it publishes
(the home-automation tree under `home_automation.base_topic`, including its command topics, and the discovery prefix)
equals or covers a topic the file reads a measurement from, or a simulated load has a broker draw binding, which
would read a real device's draw. `solcharge validate` reports the same clashes for a file that sets `simulation.live`.
**If the real system already runs on that broker, give the trial its own `home_automation.base_topic` and `node_id`**,
or the trial overwrites the real system's entities and its online/offline status. The combined figure is stale
whenever the real reading is: missing, old, not a number, redelivered or outside its plausible range.

**Recording.** The optional `recording` section makes a run write the site's measurements to disk, so the benchmark
can replay real days. `recording.location` is an absolute directory, which must lie outside any repository (the
file is refused, by `validate` too, when it or a directory above it holds a `.git` entry); `recording.retention_days`
is how many days to keep, a day exactly that old being kept, and unset keeps every day. Each run writes one feed file
per local day under `<location>/<year>-<month>-<day>/`, finished days are compressed, and the grid, solar and battery
readings are always recorded as real while a load's draw is recorded as real in `run` and as simulated in `simulate`,
so a replay never takes simulated draw for what the meter saw. A simulation on its scripted site records nothing and
says so at start. A recording that cannot be written drops lines and says so once; it never stops control. Give each run its own recording location: two runs recording one site into one location record its days twice. A
feed file another run is still writing is never repaired, compressed or removed; a run that stopped mid-line has its
file repaired at the next start. To benchmark the recorded days, `export SOLCHARGE_REAL_DAYS=<location>`.

**The simulated vehicle.** Each simulated charger carries a vehicle that charges as a real one does: its state of
charge rises with the energy it takes, the current it accepts falls from `simulation.vehicle_taper_from_pct`
(default 80) down to a trickle at full, and it draws nothing when full. `simulation.vehicle_kwh` (default 60) is
its battery and `simulation.vehicle_start_pct` (default 20) the charge it is first plugged in at. In home automation
each load's device has a **Vehicle connected** switch and a **Vehicle state of charge** number (0 to 100), which set
the simulated vehicle; a command that was retained or redelivered is ignored. The state you set is kept in a
`simulation` folder under `state_dir`, apart from the site's state file, and holds no credentials, so it is still in
force after a restart.

**It says what it is.** The site device shows a **Run mode** entity (`simulated devices on scripted site
measurements` or `simulated devices on real site measurements`), and each simulated load's device is named
"(simulated)". The topics are in [MQTT.md](MQTT.md).

## What leaves the host

Only the connection to the broker `broker.url` names, and the chargers that connect to `ocpp.listen`. The system
has no feature that sends site data anywhere else, and nothing off site is needed for it to control a load.
