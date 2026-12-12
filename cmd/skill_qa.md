# oko qa — product QA reference

Use a dedicated test origin with disposable data. Keep the same working
tree and `OKO_SESSION` across the commands of one run. Each role gets a
fresh headless Chrome profile for the run, shared by that role's cases
and removed at finish. Application data on the server needs explicit cleanup.
Roles do not confer app permissions. Configure authorized test users separately.
The single-origin guard checks the active page and navigation targets. It is
not a network sandbox. External authentication flows and multi-tab scenarios
are outside this runner.

## Exploratory run

```sh
oko qa init --base-url http://localhost:3000 --roles owner,viewer
oko qa run start --name "Order review" --video
oko qa case start ORDER-1 --title "Prepare a valid order"
oko qa step "Open the order form"
oko open /actions.html
oko qa discover
oko snap
oko assert visible '#customer'
oko qa step "Review the order"
oko fill '#customer' Mira
oko click '#review' --wait-text 'Ready for Mira'
oko assert no-console-errors
oko qa case finish
oko qa run finish
oko qa case save ORDER-2 --from-run last --case ORDER-1
```

`init` creates `.qa` once. It accepts `--screenshots=false`. Run from that
directory or its project, or set `OKO_QA_DIR` to its absolute path.
`qa run status` shows the active journal. `qa role viewer` switches to a
separate browser. Open the relevant route for each new role. `qa discover`
records the current headings, routes, buttons and form structure.
`qa step` labels following commands. Supported exploratory commands include
`open`, `reload`, `snap`, `read`, `text`, `click`, `fill`, `type`, `press`, `hover`,
`scroll`, `wait`, `check`, `shot`, `console`, `net`, `perf` and `assert`. Use one
primary click, one tab and ordinary masked `shot`. Finish before using raw
script execution, batch, recording or unrelated commands in the same session.

A failed command fails its case. A case needs an assertion or inline wait
in the test phase to pass. Finishing a failed or incomplete run returns
nonzero and still writes reports. An interrupted step remains in `run.json`.
Inspect status and finish the interrupted run before retrying. Never infer
that a timed-out submission had no effect.

## Checks

```sh
oko assert visible '#name'         # also hidden, enabled, disabled, checked, unchecked
oko assert value '#name' Mira
oko assert count 'tbody tr' 3
oko assert text 'Order saved'      # current visible text, case-sensitive
oko assert url /orders
oko assert no-layout-issues
oko assert accessible-names        # heuristic for controls missing a name
oko assert load-under 2500         # navigation load event, milliseconds
oko assert response POST /orders 201
oko assert no-console-errors
oko qa baseline orders             # new, independently approved reference
oko assert visual orders 0.5       # maximum changed pixels as a percentage
```

`response` and `no-console-errors` read the preceding action in this
case and role. A matching status can coexist with other statuses on the
same route. Use an explicit completion signal and a reviewed observation
window when every response matters. Trace data records temporal overlap.
It cannot prove causality. Visual comparisons use masked viewport pixels
from `.qa/baselines/NAME.png`. A changed viewport fails the check. Layout,
name and load checks cover specific properties only.

## Exact product checks

```sh
oko assert exact-text '#subtotal' '123.40'
oko assert cell '#orders' Key O-1 Total '123.40'
oko assert money '#discount' '12.34' en-US 2 half-even
oko assert ready '#review'
oko assert focus-within 'dialog[open]'
oko assert blur-value '#name' Mira
```

Use CSS for these checks. Exact text compares trimmed visible inner text
within a unique rendered element. Cell requires a unique rendered row key,
unique column headers and equal row widths in a table or ARIA grid. Load
the intended page or scroll a virtualized row into the DOM before checking.
It cannot prove the contents of unseen pages. Money compares signed decimal
strings as scaled integers. Set `en-US` or `de-DE`, precision 0–12, and
`half-up` or `half-even`. Strip currency symbols in the product fixture.
`ready` waits for an enabled, unobstructed center and a stable rectangle
over two samples 100 ms apart. `blur-value` checks after focus leaves
the field. Move focus explicitly. No check repeats an input action.

## Reviewed YAML cases

`qa case save` produces a draft from replayable commands. Inspect input
placeholders, remaining transient refs, selectors, role, cleanup and expected
outcomes. Remove `draft: true` only after review. Explicit assertions should
come from requirements. Example `.qa/cases/order.yaml` follows.

```yaml
id: ORDER-1
title: Prepare a named order
feature: orders
priority: critical
tags: [smoke]
requirements: [ORD-1]
params: {customer: Mira}
setup:
  - {action: open, target: /actions.html, role: owner}
steps:
  - {action: fill, target: '#customer', value: '{{customer}}'}
  - {action: click, target: '#review', label: Prepare order}
  - {action: assert, args: [text, 'Ready for {{customer}}']}
cleanup:
  - {action: reload}
```

Steps support `name`, `role`, `action` and `destructive`. Roles continue until
changed. `open`, `click`, `hover` and `fill` use `target`. `fill` and `type` use
a string `value`. Optional `type` arguments are `[submit]`. `press` takes keys
in `args`. `wait` accepts a target and optional `args: [text, url, gone]`,
using empty strings for unused conditions. `reload`, `snap` and `check` take
no arguments. Use `assert` with the assertion and arguments as an array.
An input may use one of `wait_text`, `wait_url` and `wait_gone`. A missing
selector with a unique matching `label` produces a suggestion for review.
No automatic selector replacement. Set `destructive: true` on consequential
operations and supply `--allow-destructive` only with authorization. Label
matching is a secondary heuristic and cannot recognize every side effect.

Use `fixture: order` for a string map from `fixtures/order.yaml`. Values
resolve in order from fixture, `params`, `OKO_QA_PARAM_name`, then `--set name=value`.
`{{run_id}}` provides a run identifier. `preconditions` is a list of human
instructions. Put executable setup in `setup`. After the first failure,
dependent steps stop and all `cleanup` steps are attempted. Each command
has its own `--timeout` budget. Suites are YAML with `cases: [ORDER-1]`
or `tags: [smoke]`. The regression suite selects all reviewed cases.

## Dependencies, data and strict replay

Use `depends_on: [READY-owner, READY-viewer]` to reference reviewed case
IDs. Each prerequisite runs once before its dependents, including in
filtered and failed-only selections. Reusable readiness cases should open
the authorized app and assert deployment, seed and role before any write.
A failure blocks dependent cases. Independent cases continue. Each started
case attempts all cleanup steps. Verify a cleanup receipt with an assertion
and use `{{run_id}}-{{case_id}}` for per-attempt fixture IDs.

```yaml
id: GRID
title: Verify the selected order
examples:
  first: {key: O-1, total: '123.40'}
  second: {key: O-2, total: '0.005'}
steps:
  - {action: open, target: /qa-controls.html}
  - {action: viewport, target: 390x844}
  - {action: assert, args: [cell, '#orders', Key, '{{key}}', Total, '{{total}}']}
  - {action: capture, target: 'tbody tr:first-child td:first-child', args: [ref, text]}
  - {action: fill, target: '#ref', value: '{{ref}}'}
  - {action: assert, args: [value, '#ref', 'O-1']}
  - {action: click, target: '#clean', wait_text: Finished}
  - {action: assert, args: [case-no-console-errors]}
  - {action: assert, args: [no-5xx]}
```

This expands to `GRID-first` and `GRID-second`. Capture accepts `text`,
`value`, `checked` or an English-format `decimal`. Outputs stay in case
memory. They can supply a fill or type value or the final expectation of
value, blur-value, exact-text or cell. Always include an independent oracle.
Viewport takes dimensions from 240 to 4096. Use `network` with `target:
offline` and restore `online` in cleanup. A deliberately broken transport
belongs in a separate control suite when strict checks require clean traffic.

Reviewed case checks include `[request-count, POST, /orders, '1']`,
`[all-responses, POST, /orders, '201']`, `[no-5xx]`, `[no-network-errors]`,
`[case-no-console-errors]` and `[clean-trace]`. The role observer begins
before its first action. Trigger the operation and wait for its business
completion before checking. Oko drains at least 100 ms and waits for pending
traffic within the command deadline. A lost observer, changed tab, pending
request or truncated window fails verification. Limits are 4,096 requests
and 512 console errors. Observation includes documents, fetch and XHR.
Redirects on the same Chrome request ID count once at the final path.
Separate retries count separately. Match exact same-origin paths without
query strings. All-responses requires one or more completed matches, all
with the specified status. Check expected validation errors explicitly.
Clean-trace checks console, 5xx and transport failures. Strict mode adds a
final clean-trace for each role after cleanup. Independent exploratory
commands cannot attest to the intervening interval.

## Coverage, regression and artifacts

Example `.qa/product-map.yaml` follows. Keep acceptance criteria under
`.qa/requirements/` and reference their IDs from both map and cases.

```yaml
features:
  - id: orders
    title: Orders
    requirements: [ORD-1, ORD-2]
    paths: [src/orders/, tests/orders/]
    roles: [owner, viewer]
```

```sh
oko qa plan --suite smoke
oko qa run ORDER-1 --set customer=Robin
oko qa run --tag critical
oko qa run --suite regression
oko qa run --failed
oko qa plan --changed main
oko qa run --changed mr
oko qa coverage last
oko qa compare last previous
oko qa report last --html         # also --markdown and --junit
oko qa bugs last --format gitlab  # or fibery, local draft data only
oko qa export ORDER-1 --to playwright -o order.spec.js
```

`--changed` uses Git BASE...HEAD and project-relative path prefixes plus
smoke cases. Unmapped paths select all cases. `mr` reads
`CI_MERGE_REQUEST_DIFF_BASE_SHA`. `coverage` with no run uses the latest
project run and requires it to be finished on the configured origin. It reports declared
requirements without cases separately from those without passing results.
`last` and `previous` refer to project history across sessions. Use exact
run IDs for concurrent work.

Reports, events, screenshots, per-step GIF clips with `--video`, and failure
drafts live under `.qa/runs/ID/`. Keep this directory private. The journal
replaces entered values with parameters, strips URL queries from trace data
and fingerprints console errors. Fields and embedded documents are masked
in captured images. Add CSS selectors to `mask` in config for other regions.
Page text, labels, URLs, assertion strings, live command output and images
can still contain personal information. Use synthetic data. Review before
sharing. Playwright export accepts a subset of reviewed actions and checks,
requires `OKO_QA_PARAM_name` variables and rejects unsupported steps.

## Review one exact candidate

```sh
export OKO_QA_BUILD=candidate-A OKO_QA_ENVIRONMENT=schema1-seedA
oko qa plan --suite regression
oko qa run --strict --suite regression
# Copy the exact run ID from the JSON result into RUN.
oko qa decision "$RUN"
oko qa triage "$RUN"
oko qa report "$RUN" --portable
oko qa bugs "$RUN" --all
oko qa retention --days 14
oko qa run --failed --from-run "$RUN" --strict
```

`qa plan` and `qa run --dry-run` validate selected cases without starting
Chrome. Supply `--set` for non-sensitive values. Review unresolved parameter
names. Keep the environment revision aligned with schema, assets, seed,
role setup and any private data changes. Build defaults to `CI_COMMIT_SHA`.
Strict runs require both revisions. A frozen plan names every selected case
and checked role. Changes to requirements, baselines, fixtures, role order
and case definitions invalidate previous results. Legacy journals remain
readable. Their absent revisions cannot verify current requirements.

Run IDs identify attempts. Use `--from-run ID` for an explicit comparison.
An unchanged same-build retry that passes after a failure is `retry_pass`.
A changed test or different failure gets a separate classification.
An interrupted reviewed run supports `qa run status` and `qa run finish`.
Check committed state independently before starting another write. Failed-only
replay refuses a source with uncertain dispatch. Preserve the journal.

`decision` returns JSON and exits nonzero for stale or incomplete evidence,
missing critical cases, blocked work, failure, instability or unverified
requirements. Use `--external FILE` and optionally `--require-external` for
independent results. `qa qualify FIRST SECOND THIRD --fault-run CONTROL
--expect-fault P02@3,P20@5` verifies three consecutive clean strict runs plus
specified failing assertions on one frozen plan and build. Count setup steps
when numbering assertions. A successful qualification is local evidence
for human review. Keep CI advisory until actual role and product checks pass.

`triage` keeps all failures, including cleanup. `bugs` defaults to repeated
test-phase expectation failures from linked same-build attempts. Treat them
as leads for human review. `--all` and explicit GitLab or Fibery formats
include every failure. `report ID --portable` produces a single offline
HTML file, capped at 16 MiB, after checking artifact digests. Inspect it
locally before sharing. `retention` only previews expired run directories.
