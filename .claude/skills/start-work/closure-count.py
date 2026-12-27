#!/usr/bin/env python3
"""Closure line for /start-work: what really needs attesting.

The engine flags an older attestation record for good, even after a newer one
covers the same criterion, so its queue counts cannot be read directly. This
judges each criterion by its newest attestation record instead.

Run from the repository root, with the graph index built.
"""
import datetime
import glob
import json
import re
import subprocess
import tempfile


def field(text, key):
    m = re.search(r'^%s: "?([^"\n]*)' % key, text, re.M)
    return m.group(1) if m else ""


def inputs(entries):
    return {(e["input_id"], e.get("state"), e.get("artifact_version"))
            for e in entries if e.get("status") != "deprecated"}


now = datetime.datetime.now(datetime.timezone.utc).strftime("%Y-%m-%dT%H:%M:%SZ")

live = set()
for path in glob.glob("specs/**/*.C*.req.yaml", recursive=True):
    text = open(path).read()
    if field(text, "type") == "criterion" and field(text, "status") != "deprecated":
        live.add(field(text, "id"))

newest = {}
for path in glob.glob("specs/evidence/*-ATTEST*.req.yaml"):
    text = open(path).read()
    crit = re.sub(r"^EVD-|-ATTEST.*$", "", field(text, "id"))
    if crit in live and field(text, "observed_at") >= newest.get(crit, ("",))[0]:
        newest[crit] = (field(text, "observed_at"), text)

# A queue of its own, so that nothing left over in the local one is read.
with tempfile.TemporaryDirectory() as tmp:
    def attestation(command):
        return subprocess.check_output(
            ["./engine/staircase", "--format", "json", "--parent-queue-db",
             tmp + "/queue.db", "attestation", command])
    attestation("sweep")
    queue = json.loads(attestation("queue"))["data"]["entries"]
current = {}
for entry in sorted(queue, key=lambda e: e["enqueued_at"]):
    current[entry["parent_criterion_id"]] = entry["payload"]["entries"]

withdrawn, changed = [], []
for crit, (_, text) in sorted(newest.items()):
    until = field(text, "valid_until")
    if field(text, "result") != "pass" or (until[:1].isdigit() and until <= now):
        withdrawn.append(crit)
        continue
    ref = re.search(r"reference: '(\{.*\})'", text)
    if crit in current and ref:
        recorded = json.loads(ref.group(1).replace("''", "'"))["entries"]
        if inputs(recorded) != inputs(current[crit]):
            changed.append(crit)

never = sorted(c for c in current if c in live and c not in newest)

for label, crits in (("Changed since last attested", changed),
                     ("Never attested", never),
                     ("Withdrawn or failed", withdrawn)):
    print("%s: %d %s" % (label, len(crits), " ".join(crits)))
