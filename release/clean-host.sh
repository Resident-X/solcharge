#!/bin/sh
# The clean-host demonstration: run inside a container that holds nothing but a minimal operating system
# image, with the release directory mounted read-only at /release. It shows the release's statically linked
# binary validates the example installation configuration, then runs the simulation mode in real time and as one
# process, which connects its simulated charger, passes the commissioning check and controls it from the
# simulated site; and it lists the process's open sockets, which are only listeners and connections on the
# loopback address, none leading off the host. The listing is a structural check of the peers' addresses, not a
# judgement of what is sent. Started by `task release:clean-host`.
set -eu

# SC_DEMO_RELEASE points the script at another release directory (the test of its input guards uses a missing one).
R=${SC_DEMO_RELEASE:-/release}
W=$(mktemp -d)
log="$W/simulate.log"
cd "$W"

say() { printf '== %s\n' "$*"; }
fail() { printf 'FAILED: %s\n' "$*" >&2; [ -f "$log" ] && cat "$log" >&2; exit 1; }

# The overrides of the demonstration's timings are judged before anything runs, so a malformed one is refused
# at once (REQ-SELF-CONTAINED-ARTEFACT-001.C1).
fail_safe_after=${SC_DEMO_FAIL_SAFE_AFTER:-20s}
report_interval=${SC_DEMO_REPORT_INTERVAL:-2s}
response_time=${SC_DEMO_RESPONSE_TIME:-5s}
meter_interval=${SC_DEMO_METER_INTERVAL:-3s}
commission_bound=${SC_DEMO_COMMISSION_BOUND:-300}
for v in "$fail_safe_after" "$report_interval" "$response_time" "$meter_interval"; do
	case "$v" in
	[1-9]*s) case "${v%s}" in *[!0-9]*) fail "a timing override must be whole seconds such as 20s, not $v" ;; esac ;;
	*) fail "a timing override must be whole seconds such as 20s, not $v" ;;
	esac
done
case "$commission_bound" in [1-9]*) case "$commission_bound" in *[!0-9]*) fail "the commissioning bound must be whole seconds, not $commission_bound" ;; esac ;; *) fail "the commissioning bound must be whole seconds, not $commission_bound" ;; esac

say "the release, checked against its checksum file"
(cd "$R" && sha256sum -c SHA256SUMS) || fail "the release does not match its checksum file"

say "the binary is statically linked and needs nothing installed"
if ldd "$R/solcharge" >/dev/null 2>&1; then fail "the binary is dynamically linked"; fi
for tool in go gcc mosquitto; do
	if command -v "$tool" >/dev/null 2>&1; then fail "this host is not clean: $tool is installed"; fi
done

say "validate the example installation configuration"
mkdir -p "$W/state"
# The commissioning check waits on the real clock for the device fail-safe to engage (the configured fail-safe
# time plus one report interval) and, at each step, for the load's response time, so the demonstration shortens
# these on its own copy of the example, stating the response time of the simulated charger and the interval of the
# simulated meter in the configuration exactly as an installer of a fast device would
# (REQ-SELF-CONTAINED-ARTEFACT-001.C1, PER-MAINTAINER-001.C5). Only the copy changes; the artefact has no clock
# seam, flag or test mode. The validation limits bound the values: the fail-safe time must exceed the load's
# response time plus the report interval, and its lapse (less the clock-skew share) must be at least 1s.
# Values: a 20s fail-safe time, a 2s report interval, a 5s response time and a 3s meter interval. The simulated
# charger follows a command at once, so the response time and meter interval only bound how soon each step is
# judged. Eleven of twelve hosted runs on ubuntu-24.04 passed commissioning at these values in 65s to 75s (115s
# with the 10s declared response time and 5s meter interval), the job taking 153s to 167s end to end, which the
# workflow's budget in .github/workflows/clean-host.yml is set from. The fail-safe time is kept at 20s,
# not lower: 12s with 1s leaves the charger's refresh little slack on a loaded runner.
# SC_DEMO_FAIL_SAFE_AFTER, SC_DEMO_REPORT_INTERVAL, SC_DEMO_RESPONSE_TIME and SC_DEMO_METER_INTERVAL (whole
# seconds, such as 20s) and SC_DEMO_COMMISSION_BOUND (seconds) override them for injected-fault runs.
awk -v sd="$W/state" -v fs="$fail_safe_after" -v rt="$response_time" '
	{ sub(/state_dir: \/var\/lib\/solcharge/, "state_dir: " sd); print }
	/^ *fail_safe_confirm_time: / { match($0, /^ */); printf "%*sfail_safe_after: %s\n%*sresponse_time: %s\n", RLENGTH, "", fs, RLENGTH, "", rt }' "$R/examples/ocpp-charger.yaml" > site.yaml
printf 'tuning:\n  report_interval: %s\nsimulation:\n  meter_interval: %s\n' "$report_interval" "$meter_interval" >> site.yaml
# The rewrite must have landed: an example that dropped the anchor key would otherwise run with the default
# five-minute fail-safe and fail only on the bound, with no hint why.
grep -q "state_dir: $W/state" site.yaml || fail "the example has no state_dir line at the shipped path to point at the scratch directory"
grep -q "response_time: $response_time" site.yaml || fail "the example has no fail_safe_confirm_time line to set the stated response time after"
grep -q "fail_safe_after: $fail_safe_after" site.yaml || fail "the example has no fail_safe_confirm_time line to set the shortened fail-safe time after"
SOLCHARGE_MQTT_PASSWORD=unused "$R/solcharge" validate site.yaml || fail "validate refused the example"

# The run is scripted (no simulation.live), so it needs no broker: it still tries the example's broker for its
# home-automation view, which is unreachable on this host, retrying and logging each failed attempt while control goes on.
say "simulate: one process, real time, a simulated charger and site on this host"
SOLCHARGE_MQTT_PASSWORD=unused "$R/solcharge" simulate site.yaml >"$log" 2>&1 &
pid=$!
trap 'kill "$pid" 2>/dev/null || true' EXIT

# The commissioning check runs on the real clock; with the shortened waits it takes about a minute.
waited=0
until grep -q "commissioning check PASSED" "$log"; do
	kill -0 "$pid" 2>/dev/null || fail "the simulation mode stopped before the commissioning check passed"
	grep -q "commissioning check FAILED" "$log" && fail "the commissioning check failed"
	[ "$waited" -lt "$commission_bound" ] || fail "the commissioning check did not pass within ${commission_bound}s"
	sleep 5
	waited=$((waited + 5))
done
say "the simulated charger passed its commissioning check after about ${waited}s"

# Controlled from the simulated site: the control loop starts on the pass (a line the log must carry, with the
# simulated charger's connection), and nothing reports it stalled, lost or uncommissioned over a watch of one
# full fail-safe time plus one report interval (never under 15s).
grep -q "controlling the simulated chargers from the simulated site" "$log" || fail "the control loop never started on the pass (it starts only when every simulated charger passed)"
grep -q "charger .* connected from " "$log" || fail "no simulated charger was seen connecting"
watch=$(( $(printf %s "$fail_safe_after" | tr -d 's') + $(printf %s "$report_interval" | tr -d 's') ))
[ "$watch" -ge 15 ] || watch=15
sleep "$watch"
kill -0 "$pid" 2>/dev/null || fail "the simulation mode stopped while controlling the simulated charger"
for bad in "stalled" "uncommissioned" "cannot be read"; do
	if grep -q "$bad" "$log"; then fail "the simulation mode reported: $bad"; fi
done
say "the simulation mode kept controlling the simulated charger for ${watch}s with nothing reported"
cat "$log"

say "the process's open sockets: only loopback listeners and connections"
# /proc/net/tcp and tcp6 list every TCP socket of the network namespace, so they are filtered to the process's
# own: the inodes of the socket descriptors it holds (/proc/PID/fd). Addresses are hex; 7F is the first octet of
# 127.x.x.x, and the IPv6 loopback is ::1. A listener's remote address is empty (0.0.0.0:0), so only its own
# address is judged.
ls -l "/proc/$pid/fd" | sed -n 's/.*socket:\[\([0-9]*\)\].*/\1/p' >"$W/inodes.txt"
[ -s "$W/inodes.txt" ] || fail "the process holds no socket"
for f in /proc/net/tcp /proc/net/tcp6; do
	awk -v f="$f" 'NR == FNR { mine[$1] = 1; next } FNR > 1 && ($10 in mine) { printf "%s local %s remote %s state %s\n", f, $2, $3, $4 }' "$W/inodes.txt" "$f"
done | tee "$W/sockets.txt"
# UDP sockets (DNS, for one) are listed the same way; a UDP socket has no listener state, so any non-loopback
# local or remote address fails (an unconnected one has remote 0.0.0.0:0, which is not judged).
for f in /proc/net/udp /proc/net/udp6; do
	awk -v f="$f" 'NR == FNR { mine[$1] = 1; next } FNR > 1 && ($10 in mine) { printf "%s local %s remote %s state %s\n", f, $2, $3, $4 }' "$W/inodes.txt" "$f"
done >"$W/udp.txt"
cat "$W/udp.txt"
badudp=$(awk '
	function loop(a) { sub(/:.*/, "", a); return (length(a) == 8 && (substr(a, 7, 2) == "7F" || a == "00000000")) || a == "00000000000000000000000001000000" || a == "00000000000000000000000000000000" || (length(a) == 32 && substr(a, 17) == "FFFF00000100007F") }
	{ if (!loop($3) || !loop($5)) print }' "$W/udp.txt")
[ -z "$badudp" ] || fail "a UDP socket is not on the loopback address: $badudp"
bad=$(awk '
	function loop(a) { sub(/:.*/, "", a); return (length(a) == 8 && substr(a, 7, 2) == "7F") || a == "00000000000000000000000001000000" || (length(a) == 32 && substr(a, 17) == "FFFF00000100007F") }
	{ if (!loop($3)) print; else if ($7 != "0A" && !loop($5)) print }' "$W/sockets.txt")
[ -s "$W/sockets.txt" ] || fail "no socket was listed"
grep -q "state 0A" "$W/sockets.txt" || fail "no listener was found"
[ -z "$bad" ] || fail "a socket is not on the loopback address: $bad"
say "every open socket is on the loopback address; none leads off this host"
