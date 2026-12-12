"""Verify independent workers and shared-resource serialization on a loopback page."""
import functools
import http.server
import json
import os
from pathlib import Path
import subprocess
import sys
import tempfile
import threading

ROOT = Path(__file__).resolve().parents[2]


def main():
    site = functools.partial(http.server.SimpleHTTPRequestHandler, directory=ROOT/"e2e/testdata")
    with tempfile.TemporaryDirectory() as work, http.server.ThreadingHTTPServer(("127.0.0.1", 0), site) as server:
        threading.Thread(target=server.serve_forever, daemon=True).start()
        path = Path(work)
        env = dict(os.environ, OKO_SESSION="worker-smoke", OKO_HOME=str(path/"browsers"), OKO_QA_DIR=str(path/".qa"),
                   OKO_QA_BUILD="local", OKO_QA_ENVIRONMENT="seed-1",
                   OKO_CHROME_ARGS="--no-first-run --use-mock-keychain")
        subprocess.run([ROOT/"oko", "qa", "init", "--base-url", f"http://127.0.0.1:{server.server_port}",
                        "--screenshots=false"], env=env, check=True, stdout=subprocess.PIPE)
        groups = []
        for name, resource in zip("ABCD", ["left", "right", "left", "third"]):
            steps = [dict(action="open", target="/qa-controls.html"), dict(action="assert", args=["visible", "#ref"])]
            case = dict(id=name, title=name, steps=steps, depends_on=["B"] if name=="D" else [])
            (path/".qa"/"cases"/(name+".yaml")).write_text(json.dumps(case))
            groups.append(dict(resources=[resource], cases=[name]))
        manifest = path/"groups.json"
        manifest.write_text(json.dumps(groups))
        result = json.loads(subprocess.check_output([sys.executable, ROOT/"examples/qa/workers.py", manifest,
                                                    "--binary", ROOT/"oko", "--workers", "2"], env=env))
        actual = sorted("".join(sorted(a["case"] for a in job["attempts"])) for job in result["jobs"])
        if not result["passed"] or actual != ["AC", "BD"]:
            raise RuntimeError(result)
        print("Two isolated workers, four verified cases, two serialized groups")
        server.shutdown()


if __name__ == "__main__":
    main()
