"""Run explicitly partitioned groups of reviewed cases. Never rely on 'last'."""
import argparse
from concurrent.futures import ThreadPoolExecutor
import json
import os
from pathlib import Path
import subprocess
import sys
import time
import uuid


def components(groups):
    """Merge shared resources and transitive prerequisites into a single run."""
    batches = []
    for group in groups:
        keys = {("resource", v) for v in group["resources"]}
        keys.update(("case", v) for v in group["plan"])
        cases = list(group["cases"])
        keep = []
        for other, selected in batches:
            if other & keys:
                keys.update(other)
                cases = selected + cases
            else:
                keep.append((other, selected))
        batches = keep + [(keys, list(dict.fromkeys(cases)))]
    return [cases for _, cases in batches]


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("manifest", type=Path)
    parser.add_argument("--binary", default="oko")
    parser.add_argument("--workers", type=int, choices=range(1, 5), default=1)
    parser.add_argument("--stagger", type=float, default=0.5)
    options = parser.parse_args()
    groups = json.loads(options.manifest.read_text())
    if not isinstance(groups, list) or not groups or not 0 <= options.stagger <= 60:
        parser.error("Provide groups and a stagger of 0 to 60 seconds")
    session = "workers-" + uuid.uuid4().hex

    def cli(index, *args):
        env = dict(os.environ, OKO_SESSION=f"{session}-{index}")
        p = subprocess.run([options.binary, "qa", *args], env=env, text=True, stdout=subprocess.PIPE)
        if not p.stdout or (args[0] == "plan" and p.returncode):
            raise RuntimeError(f"Worker {index} did not return a result")
        return p.returncode, json.loads(p.stdout)

    def plan(selection):
        rows = cli("preview", "plan", *selection)[1]
        if not rows or any(row["unresolved"] for row in rows):
            raise ValueError("Missing cases or inputs")
        return [r["id"] for r in rows]

    for group in groups:
        for key in ("cases", "resources"):
            if not isinstance(group.get(key), list) or not group[key] or not all(
                    isinstance(v, str) and v and not v.startswith("-") for v in group[key]):
                parser.error("Each group needs nonempty cases and resources")
        group["plan"] = plan(group["cases"])

    jobs = [(ids, plan(ids)) for ids in components(groups)]

    def execute(index_job):
        i, (ids, expected) = index_job
        time.sleep((i % options.workers) * options.stagger)
        rc, result = cli(i, "run", "--strict", *ids)
        folder = Path(result["report"]).parent
        journal = json.loads((folder / "run.json").read_text())
        if (result["run"] != folder.name or journal["id"] != folder.name or not journal["finished"]
                or [c["id"] for c in journal["plan"]] != expected or result["cases"] != journal["cases"]
                or [c["id"] for c in journal["cases"]] != expected):
            raise RuntimeError("Run journal differs from selected group")
        return dict(run=result["run"], report=result["report"], build=journal["build"],
                    environment=journal["environment"], policy=journal["policy"],
                    passed=rc == 0 and result["status"] == journal["status"] == "PASS"
                    and all(c["status"] == "PASS" for c in journal["cases"]),
                    attempts=[dict(run=result["run"], case=c["id"], status=c["status"]) for c in result["cases"]])

    with ThreadPoolExecutor(max_workers=options.workers) as pool:
        results = list(pool.map(execute, enumerate(jobs)))
    ok = (all(r["passed"] for r in results)
          and len({r["run"] for r in results}) == len(results)
          and len({(r["build"], r["environment"], r["policy"]) for r in results}) == 1)
    print(json.dumps(dict(passed=ok, jobs=results), indent=2))
    sys.exit(0 if ok else 1)


if __name__ == "__main__":
    main()
