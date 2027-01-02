# oko

Browser CLI for coding agents. `oko` drives a dedicated Chrome over the
DevTools Protocol: each invocation attaches, runs its steps, prints a compact
result and exits, so there is no extension or long-lived MCP connection to
lose. The browser keeps running between commands and keeps its logins.

```sh
oko open localhost:5173
oko read                 # the page's substance as markdown (no nav, no buttons)
oko snap                 # [e7] textbox "Email"  [e12] button "Save" …
oko fill e7 me@example.com
oko click e12 --snap
oko console --errors
oko net --failed
oko shot                 # prints a PNG path (--diff before.png for pixel diff + changed regions)
oko shot localhost:5173 localhost:5173/settings --widths 1440,390   # many pages, logged in, no window on screen
oko check                # layout audit: horizontal overflow, broken images, occluded controls, clipped dialogs
oko mock '/api/*' --status 500 --body '{"error":"boom"}'   # CDP Fetch fault injection (dedicated profiles, this session's tabs)
oko record start / stop -o demo.gif
oko perf                 # Web Vitals; perf trace | heap | lighthouse
```

After every action oko prints signals (messages, invalid fields, loading) and
what changed (`+`/`-`/`~`), so the agent rarely needs another snapshot.
Cross-origin iframes get refs like `f1e3`. `trim` and `revive` handle long
feeds and crashed tabs; `--human` gives curved mouse paths and wheel scrolling.
`oko up --proxy http://user:pass@host:port` routes a profile through an
authenticated proxy (http, https, socks5) via a local relay. A browser
nobody drives for 10 minutes closes itself (`oko up --idle 4h|off` per
profile, `$OKO_IDLE` for every profile without its own limit); the next
command starts it again with the same logins. A browser whose closer died is
picked up by the next oko command on any profile. `oko done` ends a caller's
session at once: its tabs close, and the browser too when no other session
uses it; `oko hook install` runs it from Claude Code's SessionEnd hook. A
browser that does not come up within 20 s is stopped again, and `oko down`
also stops one that never answered.

**Point instead of describe.** In the oko window press Alt+P and click
elements (with an optional note); the agent gets each one as a snapshot ref,
component and source file (React/Vue/Svelte dev builds), CSS path, box and
styles, a crop and your note. `oko pick` asks you to point and waits; `oko
picks` reads what you picked. See [Picks in Claude Code and Codex](#picks-in-claude-code-and-codex)
to have picks arrive with your next message by themselves.

`oko skill` prints the full agent reference (also installed as a Claude Code /
Codex skill).

## Verified input and action results

`fill` checks the original field after the page settles. Unsupported,
read-only and disabled controls fail. A normalized value is reported.
`type --into` checks focus before typing and before sending Enter. A mouse
click checks the destination again after hover handlers run.

```sh
oko type "London" --into '#city' --submit --wait-text 'Results' --timeout 5s
oko press Enter --trace --wait-url /done --json
oko click '#save' --wait-gone '#editor' --snap --json
```

`click`, `type --submit` and a single `press Enter` share one time budget
and accept `--trace` plus one of `--wait-text`, `--wait-gone` or `--wait-url`.
For keyboard submissions, observation starts immediately before Enter. On
timeout check `dispatch` before deciding what to do next. A sent or uncertain
submission may already have taken effect. For `type --submit`, `input` tracks
typing separately from Enter. A standalone `wait` accepts combined conditions
and requires all of them to hold. An invalid CSS selector is an error.

With `--json`, actions and waits return one object even on runtime failure.
`--snap` nests the snapshot inside the action result. `snap` includes frame
metadata and uses one `--max` across the top page and its frames. A scan that
reaches the document traversal limit reports `incomplete: true`. Narrow the
scope with `--in` or `--viewport` before concluding a control is absent.

Pass `next_offset` to `snap --offset N` to continue across frames or past
5,000 items. Offsets follow live document order. Restart if the page changed.
`snap --diff` compares the same slice against the previous explicit `snap`
in the current session and document. Intermediate actions leave it intact.
A missing baseline returns the full slice with `baseline: true`. Otherwise
`changes` lists additions, updates and removals.

## Agent-driven product QA

`oko qa` records exploratory sessions, runs reviewed YAML cases, compares
runs and generates interactive HTML, Markdown and JUnit reports. Use
`make qa-agent` to install the Codex agent and skills in `~/.codex`. The CLI
and CI runner work independently of the agent.

```sh
make build
python3 examples/qa/demo.py --video
```

The demo uses loopback, disposable profiles and the local order form. It
runs a [smoke case](examples/qa/order.yaml), changes the app to return a
wrong result and reruns the failing case after repair. It prints paths
to all three reports. Open `report.html` beside its evidence directory.

For a real test environment see the [QA workflow and YAML schema](cmd/skill_qa.md),
[product map](examples/qa/product-map.yaml), [GitLab CI job](examples/qa/gitlab-ci.yml)
and [agent instructions](agents/qa-engineer/SKILL.md). Failure exports
produce local drafts for GitLab and Fibery. Review attachments and destination
before publication. Keep browser evidence private and use synthetic data.

### Strict regression and release evidence

```sh
export OKO_QA_BUILD=candidate-A OKO_QA_ENVIRONMENT=schema1-seedA
oko qa plan --suite regression
oko qa run --strict --suite regression
# Use the exact run ID returned above.
oko qa decision "$RUN"
oko qa triage "$RUN"
oko qa report "$RUN" --portable
```

Reviewed cases support prerequisite graphs, input examples, captured values,
two-profile checks, exact table cells, decimal rounding, controlled network
and viewport changes. Strict replay watches each role through cleanup. A
failed prerequisite blocks its dependents. Partial observations, unverified
requirements and missing evidence keep a candidate open for review. A
failed-only retry can pin its source with `--from-run ID`. The portable HTML
contains masked evidence and should be inspected before sharing.

Run `python3 examples/qa/pilot.py --screens` to exercise 20 synthetic cases
three times and verify two seeded failures on a fourth pass. The
[example guide](examples/qa/README.md) covers independent results, bounded
workers, Playwright and release archives.
[QA measurements](bench/README.md#qa-journal) cover up to 1,000 cases.

## Batch and replay

Use dedicated Chrome for sequences. The following commands assume the
order form in [actions.html](e2e/testdata/actions.html) is open over HTTP.

```sh
oko batch - <<'JSON'
[
  {"action":"fill","target":"#customer","value":"Mira"},
  {"action":"click","target":"#review","wait_text":"Ready for Mira"},
  {"action":"snap","max":10}
]
JSON

oko record start --actions
oko fill '#customer' Mira
oko click '#review'
oko record stop -o actions.json --expect 'Ready for'
# Inspect the steps, labels and paths before replaying.
oko replay actions.json --set customer=Robin
oko export actions.json --to playwright -o order.spec.js
```

`batch FILE` also accepts `type`, `press` and `wait` steps. One connection
and one timeout cover the sequence. `replay` uses the recorded selectors
and replaces field values with supplied parameters. Add expectations for
visible outcomes. Both commands return one JSON report with `passed` and
`results`. A failed step stops execution, reports its one-based `failed_step`
and leaves prior effects in place. Check `dispatch` before any retry.

See [the CLI reference](cmd/skill.md#batch) for the complete input format,
recovery and replay rules. [Local measurements](bench/README.md) include
latency and output token counts.

## The desk: what needs a person

oko never passes a human check. It writes the check down and lets the agent go
on elsewhere. `oko desk` opens one local page with everything that waits for
you: checks oko met, and sign-ins or choices agents asked for with
`oko desk ask`. Open shows the page in the oko window; once a check is passed,
oko sees it and takes the line away. "Never use this site" keeps `open`,
`read` and `search` off it until you allow it again. An agent that cannot go on
without you runs `oko desk wait`, which sends one notification.

The page is served on 127.0.0.1 only to the browser `oko desk` opened, and
stops half an hour after the last look. Its list is in `~/.oko/desk`.

## Your own Chrome (extension)

Since Chrome 136 the everyday Chrome profile cannot be started with a debugging
port. The oko extension (MV3, in [`extension/`](extension/), embedded in the
binary) closes that gap: you hand a tab over in its popup, and `oko -p mine …`
drives that tab through a bridge on 127.0.0.1 — the same commands, your logins.
oko only ever sees tabs you handed over, and each stays on the site it was
handed over on: oko cannot send it to another site, and lets go of it when the
page goes to one (hand it over again there); a command that names such a tab,
and `oko ext status`, say why it was let go. Frames of other sites inside it
(an embedded widget, or one a command adds) are listed but not driven, and
input goes only to the page itself: such a tab takes no raw input from oko;
`click`, `hover`, `type`, `fill` and `press` name an element, and the
extension sends the input itself, refusing an element inside any frame (of
the same site too), a click point over a frame, and keys while a frame holds
focus. Screenshots still show the frames' pixels. Within that site oko has what the
page has — its DOM, script-readable cookies and storage, requests made as you —
so hand over only sites you would let an agent use. Opening its own tabs is an
opt-in, and lets oko open any site in that Chrome profile.
Pairing is a one-time code (`oko ext pair`); after that the extension, the
bridge and oko commands authenticate each other on every connection without
sending a secret, and only page-level CDP methods reach a tab. Cookie and
Authorization headers are taken out of the network events oko receives. The toolbar eye
shows the link: open = connected, filled orange = this tab is oko's, closed =
off, half-lidded red = the link failed a security check (oko then lets go of
every tab).

The extension is not in the Web Store: it is inside the oko binary.

```sh
oko ext pair     # writes ~/.oko/extension/unpacked, prints a one-time code
# chrome://extensions → Developer mode → Load unpacked → that folder
# oko eye → type the code → Pair; then on a tab: "Give this tab to oko"
oko -p mine snap
```

Several Chrome profiles at once: pair each under its own name
(`oko ext pair -p lg` in the other one), then `-p lg` drives that one.
The extension updates itself when oko does.

Install, update, build and rollback: [extension/INSTALL.md](extension/INSTALL.md).

## Tests

```sh
make e2e                 # real binary vs headless Chrome and fixture pages (~20 s)
```

The extension case loads the unpacked extension into a throwaway Chrome through
CDP `Extensions.loadUnpacked` (`$OKO_EXT_CHROME` picks another browser).

## Install

**Homebrew:**

```sh
brew trust iamnikolie/tap   # Homebrew 6 refuses untrusted third-party taps
brew tap iamnikolie/tap
brew install iamnikolie/tap/oko
```

**Prebuilt binary** from [Releases](https://github.com/iamnikolie/oko/releases)
(macOS and Linux, amd64/arm64), or **from source**:

```sh
go install github.com/iamnikolie/oko@latest
# or, in a checkout:
make install             # builds and links ~/.local/bin/oko
```

**Agent skill:** `oko skill` prints a ready `SKILL.md`:

```sh
mkdir -p ~/.claude/skills/oko && oko skill > ~/.claude/skills/oko/SKILL.md
mkdir -p ~/.codex/skills/oko && oko skill > ~/.codex/skills/oko/SKILL.md
mkdir -p ~/.gemini/config/skills/oko && oko skill > ~/.gemini/config/skills/oko/SKILL.md
```

macOS and Linux. Needs Google Chrome (or Chromium; set `OKO_CHROME` to the binary).
On macOS, Chrome Beta is picked over Chrome when installed, so oko's windows get
their own Dock icon (`brew install --cask google-chrome@beta`). Once a profile has
run on Beta, keep it on Beta: stable Chrome refuses a profile a newer version wrote.
`OKO_CHROME_ARGS` adds launch flags; the tests pass `--use-mock-keychain
--password-store=basic` so their throwaway Chrome never asks the keychain. State lives
in `~/.oko` (`OKO_HOME` to move it): one Chrome user-data dir per profile,
screenshots in `~/.oko/shots`.

An agent session keeps at most 3 windows on your screen, whatever `--session`
names it uses (`OKO_MAX_WINDOWS` to change, `0` for no limit). `oko shot <url>...`
opens none: it copies the profile's logins (cookies, localStorage, IndexedDB, and
sessionStorage of open tabs) to a headless Chrome under `~/.oko/camera`, and
deletes the copy when it is done.

## Picks in Claude Code, Codex and Antigravity

`oko picks --hook` is a `UserPromptSubmit` (Claude Code / Codex) or `PreInvocation`
(Antigravity) hook: each time you send a message,
the agent runs it, and whatever you picked in the browser since your last
message is added to that message's context (picks made in a tab another agent
session works in go to that session). With nothing picked it prints nothing
(or `{}` for Antigravity) and returns in ~15 ms; it only reads files under `~/.oko`, never starts Chrome,
and never fails your prompt.

Install it with one command:

```sh
oko hook install            # every agent found: Claude Code, Codex and/or Antigravity, user-wide
oko hook install --project  # this repo only: .claude/settings.json, .codex/hooks.json, .agents/hooks.json
oko hook status | uninstall # --agent claude|codex|antigravity|all, --file <path>, --dry-run
```

It edits `$CLAUDE_CONFIG_DIR/settings.json` (default `~/.claude/settings.json`),
`$CODEX_HOME/hooks.json` (default `~/.codex/hooks.json`) and
`$GEMINI_CONFIG_DIR/hooks.json` (default `~/.gemini/config/hooks.json`), keeps every other
setting and hook, saves the previous file as `<file>.oko.bak`, and changes
nothing when the hook is already there. Codex runs a new hook only after you
trust it: open `/hooks` in Codex once.

By hand, the entry is the same for both agents (Claude Code `settings.json`,
Codex `hooks.json`; Codex also accepts the TOML form in `config.toml`):

```json
{
  "hooks": {
    "UserPromptSubmit": [
      { "hooks": [ { "type": "command", "command": "oko picks --hook", "timeout": 5 } ] }
    ]
  }
}
```

By hand, use the absolute path (`which oko`) if `oko` is not on the `PATH` the
agent starts with (`oko hook install` writes it). Check it: open `/hooks` (both agents list hooks there), press
Alt+P in the oko window, click something, and send any message; the agent's
context now holds an `<oko-picks>` block. Picks reach the session that works in
the tab: oko keys sessions by `$CURSOR_CONVERSATION_ID`, `$CLAUDE_CODE_SESSION_ID` or `$CODEX_THREAD_ID`,
which match the `session_id` the hook receives.

Without the hook (other agents, or by choice) the agent reads picks with `oko
picks`, waits for them with `oko picks --wait`, or asks you with `oko pick`.

The picker itself starts with the browser. `oko watch off` turns it off for a
profile, `oko watch on` back on.

## Design

- Own profile per `--profile`, launched with a random debugging port bound to
  127.0.0.1. oko finds it through the profile's `DevToolsActivePort` file and
  checks it, so it never attaches to some other Chrome.
- Current tab is per caller session (`--session` / `$OKO_SESSION`, else
  `$CURSOR_CONVERSATION_ID`, `$ANTIGRAVITY_CONVERSATION_ID`, `$CLAUDE_CODE_SESSION_ID` or `$CODEX_THREAD_ID`, else a shared `default`), stored in
  `profiles/<name>/sessions/`. Agents sharing a profile get their own tabs;
  navigating or closing another session's tab needs `--force`. A tab that moved
  to another origin since the session last looked blocks input, `eval` and
  `upload` until the session reads it again (or passes `--force`).
- Snapshots are built in the page: interactive elements get refs (`e12`) kept
  in a page-side map, stable across snapshots while the element lives.
- Console history comes from Chrome's own replay on `Runtime.enable`, so
  errors logged before oko attached are visible.
- A proxied profile points Chrome at a local relay (`oko _proxy`, exits with
  Chrome) because Chrome takes no proxy credentials on its command line. The
  upstream URL, password included, sits in the profile's `state.json` (0600).
- The element picker runs from a background `oko _watch` per profile (exits
  with Chrome). It lives in an isolated world of every tab, so the page sees
  neither its overlay state nor the binding it reports through, and a page
  cannot forge picks. The watcher avoids `Runtime.enable` (a common bot-check
  signal) and reinstalls the binding for each new document instead. Picks are
  stored in `profiles/<name>/picks/`.
- oko signals only processes it started itself. At start it records the
  pid, the start time and the executable as the kernel reports them (macOS
  sysctl + proc_pidpath, Linux /proc) and the oko home; before any signal
  it checks them again. A reused pid, a look-alike process or another
  home's helper never matches. A browser oko cannot prove is asked to close
  over its own DevTools port instead.
- Commands hold a shared lock on the profile while they run; the idle
  closer closes the browser only when it can take that lock alone.
- JS dialogs are answered during every command (they would otherwise freeze
  the tab) and reported: accepted by default, dismissed on an extension
  profile (your own Chrome) unless `--dialog accept` / `$OKO_DIALOG` says so.

`oko upload` reads only files under the current directory or a directory in
`$OKO_UPLOAD_ROOTS` (a path list), after resolving symlinks; the current
directory counts only below your home directory (not in `~`, `/` or above).
It never reads from `~/.ssh`, `~/.aws`, `~/.azure`, `~/.gnupg`, `~/.oko`,
`~/.claude*`, `~/.codex`, `~/.gemini`, `~/.config`, `~/.netrc`, `~/.docker`, `~/.kube`,
`~/.git-credentials`, `~/.npmrc`, `~/.pypirc`, `~/.pgpass`, `~/.my.cnf`,
`~/.password-store`, `~/Library` or `~/*_history`.

Security: anything local can drive a Chrome with an open debugging port. Keep
banking and primary accounts out of oko profiles.

## License

MIT
