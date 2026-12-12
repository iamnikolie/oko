"""Verify Playwright exports with an installed @playwright/test and Chrome."""
import argparse
import http.server
import json
import os
from pathlib import Path
import subprocess
import tempfile
import threading

ROOT = Path(__file__).resolve().parents[2]


class Site(http.server.BaseHTTPRequestHandler):
    def log_message(self, *_):
        pass

    def do_GET(self):
        if self.path == "/cleanup":
            self.server.receipts += 1
        self.send_response(200)
        self.send_header("Content-Type", "text/html")
        self.end_headers()
        self.wfile.write(b'<main>Order review<input id="code"></main>')


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("modules", type=Path, help="directory containing @playwright/test")
    modules = parser.parse_args().modules.resolve()
    with tempfile.TemporaryDirectory() as work, http.server.ThreadingHTTPServer(("127.0.0.1", 0), Site) as site:
        threading.Thread(target=site.serve_forever, daemon=True).start()
        site.receipts = 0
        path = Path(work)
        env = dict(os.environ, NODE_PATH=str(modules), OKO_QA_DIR=str(path/".qa"), OKO_HOME=str(path/"browsers"),
                   OKO_QA_PARAM_code="synthetic", OKO_SESSION="export-smoke")
        cli = [ROOT/"oko", "qa"]
        base = f"http://127.0.0.1:{site.server_port}"
        subprocess.run(cli+["init", "--base-url", base, "--roles", "owner,viewer"], env=env, check=True)
        (path/"playwright.config.js").write_text("module.exports={use:{channel:'chrome',headless:true},workers:1}")
        for key in ["clean", "broken"]:
            steps = [dict(action="open", target="/", role="owner"),
                     dict(action="fill", target="#code", value="{{code}}"),
                     dict(action="open", target="/", role="viewer"),
                     dict(action="assert", args=["value", "#code", ""]),
                     dict(action="assert", role="owner", args=["value", "#code", "{{code}}"]),
                     dict(action="assert", args=["text", "Order review" if key=="clean" else "ORDER REVIEW"])]
            cleanup = [dict(action="open", target="/cleanup")]
            if key == "broken":
                cleanup.insert(0, dict(action="assert", args=["visible", "#never"]))
            case = dict(id=key, title=key, steps=steps, cleanup=cleanup)
            (path/".qa"/"cases"/(key+".yaml")).write_text(json.dumps(case))
            name = key+".spec.js"
            subprocess.run(cli+["export", key, "-o", name, "--timeout", "2s"], env=env, cwd=path, check=True)
            result = subprocess.run([modules/".bin/playwright", "test", name], env=env, cwd=path,
                                    capture_output=True, text=True, timeout=60)
            if bool(result.returncode) != (key=="broken") or site.receipts != (1 if key=="clean" else 2):
                raise RuntimeError(result.stdout[-1000:]+result.stderr[-500:])
        print("Two isolated roles, exact input, case-sensitive text and cleanup after two failures verified")
        site.shutdown()


if __name__ == "__main__":
    main()
