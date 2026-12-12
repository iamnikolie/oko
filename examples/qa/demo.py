"""Run one case against a healthy, broken and repaired local web form."""
import argparse
import http.server
import json
import os
from pathlib import Path
import shutil
import subprocess
import tempfile
import threading

HERE = Path(__file__).resolve().parent
ROOT = HERE.parents[1]


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--out", type=Path)
    parser.add_argument("--video", action="store_true")
    args = parser.parse_args()
    work = args.out.resolve() if args.out else Path(tempfile.mkdtemp(prefix="oko-demo-"))
    work.mkdir(parents=True, exist_ok=True)
    project = work / ".qa"
    site = work / "site"
    site.mkdir()
    original = (ROOT / "e2e/testdata/actions.html").read_text()
    env = dict(os.environ, OKO_HOME=str(work / "browser"), OKO_SESSION="demo",
               OKO_QA_DIR=str(project), OKO_HUMAN="", OKO_TAB="",
               OKO_CHROME_ARGS="--use-mock-keychain --password-store=basic "
                               "--no-first-run --no-default-browser-check")

    def oko(*command, failure=False):
        result = subprocess.run([ROOT / "oko", "qa", *command, "--timeout", "4s"],
                                cwd=work, text=True, capture_output=True, env=env,
                                timeout=90)
        if bool(result.returncode) != failure:
            raise RuntimeError(result.stderr + result.stdout)
        return json.loads(result.stdout)

    class Site(http.server.SimpleHTTPRequestHandler):
        def __init__(self, *a, **kw):
            super().__init__(*a, directory=str(site), **kw)

        def log_message(self, *args):
            pass

    with http.server.ThreadingHTTPServer(("127.0.0.1", 0), Site) as server:
        threading.Thread(target=server.serve_forever, daemon=True).start()
        try:
            oko("init", "--base-url", f"http://127.0.0.1:{server.server_port}")
            shutil.copy(HERE / "order.yaml", project / "cases")
            shutil.copy(HERE / "product-map.yaml", project)
            for phase in ["healthy", "broken", "repaired"]:
                env["OKO_QA_BUILD"] = phase
                html = original.replace("Ready for ", "Wrong customer ") if phase == "broken" else original
                (site / "actions.html").write_text(html)
                selector = ["--failed"] if phase == "repaired" else ["--suite", "smoke"]
                video = ["--video"] if args.video else []
                report = oko("run", *selector, *video, failure=phase == "broken")
                print(phase, report["status"], report["report"], flush=True)
                if phase != "healthy":
                    key = "regressed" if phase == "broken" else "candidate_fix"
                    if oko("compare")["cases"].get(key) != ["ORDER-1"]:
                        raise RuntimeError("Unexpected comparison")
            print(json.dumps(oko("coverage"), indent=2))
        finally:
            server.shutdown()


if __name__ == "__main__":
    main()
