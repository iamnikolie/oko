"""Check machine-readable Go test output for missing or skipped browser controls."""
import collections
import json
import sys

counts = collections.Counter()
for line in sys.stdin:
    row = json.loads(line)
    if row.get("Package", "").endswith("/e2e") and row["Action"] == "pass":
        counts[row.get("Test")] += 1
for key in sys.argv[1:]:
    name, expected = key.split("=")
    if counts[name] != int(expected):
        sys.exit(f"{name} passed {counts[name]} times, expected {expected}")
    print(name, counts[name])
