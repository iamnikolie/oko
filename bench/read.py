#!/usr/bin/env python3
"""How much of a page does the quick `oko read <url>` keep, and how fast is it?

    python3 bench/read.py mine --refresh   # read every address in tabs: the reference
    python3 bench/read.py mine             # read them the quick way and compare

"mine" is ~/.oko/bench/mine.txt, one address per line. The lists and the
recorded texts stay there: they show what their owner reads, so they never go
into this repository. e2e/testdata/read-*.html are invented pages with the same
shapes, for the ordinary test run.

Uses its own headless profile (OKO_PROFILE=readbench), so no logins are involved.
"""
import argparse, collections, json, os, re, subprocess, time
from concurrent.futures import ThreadPoolExecutor

ROOT = os.path.dirname(os.path.dirname(os.path.abspath(__file__)))
DIR = os.path.expanduser("~/.oko/bench")
ENV = dict(os.environ, OKO_PROFILE="readbench")


def words(md):
    return re.findall(r"\w+", re.sub(r"\]\([^)]*\)|[*_`#|]", " ", md or "").lower())


def oko(*args, timeout=240):
    r = subprocess.run([args_.oko, *args], capture_output=True, text=True, env=ENV, timeout=timeout)
    return r.stdout


def read(urls, browser):
    """Reads urls in batches; returns {url: {via, why, text, failed}}."""
    size = 12 if browser else 20
    batches = [urls[i:i + size] for i in range(0, len(urls), size)]

    def one(n):
        cmd = ["--session", f"bench{n}", "read", "--json", "--links", "none", "--max", "0", "--timeout", "120"]
        out = oko(*cmd, *(["--browser"] if browser else []), *batches[n])
        try:
            pages = json.loads(out)["pages"]
        except (ValueError, KeyError):
            pages = [{"asked": u, "failed": "no output"} for u in batches[n]]
        return {p["asked"]: {"via": p.get("via"), "why": p.get("why", ""), "failed": p.get("failed", ""),
                             "text": (p.get("page") or {}).get("markdown", "")} for p in pages}

    out = {}
    with ThreadPoolExecutor(3) as pool:
        for r in pool.map(one, range(len(batches))):
            out.update(r)
    return out


def main():
    urls = [u.strip() for u in open(f"{DIR}/{args_.list}.txt") if u.strip()]
    if args_.n:
        urls = urls[:: max(1, len(urls) // args_.n)]
    ref_file = f"{DIR}/{args_.list}.reference.json"
    oko("up", "--headless")
    try:
        t = time.time()
        got = read(urls, args_.refresh)
        wall = time.time() - t
    finally:
        oko("down")
    if args_.refresh:
        with open(ref_file, "w") as f:
            json.dump(got, f, ensure_ascii=False)
        os.chmod(ref_file, 0o600)
        print(f"recorded {sum(bool(p['text']) for p in got.values())} of {len(urls)} pages in {wall:.0f}s")
        return
    ref = json.load(open(ref_file))
    via = collections.Counter(p["via"] if p["text"] else "not read" for p in got.values())
    print(f"{len(urls)} addresses in {wall:.0f}s: " + ", ".join(f"{k} {v}" for k, v in via.most_common()))
    print("why a tab: " + ", ".join(f"{k} {v}" for k, v in collections.Counter(
        re.sub(r"net::\S+|HTTP \d+", lambda m: m[0], p["why"]) for p in got.values() if p["via"] == "tab").most_common(12)))
    rows = []
    for u, p in got.items():
        want = words(ref.get(u, {}).get("text"))
        if p["via"] != "download" or not p["text"] or len(want) < 60:
            continue
        missing = collections.Counter(want) - collections.Counter(words(p["text"]))
        rows.append((sum(missing.values()) / len(want), len(want), len(words(p["text"])), u, [w for w, _ in missing.most_common(6)]))
    rows.sort(reverse=True)
    n = len(rows) or 1
    print(f"downloads compared with a tab: {len(rows)}; words missing: " + ", ".join(
        f"over {int(x * 100)}%: {sum(r[0] > x for r in rows)}" for x in (0.05, 0.2, 0.5)) + f"; median {rows[n // 2][0]:.1%}")
    noise = sorted((r[2] / r[1] for r in rows), reverse=True)
    print(f"extra text (menus and the like): median {noise[n // 2]:.2f}x, over 1.5x: {sum(x > 1.5 for x in noise)}")
    lost = [u for u, p in got.items() if not p["text"] and len(words(ref.get(u, {}).get("text"))) >= 60]
    print(f"read in a tab before, not now: {len(lost)}")
    for r in rows[: args_.show]:
        print(f"  {r[0]:4.0%} of {r[1]:6d}, got {r[2]:6d}  {r[3][:90]}  {' '.join(r[4])}")
    for u in lost[: args_.show]:
        print(f"  not read: {u[:90]}  {got[u]['failed'][:80]}")


ap = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
ap.add_argument("list", help="name of the list in ~/.oko/bench, without .txt")
ap.add_argument("--refresh", action="store_true", help="record the reference: every page in a tab")
ap.add_argument("--oko", default=os.path.join(ROOT, "oko"), help="binary to test")
ap.add_argument("-n", type=int, default=0, help="only about this many addresses, spread over the list")
ap.add_argument("--show", type=int, default=15, help="worst pages to print")
args_ = ap.parse_args()
if __name__ == "__main__":
    main()
