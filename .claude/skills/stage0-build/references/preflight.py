#!/usr/bin/env python3
"""Pre-flight a held implement_slice response before it is submitted.

usage: preflight.py <response.json> <runs-get.json>

<runs-get.json> is `./engine/staircase wf runs get <run-id> --format json` taken
while the run is parked at implement_slice. Run from the worktree root.
Checks: every test-method test_mapping test_ref is exactly `<repo-relative path>::<TestFn>` (inspection and analysis entries cite an existing file; a demonstration entry carries a record)
and names a test function that exists; the response carries no key the served
output schema does not declare, and every key it marks `required` (the engine
states most required fields in each field's `doc` rather than flagging them,
so read the docs too). Exit 1 on any failure, listing each one.
"""
import json
import os
import re
import sys

resp = json.load(open(sys.argv[1]))
schema = json.load(open(sys.argv[2]))["data"]["output_schema"]
fails = []

# The engine serves {field: {doc, required, type, ...}}; accept JSON Schema too.
if "properties" in schema:
    declared = schema["properties"]
    required = schema.get("required", [])
else:
    declared = schema
    required = [k for k, v in schema.items() if isinstance(v, dict) and v.get("required") is True]
for key in required:
    if key not in resp:
        fails.append(f"missing required key: {key}")
for key in resp:
    if key not in declared:
        fails.append(f"key the schema does not declare: {key}")

entries = []
for e in resp.get("test_mapping") or []:
    r = e.get("test_ref", "")
    for one in (r if isinstance(r, list) else [r]):
        entries.append({**e, "test_ref": one})
for e in entries:
    ref = e.get("test_ref", "")
    method = e.get("method", "test")
    if method == "demonstration":
        if not (e.get("record") or "").strip():
            fails.append(f"demonstration entry without a record: {e.get('criterion_id')}")
        continue
    if method != "test":
        # analysis and inspection cite what was examined; only test entries need <path>::<TestFn>
        if not ref.strip():
            fails.append(f"{method} entry without a test_ref: {e.get('criterion_id')}")
        elif not os.path.exists(ref.split("::")[0]):
            fails.append(f"{method} entry cites a missing file: {ref!r}")
        continue
    if ref.startswith("engine-command: "):
        continue
    m = re.fullmatch(r"([\w./-]+_test\.go)::(Test\w+)", ref)
    if not m:
        fails.append(f"test_ref not <path>::<TestFn>: {ref!r}")
        continue
    path, fn = m.groups()
    if not os.path.exists(path):
        fails.append(f"test file missing: {ref}")
    elif not re.search(rf"^func {fn}\(t \*testing\.T\)", open(path).read(), re.M):
        fails.append(f"test function missing: {ref}")

print(f"{len(entries)} test_mapping entries; {len(fails)} failures")
for f in fails:
    print("  " + f)
sys.exit(1 if fails else 0)
