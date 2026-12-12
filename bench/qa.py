"""Measure real CLI runs on a private loopback page, including evidence writes."""
import argparse
import functools
import http.server
import json
import math
import os
from pathlib import Path
import statistics
import resource
import sys
import subprocess
import tempfile
import threading
import time

ROOT = Path(__file__).resolve().parents[1]


class Site(http.server.SimpleHTTPRequestHandler):
    def log_message(self, *_):
        pass


def sample(bin_path, base, size, mode):
    with tempfile.TemporaryDirectory() as tmp:
        d = Path(tmp)
        env = dict(os.environ, OKO_HOME=str(d / "browser"), OKO_QA_DIR=str(d / ".qa"),
                   OKO_SESSION="benchmark", OKO_CHROME_ARGS="--window-size=760,540 --no-first-run --use-mock-keychain")
        def run(*args):
            p = subprocess.run([bin_path, "qa", *args], cwd=d, capture_output=True, env=env)
            if p.returncode:
                raise RuntimeError(p.stderr.decode()[-400:])
            return json.loads(p.stdout)

        run("init", "--base-url", base, "--screenshots=" + ("false" if mode == "off" else "true"))
        for i in range(size):
            steps = ([dict(action="open", target="/qa-controls.html")] if i == 0 else [])
            steps.append(dict(action="assert", args=["visible", "#orders"]))
            name = f"R{i:04}"
            (d / ".qa/cases" / (name + ".yaml")).write_text(json.dumps(dict(id=name, title=name, steps=steps)))
        start = time.monotonic()
        result = run("run", *(["--video"] if mode == "clips" else []))
        elapsed = time.monotonic() - start
        path = Path(result["report"]).parent
        events = json.loads((path / "run.json").read_text())["events"]
        assert len(result["cases"]) == size and len(events) == size + 1 and result["status"] == "PASS"
        ms = sorted(e["ms"] for e in events[1:])
        print(json.dumps(dict(size=size, mode=mode, seconds=round(elapsed, 2),
                              child_peak_kib=resource.getrusage(resource.RUSAGE_CHILDREN).ru_maxrss // (1024 if sys.platform=="darwin" else 1),
                              median_ms=statistics.median(ms), p95_ms=ms[math.ceil(size*.95)-1],
                              bytes=sum(f.stat().st_size for f in path.rglob("*") if f.is_file()))), flush=True)


if __name__ == "__main__":
    p = argparse.ArgumentParser(description=__doc__)
    p.add_argument("--binary", type=Path, default=ROOT / "oko")
    p.add_argument("--sizes", nargs="+", type=int, default=[50, 200, 1000])
    p.add_argument("--modes", nargs="+", choices=["off", "screens", "clips"], default=["off", "screens", "clips"])
    args = p.parse_args()
    with http.server.ThreadingHTTPServer(("127.0.0.1", 0), functools.partial(Site, directory=str(ROOT / "e2e/testdata"))) as server:
        threading.Thread(target=server.serve_forever, daemon=True).start()
        for size in args.sizes:
            for mode in args.modes:
                sample(args.binary.resolve(), f"http://127.0.0.1:{server.server_port}", size, mode)
        server.shutdown()

