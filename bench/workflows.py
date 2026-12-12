"""Measure warm CLI latency and stdout tokens on local pages.

Run after make build with Python 3.9+ and tiktoken==0.11.0.
The first tokenizer load may download the o200k_base vocabulary.
"""
import argparse
import http.server
import json
import math
import os
import platform
import statistics
import subprocess
import tempfile
import threading
import time
from pathlib import Path

import tiktoken

ROOT = Path(__file__).resolve().parents[1]


class Fixture(http.server.SimpleHTTPRequestHandler):
    def __init__(self, *args, **kwargs):
        super().__init__(*args, directory=str(ROOT / "e2e/testdata"), **kwargs)

    def log_message(self, *args):
        pass


def benchmark(binary, env, base, repeats):
    encoding = tiktoken.get_encoding("o200k_base")
    samples = {}

    def call(*args, data=None):
        proc = subprocess.run([binary, *args], env=env, input=data, text=True,
                              capture_output=True, timeout=30)
        if proc.returncode:
            raise RuntimeError(f"{args[0]} failed: {proc.stderr} {proc.stdout}")
        return proc.stdout

    def measure(name, task, warm):
        start = time.perf_counter_ns()
        output = task()
        elapsed = (time.perf_counter_ns() - start) / 1e6
        if not warm:
            tokens = len(encoding.encode_ordinary(output))
            samples.setdefault(name, []).append((elapsed, tokens))
        return output

    try:
        call("up", "--headless")
        call("open", base + "/actions.html")
        print(call("--version").strip(), platform.system(), platform.machine(),
              call("eval", "navigator.userAgent").strip())
        # Both forms check the same three visible controls, four times.
        targets = ["#customer", "#priority", "#review"] * 4
        data = json.dumps([{"action": "wait", "target": t} for t in targets])

        def separate():
            return "".join(call("wait", t, "--json") for t in targets)

        def batch():
            return call("batch", "-", data=data)

        cases = [("12 wait commands", separate), ("12 waits in batch", batch)]
        for i in range(repeats + 1):
            for name, task in (cases if i % 2 else cases[::-1]):
                result = measure(name, task, i == 0)
                if task is batch and len(json.loads(result)["results"]) != len(targets):
                    raise RuntimeError("incomplete batch")

        call("eval", """()=>{document.body.innerHTML=Array.from({length:400},
            (_,i)=>'<button>Item '+i+'</button>').join('')}""")
        call("snap")
        for i in range(repeats + 1):
            warm = i == 0
            call("eval", f"()=>{{document.querySelector('button').textContent='Updated {i}'}}")
            delta = measure("snap --diff, 1 change", lambda: call("snap", "--diff"), warm)
            if f"Updated {i}" not in delta or len(delta.splitlines()) != 1:
                raise RuntimeError("unexpected diff")
            measure("snap, 400 buttons", lambda: call("snap"), warm)
            same = measure("snap --diff, unchanged", lambda: call("snap", "--diff"), warm)
            if same.strip() != "no changes":
                raise RuntimeError("unstable baseline")
            measure("snap --max 40", lambda: call("snap", "--max", "40"), warm)
    finally:
        call("down")

    print(f"{repeats} samples per case, one warmup, {encoding.name} stdout tokens")
    print(f"{'case':<28} {'p50 ms':>8} {'p95 ms':>8} {'p50 tokens':>12}")
    for name, runs in samples.items():
        times, tokens = zip(*runs)
        p95 = sorted(times)[math.ceil(.95 * repeats) - 1]
        print(f"{name:<28} {statistics.median(times):8.1f} {p95:8.1f} "
              f"{statistics.median(tokens):12.0f}")


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--runs", type=int, default=20)
    parser.add_argument("--bin", type=Path, default=ROOT / "oko")
    args = parser.parse_args()
    if args.runs < 1:
        parser.error("--runs must be positive")
    with tempfile.TemporaryDirectory(prefix="oko-bench-") as home, \
            http.server.ThreadingHTTPServer(("127.0.0.1", 0), Fixture) as server:
        threading.Thread(target=server.serve_forever, daemon=True).start()
        env = dict(os.environ, OKO_HOME=home, OKO_PROFILE="default",
                   OKO_TAB="", OKO_SESSION="benchmark", OKO_HUMAN="",
                   OKO_CHROME_ARGS="--use-mock-keychain --password-store=basic "
                                   "--no-first-run --no-default-browser-check")
        try:
            benchmark(args.bin.resolve(), env, f"http://127.0.0.1:{server.server_port}",
                      args.runs)
        finally:
            server.shutdown()


if __name__ == "__main__":
    main()
