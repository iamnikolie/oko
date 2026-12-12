# Running the QA examples

Use `make build` from the repository root or unpack an archive. All examples
use disposable local state. The browser pilot never connects to an ERP.

| Command from the repository root | Result |
|---|---|
| `python3 examples/qa/demo.py --video` | One healthy, broken and repaired form, with GIFs and comparison |
| `python3 examples/qa/pilot.py --screens` | Three strict 20-case runs, three independent checks per clean run and a fourth run with two seeded faults |
| `python3 examples/qa/worker_smoke.py` | Two sessions in one project. Four cases form two groups by shared resources and prerequisites |
| `python3 examples/qa/export_smoke.py /path/to/node_modules` | Playwright using the supplied installation of `@playwright/test` and local Chrome |
| `sh examples/qa/archive_smoke.sh` | From source, assemble a local archive, install in a temporary Codex home, compare files and run the archived demo |
| `python3 bench/qa.py` | From source, measure 50, 200 and 1,000 short checks for each evidence mode |

The first two commands accept `--out NEW_DIRECTORY` and leave the reports
there. They print local paths. The loopback server stops when the example
finishes. Keep each run with its environment metadata for offline review.
Use `sh examples/qa/install.sh` to install only the Codex agent and skills
in `$CODEX_HOME` (default `~/.codex`). It replaces the four Oko-specific
files. Put the CLI on PATH separately.

## Pilot boundaries

`pilot.py` generates the reviewed case files from `cases()`. The build is
a digest of the local app and script. The schema, seed, profiles and window
are fixed. P01 checks readiness. P02–P08 cover discounts, invalid dates and
weekend rules. P09–P11 verify a sorted, filtered, empty or paged grid.
P12–P14 cover rejection, timecard persistence, project and budget. P15–P20
follow a request through ordering, receipt, invoice, duplicate rejection and
a simulated settlement. The fault switch changes only the preview and ledger.
P02 must fail at step 3 and P20 at step 5. A different failure keeps the
qualification open. The adapter separately reads committed state after each
clean execution. The viewer has a different UI and isolated browser storage.
This fixture does not establish server-side permissions or ERP correctness.

For a real candidate, copy [intake.yaml](intake.yaml) as an agent worksheet
outside `.qa/cases`. Verify the deployed revision, schema and seed. Supply
approved per-role sign-in or readiness cases as dependencies. Isolate
fixtures, disable real delivery, reconcile writes through an independent
read, and review requirements and expected faults before starting. The
[GitLab example](gitlab-ci.yml) publishes only the selected run's JUnit and
sanitized machine summaries. Keep it advisory while independent review or
role coverage is missing.

## Independent result contract

An application adapter runs in the product repository. Write one JSON file
per exact completed run using canonical strings that are safe to compare for
equality. Use one check per case and role, combining several values into an
agreed canonical projection when necessary.

```json
{
  "schema": 1,
  "run": "20261212-120000.000000000-demo",
  "build": "candidate-A",
  "environment": "schema1-seedA",
  "checks": [{
    "case": "P20", "role": "viewer",
    "time": "2026-12-12T12:05:00Z", "source_revision": "reader-1",
    "expected": "Settled/90.00/8", "actual": "Settled/90.00/8",
    "status": "PASS", "evidence_id": "receipt-7"
  }]
}
```

Run `oko qa decision RUN --external results.json`. With
`--require-external` every case and checked role needs a matching entry.
The reader rejects unknown fields, wrong runs, missing data, contradictory
verdicts, duplicates, stale timestamps, failures and files above 4 MiB.
The decision prints IDs and counts. Keep raw values in the private product
workspace. External-only checks remain separate and cannot satisfy a browser
case. The reader validates records and cannot vouch for the adapter itself.
`qualify` checks browser history. Enforce each required adapter decision
alongside it in CI. Neither command approves a deployment.

## Bounded concurrency

Start with one worker. Measure capacity on an authorized stand before raising
the limit. Provide a JSON array to `python3 examples/qa/workers.py groups.json
--workers 2 --stagger 0.5` in the product project, with `oko` on PATH and
both strict environment variables set. Each group declares every shared
account, fixture or write partition it touches. Keep keys non-sensitive.

```json
[
  {"cases":["ORDER-A"],"resources":["partition-A","buyer-A"]},
  {"cases":["ORDER-B"],"resources":["partition-B","buyer-B"]},
  {"cases":["BALANCE-A"],"resources":["partition-A"]}
]
```

Overlapping resources and transitive prerequisites collapse into a single
sequential run. The script starts at most four isolated sessions, checks each
explicit run ID against the saved plan and merges case attempts. Independent
groups need independent test data. Session isolation alone cannot isolate
shared application state. An interrupted or unsuccessful worker fails the
batch. Use a single complete run for release qualification.

## Native to Playwright support

| Supported in reviewed export | Native only or requires manual review |
|---|---|
| Open, reload, click, hover, fill, type, press, explicit wait, separate profile per role, setup and cleanup | Dependencies, inline outcome waits, transient refs, protected actions, capture, network controls, viewport, snapshot, layout check |
| Visible, hidden, enabled, disabled, checked, unchecked, value, count, case-sensitive text substring and URL substring | Exact text, cell, decimal, focus, ready, blur, performance, accessibility, visual and observer checks |

Provide exported parameters through `OKO_QA_PARAM_name`. Browser contexts
use the exported timeout as the default action and assertion timeout.
Native dispatch receipts, CDP timing and evidence are specific to Oko.
A Playwright pass is a separate observation. Export rejects unsupported
steps before writing a file. The smoke checks exercise role isolation,
value, text case, and the final cleanup after both a main and cleanup failure.
