"""Write Playwright test lists for local shards using previous local timings."""

import json
from pathlib import Path
from statistics import median
import subprocess
import sys


def cases(suites, parents=()):
    for suite in suites:
        titles = (*parents, suite["title"])
        for spec in suite.get("specs", ()):
            identity = (spec["file"], *titles[1:], spec["title"])
            for test in spec["tests"]:
                yield (test["projectName"], identity), test
        yield from cases(suite.get("suites", ()), titles)


def previous_timings(validation):
    reports = sorted(validation.glob("local.*/**/results.json"),
                     key=lambda report: report.stat().st_mtime, reverse=True)
    timings = {}
    for report in reports:
        try:
            data = json.loads(report.read_text(encoding="utf-8"))
        except (OSError, ValueError):
            continue
        if "stats" not in data or data["stats"]["unexpected"] or data["stats"]["flaky"]:
            continue
        for identity, test in cases(data["suites"]):
            for result in test.get("results", ()):
                if result["status"] in ("passed", "skipped"):
                    timings.setdefault(identity, result["duration"])
                    break
    return timings


def shard_lists(inventory, timings, count):
    identities = [identity for identity, _ in cases(inventory["suites"])]
    known = set(identities)
    delimiter = " › "
    if (len(known) != len(identities)
            or any(any(part != part.strip() or "›" in part or "\n" in part or "\r" in part for part in identity)
                   or any((project, identity[:length]) in known for length in range(2, len(identity)))
                   for project, identity in identities)):
        # The CLI treats a title prefix as a selector. Use native sharding
        # when a test list cannot unambiguously address every test.
        return {}

    result = {}
    for project in sorted({project for project, _ in known}):
        paths = [identity for engine, identity in known if engine == project]
        measured = [timings[(project, path)] for path in paths if timings.get((project, path), 0) > 0]
        if not measured or len(paths) < count:
            return {}
        estimate = median(measured)
        shards = [[] for _ in range(count)]
        totals = [0] * count
        weighted = sorted(((timings.get((project, path), estimate), path) for path in paths), reverse=True)
        for weight, path in weighted:
            index = min(range(count), key=lambda i: (totals[i], len(shards[i]), i))
            shards[index].append(delimiter.join((f"[{project}]", *path)))
            totals[index] += weight
        for index, shard in enumerate(shards, 1):
            result[f"{project}-{index}.list"] = "\n".join(shard) + "\n"
    return result


def main():
    output, count = Path(sys.argv[1]), int(sys.argv[2])
    timing = previous_timings(output.parent)
    if timing:
        inventory = subprocess.check_output(
            ["npx", "playwright", "test", "--list", "--reporter=json"],
            cwd=Path(__file__).resolve().parent.parent / "web",
        )
        for name, content in shard_lists(json.loads(inventory), timing, count).items():
            (output / name).write_text(content, encoding="utf-8")


if __name__ == "__main__":
    main()
