#!/usr/bin/env python3
"""Fail-closed Go dependency license check against the repository policy.

The report is produced by the pinned ``go-licenses`` CLI. This checker is
standard-library-only and intentionally keeps its allow-list in sync with the
``[licenses].allow`` entries in the parent repository's ``deny.toml``.

It checks the module of the working directory. The repository has two of them,
and the one below ``quic`` depends on the one at the top.
"""

from __future__ import annotations

import argparse
import csv
import io
import subprocess
import sys
from pathlib import Path

# Keep synchronized with ../../deny.toml [licenses].allow.
ALLOWED = frozenset(
    {
        "MIT",
        "MIT-0",
        "Apache-2.0",
        "Apache-2.0 WITH LLVM-exception",
        "BSD-1-Clause",
        "BSD-2-Clause",
        "BSD-3-Clause",
        "0BSD",
        "ISC",
        "Zlib",
        "Unicode-3.0",
        "Unicode-DFS-2016",
        "Unlicense",
        "CC0-1.0",
        "BSL-1.0",
    }
)


# Modules of this repository are no dependencies, and all have its two licenses.
REPOSITORY = "github.com/shamir-db/shamir-db-go"


def is_own(module: str) -> bool:
    """Whether a module belongs to this repository."""
    return module == REPOSITORY or module.startswith(REPOSITORY + "/")


def check_report(
    text: str,
    main_module: str | None = None,
    require_external: bool = False,
    external_modules: list[str] | None = None,
    required_modules: list[str] | None = None,
) -> list[str]:
    """Return deterministic violations from go-licenses' CSV report.

    ``go-licenses`` can include packages from the current module in its report.
    They are not dependencies and the repository itself is dual-licensed, so
    rows in the main module are excluded from the dependency policy check. When
    the module graph is supplied, each report package is assigned to its longest
    path-boundary module match and every external module must be represented, or
    every required module when that list is supplied. Other modules of this
    repository are treated like the main one.
    """
    violations = []
    external_rows = 0
    matched_modules: set[str] = set()
    module_paths = list(
        dict.fromkeys(([main_module] if main_module else []) + (external_modules or []))
    )

    def matching_module(package: str) -> str | None:
        matches = [
            module
            for module in module_paths
            if package == module or package.startswith(module + "/")
        ]
        return max(matches, key=len) if matches else None

    try:
        rows = csv.reader(io.StringIO(text, newline=""))
        for number, row in enumerate(rows, start=1):
            if not row or (len(row) == 1 and not row[0].strip()):
                continue
            if len(row) != 3 or not all(field.strip() for field in row):
                violations.append(f"report row {number}: expected package,url,license CSV")
                continue
            package, _url, license_name = (field.strip() for field in row)
            if external_modules is not None:
                module = matching_module(package)
                if module is None:
                    violations.append(
                        f"{package}: does not match a module from go list -m all"
                    )
                    continue
                if module == main_module or is_own(module):
                    continue
                matched_modules.add(module)
            elif main_module and (
                package == main_module or package.startswith(main_module + "/")
            ):
                continue
            external_rows += 1
            if license_name not in ALLOWED:
                violations.append(
                    f"{package}: license {license_name!r} is not allowed"
                )
    except csv.Error as exc:
        violations.append(f"invalid license report CSV: {exc}")
    if not text.strip():
        violations.append("go-licenses returned an empty report")
    elif require_external and external_rows == 0:
        violations.append("go-licenses report contains no external dependency rows")
    if external_modules is not None:
        required = external_modules if required_modules is None else required_modules
        for module in sorted(set(required) - matched_modules):
            if is_own(module):
                continue
            violations.append(
                f"{module}: no matching package row in go-licenses report"
            )
    return violations


def go_modules() -> tuple[str, list[str]]:
    """Return the main module and complete module graph, failing on Go errors."""
    main_result = subprocess.run(
        ["go", "list", "-m"],
        check=False,
        capture_output=True,
        text=True,
        encoding="utf-8",
    )
    if main_result.returncode:
        detail = main_result.stderr.strip() or f"exit status {main_result.returncode}"
        raise RuntimeError(f"go list -m failed: {detail}")
    main_module = main_result.stdout.strip().splitlines()[0] if main_result.stdout.strip() else ""
    if not main_module:
        raise RuntimeError("go list -m returned no main module")

    all_result = subprocess.run(
        ["go", "list", "-m", "all"],
        check=False,
        capture_output=True,
        text=True,
        encoding="utf-8",
    )
    if all_result.returncode:
        detail = all_result.stderr.strip() or f"exit status {all_result.returncode}"
        raise RuntimeError(f"go list -m all failed: {detail}")
    modules = [line.split()[0] for line in all_result.stdout.splitlines() if line.split()]
    if main_module not in modules:
        raise RuntimeError("go list -m all did not include the main module")
    return main_module, [module for module in modules if module != main_module]


def used_modules(main_module: str) -> list[str]:
    """Return the external modules that give a package to the build or the tests.

    The module graph also names modules nothing here imports: they are in no
    binary, and go-licenses has no row for them.
    """
    result = subprocess.run(
        [
            "go",
            "list",
            "-deps",
            "-test",
            "-f",
            "{{with .Module}}{{.Path}}{{end}}",
            "./...",
        ],
        check=False,
        capture_output=True,
        text=True,
        encoding="utf-8",
    )
    if result.returncode:
        detail = result.stderr.strip() or f"exit status {result.returncode}"
        raise RuntimeError(f"go list -deps failed: {detail}")
    modules = sorted({line.strip() for line in result.stdout.splitlines() if line.strip()})
    if main_module not in modules:
        raise RuntimeError("go list -deps did not include the main module")
    return [module for module in modules if module != main_module]


def main(argv: list[str] | None = None) -> int:
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument(
        "--report",
        type=Path,
        help="read a saved go-licenses CSV report instead of running go-licenses",
    )
    args = parser.parse_args(argv)
    try:
        main_module, dependencies = go_modules()
        if not dependencies:
            print("license check: OK (no external Go modules)")
            return 0
        used = used_modules(main_module)
        if args.report is not None:
            report = args.report.read_text(encoding="utf-8")
        else:
            result = subprocess.run(
                [
                    "go",
                    "run",
                    "github.com/google/go-licenses/v2@v2.0.1",
                    "report",
                    "--include_tests",
                    "./...",
                ],
                check=False,
                capture_output=True,
                text=True,
                encoding="utf-8",
            )
            if result.returncode:
                detail = result.stderr.strip() or f"exit status {result.returncode}"
                print(f"license check: go-licenses failed: {detail}", file=sys.stderr)
                return 1
            report = result.stdout
    except (OSError, UnicodeError, RuntimeError, IndexError) as exc:
        print(f"license check: cannot check Go module licenses: {exc}", file=sys.stderr)
        return 1

    violations = check_report(
        report,
        main_module,
        require_external=True,
        external_modules=dependencies,
        required_modules=used,
    )
    if violations:
        for violation in violations:
            print(f"license check: FAILED: {violation}", file=sys.stderr)
        return 1
    print("license check: OK")
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
