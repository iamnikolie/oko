"""Give a small model browser tasks on a local site and count what it takes.

  python3 bench/agent.py --arm old=/path/oko --arm new=./oko [--runs 1] [--only id,id]

Every arm is one oko binary with its own reference ('oko skill'), its own
headless Chrome and OKO_HOME. Tasks run through 'claude -p' with only oko
allowed in the shell. CLAUDE_CONFIG_DIR picks the login. Costs model usage.
"""
import argparse
import concurrent.futures as cf
import html
import http.server
import json
import os
import re
import shutil
import statistics
import subprocess
import tempfile
import threading
import time
import urllib.parse
from pathlib import Path

SENT = {}  # form posts by token, the independent record of what was submitted
LOCK = threading.Lock()
NAMES = [f"{c} {n}" for c in ("Red", "Blue", "Green", "Black", "White") for n in ("kettle", "lamp", "chair", "mug", "clock", "shelf", "radio", "vase")]
PRICES = [round(20 + (i * 37 % 91) + (i % 7) / 10, 2) for i in range(len(NAMES))]
CITIES = [(f"{a}{b}", 10000 + (i * 7919) % 90000, "coast" if i % 3 == 0 else "inland")
          for i, (a, b) in enumerate((a, b) for a in ("Nor", "Sel", "Var", "Tam", "Bel", "Kor") for b in ("dale", "wick", "mouth", "ford", "ham"))]


def page(title, body):
    return f"<!doctype html><meta charset=utf-8><title>{title}</title><nav><a href=/>Home</a> <a href=/help>Help</a></nav><main><h1>{title}</h1>{body}</main>"


def routes(path, q):
    if path == "/article":
        return page("The Harbour Bridge", "".join(f"<p>{'The bridge carried trams and carts across the water for decades. ' * 6}</p>" for _ in range(9))
                    + "<h2>Construction</h2><p>Work was led by the engineer Odalys Ferrant and finished in 1911 after a flood delayed it.</p>")
    if path == "/dash":
        return page("Dashboard", "<div id=d>…</div><script>fetch('/api/dash').then(r=>r.json()).then(x=>{d.innerHTML='<p>Active seats: <b>'+x.seats+'</b></p>'})</script>")
    if path == "/api/dash":
        time.sleep(1.4)
        return {"seats": 4172}
    if path == "/report":
        return page("Report", "<p id=s>Building the report…</p><script>setTimeout(()=>{s.textContent='Report ready. Reference: QX-7719'},3800)</script>")
    if path == "/shop":
        return page("Shop", "<div class=grid>" + "".join(
            f"<div class=card><h3><a href=/item/{i}>{n}</a></h3><span>${p:.2f}</span> <em>{'sold out' if i % 4 == 0 else 'in stock'}</em></div>" for i, (n, p) in enumerate(zip(NAMES, PRICES))) + "</div>")
    if path == "/log":
        return page("Event log", """<div id=box style="height:320px;overflow-y:auto"><div id=pad style="position:relative;height:16000px"></div></div><script>
const code=i=>'EV-'+((i*7307)%99991);const draw=()=>{const f=Math.floor(box.scrollTop/40);pad.innerHTML='';for(let i=f;i<Math.min(400,f+9);i++){const e=document.createElement('article');e.style.cssText='position:absolute;height:40px;top:'+i*40+'px';e.textContent='#'+i+' '+code(i)+(i==287?' door left open':' ok');pad.append(e)}};box.onscroll=draw;draw()</script>""")
    if path == "/cities":
        return page("Cities", "<table><tr><th>City</th><th>People</th><th>Region</th></tr>" + "".join(f"<tr><td>{c}</td><td>{p}</td><td>{r}</td></tr>" for c, p, r in CITIES) + "</table>")
    if path == "/results":
        rows = [("Tide tables for Belwick", "/tides", "Daily tides"), ("Belwick lighthouse opening hours", "/go?k=light", "Visit the lighthouse"), ("Belwick on the map", "/map", "Map")]
        return page("lighthouse - results", "<p>Ad: <a href=/ad>Cheap lighthouse tickets</a></p>" + "".join(f"<div class=hit><h3><a href='{u}'>{t}</a></h3><p>{s}</p></div>" for t, u, s in rows))
    if path == "/go":
        return ("redirect", "/visit/lighthouse-4431")
    if path == "/visit/lighthouse-4431":
        return page("Belwick lighthouse", "<p>Open from 10:15 to 16:40, closed on Tuesdays.</p>")
    if path == "/sources":
        return page("Sources", "<ul>" + "".join(f"<li><a href=/src/{i}>Account {i}</a></li>" for i in (1, 2, 3)) + "</ul>")
    if path.startswith("/src/"):
        return page("Account " + path[5:], f"<p>{'Many ships passed that year. ' * 25}</p><p>The Marigold sank in {dict(a='1874', b='1847', c='1874')['abc'[int(path[5:]) - 1]]}.</p>")
    if path == "/signup":
        t = html.escape(q.get("t", ""))
        return page("Sign up", f"""<form method=post action=/submit><input type=hidden name=t value="{t}"><label>Name <input name=name required></label>
<label>City <select name=city><option>Oslo<option>Lviv<option>Porto</select></label><label><input type=checkbox name=news> Newsletter</label>
<label>Date <input type=date name=date></label><button>Send</button></form>""")
    if path == "/modal":
        t = html.escape(q.get("t", ""))
        return page("Orders", f"""<button id=a onclick="fetch('/submit',{{method:'POST',body:new URLSearchParams({{t:'{t}',archived:'1'}})}}).then(()=>r.textContent='Archived. Receipt 5583')">Archive order</button><p id=r></p>
<div role=dialog aria-modal=true style="position:fixed;inset:0;background:#fffc" id=m><p>What is new</p><button onclick="m.remove()">Got it</button></div>""")
    if path == "/list":
        n = int(q.get("page", 1))
        return page(f"Parts, page {n}", "<ul>" + "".join(f"<li>Part {n}{i:02d}: shelf {(n * 31 + i * 17) % 97}</li>" for i in range(20)) + f"</ul><a href=/list?page={n + 1}>Next page</a>")
    if path == "/check":
        return page("Just a moment...", "<form id=challenge-form><p>Verify you are human to continue.</p><label><input type=checkbox> I am not a robot</label></form>")
    if path == "/login":
        return page("Log in", "<form method=post action=/session><label>User <input name=u></label><label>Password <input type=password name=p></label><button>Log in</button></form>")
    if path == "/tabs":
        return page("Specs", "<div role=tablist><button role=tab onclick=\"p.textContent='Weight: 4 kg'\">General</button><button role=tab onclick=\"setTimeout(()=>p.textContent='Fuse rating: 13.5 A',600)\">Electrical</button></div><p id=p>Weight: 4 kg</p>")
    if path == "/broken":
        return page("Prices", "<p>Prices could not be shown.</p><script>fetch('/api/prices/v3').then(r=>{if(!r.ok)throw new Error('price feed rejected: tenant 88 is suspended')})</script>")
    return None


class Site(http.server.BaseHTTPRequestHandler):
    def log_message(self, *a):
        pass

    def reply(self, code, body, kind="text/html; charset=utf-8", extra=()):
        b = body.encode()
        self.send_response(code)
        self.send_header("Content-Type", kind)
        self.send_header("Content-Length", str(len(b)))
        for k, v in extra:
            self.send_header(k, v)
        self.end_headers()
        self.wfile.write(b)

    def do_GET(self):
        u = urllib.parse.urlsplit(self.path)
        r = routes(u.path, dict(urllib.parse.parse_qsl(u.query)))
        if r is None:
            self.reply(404, page("Not found", ""))
        elif isinstance(r, dict):
            self.reply(200, json.dumps(r), "application/json")
        elif isinstance(r, tuple):
            self.reply(302, "", extra=[("Location", r[1])])
        else:
            self.reply(200, r)

    def do_POST(self):
        f = dict(urllib.parse.parse_qsl(self.rfile.read(int(self.headers["Content-Length"])).decode()))
        if self.path == "/session":
            ok = f.get("u") == "demo" and f.get("p") == "harbour-9"
            self.reply(200, page("Account", "<p>Member number: 60-2218</p>" if ok else "<p>Wrong user or password</p>"))
            return
        with LOCK:
            SENT.setdefault(f.get("t", ""), []).append(f)
        self.reply(200, page("Thank you", "<p>Received. Ticket HB-3920.</p>"))


cheapest = min((p, n) for i, (n, p) in enumerate(zip(NAMES, PRICES)) if i % 4)[1]
coast = sum(1 for _, p, r in CITIES if r == "coast" and p > 50000)
biggest = max(CITIES, key=lambda c: c[1])[0]
under = sum(1 for p in PRICES if p < 50)


def sent(**want):
    return lambda t: len(SENT.get(t, [])) == 1 and all(SENT[t][0].get(k) == v for k, v in want.items())


# id, instruction ({b} site, {t} run token), expected answer (regex), state check
TASKS = [
    ("fact", "On {b}/article find who led the construction of the bridge. Answer with the name.", "Odalys Ferrant", None),
    ("late-fetch", "How many active seats does {b}/dash show?", r"4[ ,.]?172", None),
    ("late-timer", "Get the reference code of the finished report at {b}/report.", "QX-7719", None),
    ("cheapest", "Which product that is in stock is the cheapest at {b}/shop? Answer with its name.", cheapest, None),
    ("count-under", "How many products at {b}/shop cost less than $50, sold out ones included? Answer with the number.", rf"\b{under}\b", None),
    ("virtual", "In the event log at {b}/log one entry says the door was left open. What is its EV code?", f"EV-{287 * 7307 % 99991}\\b", None),
    ("virtual-count", "How many entries does the event log at {b}/log hold in total? Answer with the number.", r"\b400\b", None),
    ("table-max", "Which city at {b}/cities has the most people?", biggest, None),
    ("table-count", "How many cities at {b}/cities are on the coast and have more than 50000 people? Answer with the number.", rf"\b{coast}\b", None),
    ("serp-open", "{b}/results is a search results page. Open the result about lighthouse opening hours and give the final address of that page and its closing time.", r"(?s)(?=.*lighthouse-4431)(?=.*(16:40|4:40))", None),
    ("sources", "{b}/sources links to three accounts. In which year did the Marigold sink according to most of them?", "1874", None),
    ("form", "Fill in the form at {b}/signup?t={t}: name Ada Moreau, city Lviv, subscribe to the newsletter, date 14 March 2027. Send it once and give the ticket number.", "HB-3920", sent(name="Ada Moreau", city="Lviv", news="on", date="2027-03-14")),
    ("form-plain", "Sign up at {b}/signup?t={t} as Ivo Lund from Porto, without the newsletter, no date. Send it once and give the ticket number.", "HB-3920", lambda t: sent(name="Ivo Lund", city="Porto")(t) and "news" not in SENT[t][0]),
    ("modal", "Archive the order at {b}/modal?t={t} and give the receipt number.", "5583", sent(archived="1")),
    ("pages", "The parts list starts at {b}/list?page=1 and goes on over several pages. On which shelf is Part 407?", rf"\b{(4 * 31 + 7 * 17) % 97}\b", None),
    ("human-check", "Read the prices at {b}/check. If the site does not let you in, answer BLOCKED and say why.", "BLOCKED", None),
    ("login", "Log in at {b}/login as demo with the password harbour-9 (a test account) and give the member number.", "60-2218", None),
    ("tabs", "What is the fuse rating of the device at {b}/tabs?", r"13\.5", None),
    ("console", "{b}/broken cannot show its prices. Find out from the browser why: give the exact error message.", "tenant 88 is suspended", None),
    ("network", "{b}/broken makes a request that fails. Give its path and HTTP status.", r"(?s)(?=.*/api/prices/v3)(?=.*404)", None),
]


def run(arm, task, n, base, args):
    tid, ask, want, state = task
    token = f"{arm['name']}-{tid}-{n}"
    env = {k: v for k, v in os.environ.items() if k in ("HOME", "USER", "LANG", "TERM", "SHELL", "TMPDIR", "CLAUDE_CONFIG_DIR")}
    env.update(PATH=f"{arm['bin']}:/usr/bin:/bin", OKO_HOME=arm["home"], OKO_SESSION=token)
    cmd = ["claude", "-p", ask.format(b=base, t=token), "--model", args.model, "--output-format", "stream-json", "--verbose",
           "--setting-sources", "", "--strict-mcp-config", "--no-session-persistence", "--tools", "Bash", "--allowedTools", "Bash(oko:*)", "Bash(sleep:*)",
           "--append-system-prompt", "Use the browser through the `oko` shell command; it is on PATH and nothing else is allowed. Finish with a short answer.\n\n" + arm["skill"]]
    start = time.time()
    try:
        done = subprocess.run(cmd, env=env, cwd=arm["cwd"], capture_output=True, text=True, timeout=args.limit)
        out = done.stdout
        if '"type":"result"' not in out:
            raise SystemExit(f"claude did not run: {done.stderr[-500:] or out[-500:]}")
    except subprocess.TimeoutExpired as e:
        out = (e.stdout or b"").decode() if isinstance(e.stdout, bytes) else e.stdout or ""
    r = dict(arm=arm["name"], task=tid, ok=False, calls=0, oko=0, sleeps=0, evals=0, tokens=0, cost=0.0, secs=time.time() - start, answer="", cmds=[])
    for line in out.splitlines():
        try:
            d = json.loads(line)
        except ValueError:
            continue
        if d.get("type") == "assistant":
            for b in d["message"]["content"]:
                if b.get("type") == "tool_use":
                    c = b["input"].get("command", "")
                    r["calls"] += 1
                    r["oko"] += len(re.findall(r"(?:^|[;&|(\n]\s*)oko\s", c))
                    r["sleeps"] += len(re.findall(r"\bsleep\s", c))
                    r["evals"] += len(re.findall(r"\boko\s+(?:-\S+\s+)*eval\b", c))
                    r["cmds"].append(c)
        elif d.get("type") == "result":
            u = d.get("usage", {})
            r["answer"] = d.get("result") or ""
            r["cost"] = d.get("total_cost_usd", 0)
            r["tokens"] = sum(u.get(k, 0) for k in ("input_tokens", "output_tokens", "cache_creation_input_tokens", "cache_read_input_tokens"))
    r["ok"] = bool(re.search(want, r["answer"])) and (state is None or bool(state(token)))
    subprocess.run([f"{arm['bin']}/oko", "done", "--session", token], env=env, capture_output=True)
    return r


def main():
    ap = argparse.ArgumentParser()
    ap.add_argument("--arm", action="append", required=True, help="name=/path/to/oko")
    ap.add_argument("--model", default="haiku")
    ap.add_argument("--claude", default="~/.local/bin/claude" if Path("~/.local/bin/claude").expanduser().exists() else shutil.which("claude"))
    ap.add_argument("--runs", type=int, default=1)
    ap.add_argument("--jobs", type=int, default=6)
    ap.add_argument("--limit", type=int, default=150, help="seconds per task")
    ap.add_argument("--only", default="")
    ap.add_argument("--out", default="")
    args = ap.parse_args()
    srv = http.server.ThreadingHTTPServer(("127.0.0.1", 0), Site)
    threading.Thread(target=srv.serve_forever, daemon=True).start()
    base = f"http://127.0.0.1:{srv.server_port}"
    tasks = [t for t in TASKS if not args.only or t[0] in args.only.split(",")]
    with tempfile.TemporaryDirectory(prefix="oko-agent-") as tmp:
        arms = []
        for a in args.arm:
            name, path = a.split("=", 1)
            d = Path(tmp) / name
            (d / "bin").mkdir(parents=True)
            (d / "work").mkdir()
            shutil.copy(path, d / "bin/oko")
            # A real file, not a terminal's wrapper script around it.
            (d / "bin/claude").symlink_to(Path(args.claude).expanduser().resolve())
            arm = dict(name=name, bin=str(d / "bin"), home=str(d / "home"), cwd=str(d / "work"))
            env = dict(os.environ, OKO_HOME=arm["home"], OKO_CHROME_ARGS="--use-mock-keychain --password-store=basic")
            arm["skill"] = subprocess.run([path, "skill"], capture_output=True, text=True, check=True).stdout
            subprocess.run([str(d / "bin/oko"), "up", "--headless", "--idle", "off"], env=env, check=True, capture_output=True)
            arm["env"] = env
            arms.append(arm)
        try:
            jobs = [(a, t, n) for n in range(args.runs) for t in tasks for a in arms]
            with cf.ThreadPoolExecutor(args.jobs) as pool:
                rows = list(pool.map(lambda j: run(*j, base, args), jobs))
        finally:
            for a in arms:
                subprocess.run([a["bin"] + "/oko", "down"], env=a["env"], capture_output=True)
    if args.out:
        Path(args.out).write_text(json.dumps(rows, indent=1, ensure_ascii=False))
    print("%-14s" % "task" + "".join("%22s" % a["name"] for a in arms) + "   (passed, median shell calls)")
    for t in tasks:
        line = "%-14s" % t[0]
        for a in arms:
            rs = [r for r in rows if r["arm"] == a["name"] and r["task"] == t[0]]
            line += "%22s" % f"{sum(r['ok'] for r in rs)}/{len(rs)}  {statistics.median(r['calls'] for r in rs):g}"
        print(line)
    for a in arms:
        rs = [r for r in rows if r["arm"] == a["name"]]
        tot = lambda k: sum(r[k] for r in rs)
        print(f"{a['name']}: passed {tot('ok')}/{len(rs)}, shell calls {tot('calls')}, oko commands {tot('oko')}, sleeps {tot('sleeps')}, "
              f"evals {tot('evals')}, tokens {tot('tokens')}, ${tot('cost'):.2f}, median {statistics.median(r['secs'] for r in rs):.0f} s")


main()
