#!/usr/bin/env python3
"""Closure line for /start-work: what is open and what needs attesting again.

The engine flags an older attestation record for good, even after a newer one
covers the same criterion, so its queue counts cannot be read directly. This
judges each criterion by its newest attestation record instead.

Run from the repository root, with the graph index built.
"""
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

# What is open comes from the graph: the queue holds only criteria whose inputs
# are all in, so it misses those still waiting on something beneath them.
gaps = json.loads(subprocess.check_output(
    ["./engine/staircase", "--format", "json", "gaps"]))["data"]
open_now = {
    g["criterion"]["id"]
    for key in ("gaps", "coverage_pending", "review_ready", "violated")
    for g in gaps[key]
}
requirement_chain = set()
for folder in ("requirements", "obligations", "journeys", "personas"):
    for path in glob.glob("specs/%s/*.C*.req.yaml" % folder):
        requirement_chain.add(field(open(path).read(), "id"))
open_now &= live & requirement_chain

changed = []
for crit, (_, text) in sorted(newest.items()):
    ref = re.search(r"reference: '(\{.*\})'", text)
    if crit not in open_now and crit in current and ref:
        recorded = json.loads(ref.group(1).replace("''", "'"))["entries"]
        if inputs(recorded) != inputs(current[crit]):
            changed.append(crit)

for label, crits in (
        ("Changed since last attested", changed),
        ("Open, never attested", sorted(open_now - set(newest))),
        ("Open, withdrawn or failed", sorted(open_now & set(newest)))):
    print("%s: %d %s" % (label, len(crits), " ".join(crits)))
