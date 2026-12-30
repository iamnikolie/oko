"""Check that oko still reads the live results pages of every search engine.

Run before a release: make serp. Four page loads, one per engine. An engine that asks for
a human check is reported as blocked, which is not a layout failure.
"""
import concurrent.futures
import json
import os
import subprocess
import sys

OKO = os.path.join(os.path.dirname(os.path.dirname(os.path.abspath(__file__))), "oko")
FULL = {"bing", "ddg"}  # engines whose result links carry the site's address


def check(engine):
    base = [OKO, "--session", "serp-" + engine]
    try:
        r = subprocess.run(base + ["search", "--new", "-e", engine, "--json", "wikipedia kyiv history"],
                           capture_output=True, text=True, timeout=60)
    finally:
        subprocess.run(base + ["close"], capture_output=True, timeout=30)
    if r.returncode:
        blocked = "human checks" in r.stderr
        return engine, "blocked" if blocked else "FAIL", r.stderr.strip().splitlines()[0]
    rs = json.loads(r.stdout)["results"]
    problems = []
    if len(rs) < 5:
        problems.append(f"only {len(rs)} results")
    if sum(bool(x.get("snippet")) for x in rs) < len(rs) / 2:
        problems.append("snippets missing")
    if any(not x.get("url") and not x.get("shown") for x in rs):
        problems.append("results without any address")
    if engine in FULL and any(not x.get("url") for x in rs):
        problems.append("addresses no longer decoded")
    return engine, "FAIL" if problems else "ok", "; ".join(problems) or f"{len(rs)} results"


with concurrent.futures.ThreadPoolExecutor(4) as pool:
    rows = list(pool.map(check, ["google", "bing", "ddg", "brave"]))
for row in rows:
    print("%-7s %-8s %s" % row)
sys.exit(any(r[1] == "FAIL" for r in rows))
