#!/usr/bin/env python3
"""Reads /_m80/health on stdin and fails if an operation is pending that the
accepted list does not hold as UNROUTED.

The inventory holds every operation AWS's models define, so health lists the
ones m80 does not route. Each of those is on conformance/accepted-drift.json
under the issue that will route it. Anything else pending is a routed
operation that lost its handler.

    curl -s localhost:4290/_m80/health | scripts/check-pending.py
"""
import json
import pathlib
import sys

root = pathlib.Path(__file__).resolve().parent.parent
accepted = json.loads((root / "conformance" / "accepted-drift.json").read_text())
held = {
    line.removeprefix("UNROUTED op ")
    for issue in accepted["issues"]
    for line in issue["findings"]
    if line.startswith("UNROUTED op ")
}
cov = json.load(sys.stdin)["coverage"]
unexpected = [op for op in cov["notImplementedYet"] if op not in held]
print(f'{cov["implemented"]} of {cov["total"]} operations implemented; '
      f'{len(cov["notImplementedYet"]) - len(unexpected)} pending on the accepted list')
if unexpected:
    sys.exit("pending and not on the accepted list: " + ", ".join(unexpected))
