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
