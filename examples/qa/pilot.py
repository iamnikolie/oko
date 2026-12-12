"""Run a synthetic, disposable business regression on loopback. Python standard library only."""
import argparse
import datetime
import hashlib
import http.server
import json
import os
from pathlib import Path
import subprocess
import tempfile
import threading

HERE = Path(__file__).resolve().parent
ROOT = HERE.parents[1]
PAGE = (HERE / "pilot.html").read_text()
BUILD = hashlib.sha256(Path(__file__).read_bytes() + PAGE.encode()).hexdigest()[:16]
ENVIRONMENT = "schema1-seedA-owner-viewer-980x800"
SEED = dict(project="Oak", budget="200", hours="8", version=1, state="New", ledger="0.00")
FLOW = {"request": ("New", "Requested"), "order": ("Requested", "Ordered"),
        "receipt": ("Ordered", "Received"), "invoice": ("Received", "Invoiced"),
        "settle": ("Invoiced", "Settled")}


class Site(http.server.BaseHTTPRequestHandler):
    def log_message(self, *_):
        pass

    def reply(self, body, status=200, mime="application/json"):
        self.send_response(status)
        self.send_header("Content-Type", mime + "; charset=utf-8")
        self.send_header("Cache-Control", "no-store")
        self.end_headers()
        self.wfile.write(body.encode())

    def do_GET(self):
        if self.path not in ("/owner", "/viewer"):
            return self.reply("", 204)
        html = PAGE.replace("__STATE__", json.dumps(self.server.record).replace("<", "\\u003c"))
        self.reply(html.replace("__FAULTS__", json.dumps(self.server.faults)), mime="text/html")

    def do_POST(self):
        if self.path != "/record":
            return self.reply("", 404)
        data = json.loads(self.rfile.read(int(self.headers["Content-Length"])))
        item, op = self.server.record, data["op"]
        if item["version"] != data["version"]:
            return self.reply('{"notice":"Stale"}', 409)
        if op == "save":
            if int(data["hours"]) > 24 or int(data["budget"]) < 0:
                return self.reply('{"notice":"Invalid"}', 422)
            item.update({k: data[k] for k in ("project", "budget", "hours")})
        elif op == "invoice" and item["state"] == "Invoiced":
            return self.reply('{"notice":"Duplicate"}', 409)
        elif op in FLOW and FLOW[op][0] == item["state"]:
            item["state"] = FLOW[op][1]
            if op == "settle":
                item["ledger"] = "99.00" if self.server.faults else "90.00"
        else:
            return self.reply('{"notice":"Wrong order"}', 422)
        item["version"] += 1
        self.reply(json.dumps(dict(record=item, notice="Saved")))


def step(action, target, **kw):
    return dict(action=action, target=target, **kw)


def check(*args):
    return dict(action="assert", args=args)


def exact(selector, value):
    return check("exact-text", "#" + selector, value)


def fill(name, value):
    return step("fill", "#" + name, value=value)


def click(name, text=None):
    return step("click", "#" + name, **({"wait_text": text} if text else {}))


def cases():
    owner = step("open", "/owner", role="owner")
    viewer = step("open", "/viewer", role="viewer")
    result = []

    def case(title, *steps, parent=None):
        key = f"P{len(result)+1:02}"
        deps = [parent or "P01"] if result else []
        result.append(dict(id=key, title=title, priority="critical", depends_on=deps,
                           feature="operations", requirements=[key], steps=[owner, *steps]))

    case("Seed and role readiness", step("viewport", "980x800"),
         exact("version", "Schema 1 · seed A · owner"), exact("state", "New"),
         check("accessible-names"), check("load-under", "10000"))
    case("Discount follows amount", fill("amount", "100"), exact("discount", "10.00"))
    case("Half-even at half cent", fill("rate", "1"), fill("amount", "0.5"),
         check("money", "#discount", "0.00", "en-US", "2", "half-even"))
    case("Clear rate", fill("rate", ""), exact("discount", "0.00"))
    case("Leap day", fill("day", "2028-02-29"), exact("date", "2028-02-29"))
    case("Impossible date", fill("day", "2024-02-30"), exact("date", "Invalid"))
    case("Weekend rule", fill("day", "2026-12-19"), exact("shift", "Weekend"))
    case("Regular day", exact("shift", "Regular"))
    case("Sorted grid", click("sort"), check("cell", "#grid", "Key", "O-1", "Total", "123.40"),
         check("exact-text", "tbody tr:first-child td:first-child", "O-2"))
    case("Filtered grid", click("filter"), check("count", "tbody tr", "1"),
         check("cell", "#grid", "Key", "O-2", "Total", "0.005"))
    case("Empty and next page", click("empty"), check("count", "tbody tr", "0"),
         click("next"), check("cell", "#grid", "Key", "O-3", "Total", "7.50"))
    case("Failed save leaves committed hours intact", fill("hours", "26"), click("save", "Invalid"),
         check("all-responses", "POST", "/record", "422"), viewer, check("value", "#hours", "8"))
    case("Save timecard and reopen", fill("hours", "7"), click("save", "Saved"), owner,
         check("value", "#hours", "7"))
    case("Project and budget persist across profiles", fill("project", "Maple"), fill("budget", "450"),
         click("save", "Saved"), viewer, exact("role", "viewer"), check("disabled", "#save"),
         check("value", "#project", "Maple"), check("value", "#budget", "450"))
    for op in ("request", "order", "receipt", "invoice"):
        case("Record " + op, click(op, "Saved"), exact("state", FLOW[op][1]),
             check("request-count", "POST", "/record", "1"), parent=f"P{len(result):02}")
    case("Duplicate invoice rejected", click("invoice", "Duplicate"),
         check("all-responses", "POST", "/record", "409"), exact("state", "Invoiced"), parent="P18")
    case("Simulated settlement and ledger", click("settle", "Saved"), viewer, exact("state", "Settled"),
         check("money", "#ledger", "90.00", "en-US", "2", "half-up"), parent="P19")
    return result


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--out", type=Path)
    parser.add_argument("--screens", action="store_true")
    args = parser.parse_args()
    work = args.out.resolve() if args.out else Path(tempfile.mkdtemp(prefix="oko-pilot-"))
    work.mkdir(parents=True, exist_ok=True)
    project = work / ".qa"
    env = dict(os.environ, OKO_HOME=str(work / "browser"), OKO_SESSION="pilot",
               OKO_QA_DIR=str(project), OKO_HUMAN="", OKO_QA_BUILD=BUILD,
               OKO_QA_ENVIRONMENT=ENVIRONMENT, OKO_TAB="",
               OKO_CHROME_ARGS="--window-size=980,800 --use-mock-keychain --no-first-run")

    def run(*argv, fail=False):
        p = subprocess.run([ROOT / "oko", "qa", *argv, "--timeout", "4s"], cwd=work,
                           env=env, text=True, capture_output=True, timeout=300)
        if bool(p.returncode) != fail:
            raise RuntimeError(p.stderr + p.stdout[:400] + str(project))
        return json.loads(p.stdout)

    with http.server.ThreadingHTTPServer(("127.0.0.1", 0), Site) as server:
        threading.Thread(target=server.serve_forever, daemon=True).start()
        run("init", "--base-url", f"http://127.0.0.1:{server.server_port}", "--roles", "owner,viewer",
            "--screenshots=" + str(args.screens).lower())
        plan = cases()
        for row in plan:
            (project / "cases" / (row["id"] + ".yaml")).write_text(json.dumps(row, indent=2))
        mapping = dict(features=[dict(id="operations", requirements=[c["id"] for c in plan])])
        (project / "product-map.yaml").write_text(json.dumps(mapping))
        if len(run("plan")) != 20:
            raise RuntimeError("Incomplete pilot")
        ids = []
        for i in range(4):
            server.record, server.faults = SEED.copy(), i == 3
            result = run("run", "--strict", "--suite", "regression", fail=server.faults)
            key = result["run"]
            print(key, result["status"], result["report"], flush=True)
            if server.faults:
                break
            ids.append(key)
            checks = []
            for cid, role, fields, expected in [
                    ("P13", "owner", ["hours"], "7"), ("P14", "viewer", ["project", "budget"], "Maple/450"),
                    ("P20", "viewer", ["state", "ledger", "version"], "Settled/90.00/8")]:
                checks.append(dict(case=cid, role=role, time=datetime.datetime.now(datetime.timezone.utc).isoformat(),
                                   source_revision="reader-1", expected=expected,
                                   actual="/".join(str(server.record[k]) for k in fields), status="PASS"))
            path = project / "runs" / key / "adapter.json"
            path.write_text(json.dumps(dict(schema=1, run=key, build=BUILD, environment=ENVIRONMENT, checks=checks)))
            run("decision", key, "--external", str(path))
        print(json.dumps(run("qualify", *ids, "--fault-run", key, "--expect-fault", "P02@3,P20@5")))
        server.shutdown()


if __name__ == "__main__":
    main()
