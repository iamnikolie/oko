# Local workflow benchmark

Run from the repository root with Chrome and Python 3.9 or later.

```sh
make build
python3 -m venv /tmp/oko-bench-env
/tmp/oko-bench-env/bin/python -m pip install tiktoken==0.11.0
/tmp/oko-bench-env/bin/python bench/workflows.py --runs 20
```

The first tokenizer load may fetch the vocabulary. The measured pages run
on loopback in headless Chrome with a temporary profile. Each case has one
warmup. Timing includes starting the CLI, attaching, executing and reading
stdout. It excludes Chrome startup, fixture setup and tokenization. The
script alternates the order of the two wait cases. Each checks three visible
controls four times. Snapshots read the same 400 buttons. One label changes
before each comparison. Tokens count stdout only, using `o200k_base`.

## Local results

Darwin arm64, Chrome 160, Go 1.27.5, local build based on `b4d9210`.
Twenty timed samples per case after the test suites finished. The p95 is
the nineteenth ordered observation.

| Case | Median ms | p95 ms | Median tokens |
|---|---:|---:|---:|
| 12 individual JSON waits | 151.1 | 211.4 | 108 |
| 12 waits in one batch | 29.7 | 57.7 | 66 |
| Full snapshot of 400 buttons | 15.9 | 20.2 | 3,636 |
| Snapshot diff, one changed button | 17.3 | 21.4 | 11 |
| Snapshot diff, unchanged | 16.9 | 20.0 | 3 |
| Snapshot with `--max 40` | 14.2 | 15.1 | 427 |

Batch reduced median elapsed time by about 5.1× for immediately satisfied
waits. On forms, the time spent waiting for input and page updates still
applies to each step. Snapshot diffs reduced output volume while taking
slightly longer than full snapshots. Both scan the live page. Network,
rendering and machine load can dominate these local timings.

## QA journal

Run `python3 bench/qa.py` after `make build`. Use `--sizes 50 200` or
`--modes off screens clips` for a subset. The fixture opens a loopback
page once and executes one visible-element assertion per case. Durations
include Chrome startup, teardown, checkpoints and report generation. Step
percentiles exclude the initial navigation. Bytes include the run journal,
attempt log, events, HTML, Markdown, JUnit and local evidence.

Local macOS sample on 12 December 2026 with other verification jobs running.
One observation per combination. Treat these numbers as a capacity sample.

| Cases | Capture | Seconds | Median step ms | p95 ms | Bytes |
|---:|---|---:|---:|---:|---:|
| 50 | Off | 4.81 | 65 | 70 | 118890 |
| 50 | Screens | 8.00 | 123 | 145 | 1910539 |
| 50 | Clips | 7.93 | 123.5 | 136 | 2434182 |
| 200 | Off | 16.98 | 67 | 74 | 455281 |
| 200 | Screens | 28.47 | 123 | 148 | 7562207 |
| 200 | Clips | 28.75 | 123 | 144 | 9620654 |
| 1000 | Off | 84.03 | 69 | 86 | 2306399 |
| 1000 | Screens | 139.94 | 123 | 145 | 38067388 |
| 1000 | Clips | 182.75 | 151 | 254 | 48441523 |

The previous local binary took 5.25 s and 18.20 s without capture for 50
and 200 cases, with smaller journals (90534 and 343812 bytes). Both formats
were measured against the same page. This sample does not isolate a causal
speedup. The resource high water mark for completed child processes reached
328880 KiB. This is cumulative across samples and includes browser work.
Use a fresh invocation for per-mode measurements. Strict observation has a
separate cost, including at least 100 ms settling per window check.

Automated runs checkpoint the frozen plan before dispatch and a complete
journal on finish. A synced attempt log, completed event log and one atomic
pending event support recovery in between. `TestQAInterrupt` kills the CLI
after a real loopback POST. The three-case journal recovered in 13 ms on one
macOS run and 5 ms in a Linux container, with exactly one POST. Re-run
`go test -v ./e2e -run '^TestQAInterrupt$' -count=1` to measure locally.

## Agent tasks

`bench/agent.py` gives a small model 20 browser tasks on a local site (facts,
late data, virtualized lists, tables, forms, a results page, a human check) and
checks the answer and what the server received. It compares oko binaries, each
with its own `oko skill` text. It needs a logged-in `claude` and spends usage.

```sh
CLAUDE_CONFIG_DIR=~/.claude-bench python3 bench/agent.py --arm old=/tmp/oko-old --arm new=./oko --runs 3
```

30 December 2026, Haiku 5.5, three runs per task, `607dd56` against the version
with `search`, `extract`, `--wait` and the notes in `read`:

| | Before | After |
|---|---:|---:|
| Passed | 58/60 | 60/60 |
| Shell calls | 159 | 142 |
| `sleep` | 8 | 0 |
| `eval` | 9 | 3 |
| Tokens, million | 4.29 | 4.24 |

The tasks were also used to find what to fix, so read this as "nothing got
worse and the known misses are gone", not as a measured gain on new tasks. The
first round, before the notes in `read`, was 37/40 against 37/40.

## Quick reading of addresses

`bench/read.py` measures what `oko read <url>...` loses against reading the
same pages in tabs. The address lists and recorded texts live in
`~/.oko/bench`, never here: they show what their owner reads.

```sh
python3 bench/read.py mine --refresh   # once: record every page read in a tab
python3 bench/read.py mine             # after a change: compare the quick way
```

On 485 addresses agents had really opened (2026-12-30): 332 could be read, 280
of them without a tab. Of 268 downloads that could be compared, 9 lacked more
than 20% of the words a tab showed, mostly comments, tables of live data and
cookie texts. The pages in `e2e/testdata/read-*.html` are invented copies of
the shapes that went wrong on the way.
