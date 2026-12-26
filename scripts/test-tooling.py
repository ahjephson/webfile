"""Run the independent Python test modules concurrently."""

from concurrent.futures import ThreadPoolExecutor
import os
from pathlib import Path
import subprocess
import sys
import unittest


def test_cases(suite):
    for item in suite:
        if isinstance(item, unittest.TestSuite):
            yield from test_cases(item)
        else:
            yield item


def main():
    scripts = Path(__file__).resolve().parent
    loader = unittest.TestLoader()
    tests = loader.discover(str(scripts))
    if loader.errors:
        print("\n".join(loader.errors), file=sys.stderr)
        return 1
    modules = {}
    for case in test_cases(tests):
        modules.setdefault(type(case).__module__, []).append(case.id())
    if not modules:
        print("No tooling tests discovered.", file=sys.stderr)
        return 1

    def run(module):
        return subprocess.run([sys.executable, "-m", "unittest", *modules[module]], cwd=scripts,
                              stdout=subprocess.PIPE, stderr=subprocess.STDOUT, text=True)

    failed = False
    workers = min(len(modules), os.cpu_count() or 1)
    with ThreadPoolExecutor(max_workers=workers) as pool:
        for module, result in zip(modules, pool.map(run, modules)):
            print(module, result.stdout, sep="\n", end="")
            failed |= result.returncode != 0
    return int(failed)


if __name__ == "__main__":
    sys.exit(main())
