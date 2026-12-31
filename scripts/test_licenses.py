"""Unit tests for the Go dependency license gate."""

from __future__ import annotations

import csv
import io
import sys
import tempfile
import unittest
from pathlib import Path
from unittest import mock

sys.path.insert(0, str(Path(__file__).resolve().parent))
import licenses  # noqa: E402


def completed(stdout="", stderr="", returncode=0):
    return mock.Mock(stdout=stdout, stderr=stderr, returncode=returncode)


class LicenseReportTests(unittest.TestCase):
    def test_licenses_from_deny_policy_pass(self):
        report = "".join(
            f"example.org/{index},https://example.org/LICENSE,{license_name}\n"
            for index, license_name in enumerate(sorted(licenses.ALLOWED))
        )
        self.assertEqual(licenses.check_report(report), [])

    def test_unknown_and_disallowed_licenses_fail(self):
        report = (
            "example.org/copyleft,https://example.org/LICENSE,GPL-3.0-only\n"
            "example.org/unknown,https://example.org/LICENSE,Unknown\n"
        )
        violations = licenses.check_report(report)
        self.assertEqual(len(violations), 2)
        self.assertIn("copyleft", violations[0])
        self.assertIn("GPL-3.0-only", violations[0])

    def test_empty_and_malformed_rows_fail_closed(self):
        self.assertEqual(
            licenses.check_report("  \n"),
            ["go-licenses returned an empty report"],
        )
        violations = licenses.check_report(
            "example.org/missing,https://example.org/LICENSE\n"
        )
        self.assertEqual(len(violations), 1)
        self.assertIn("expected package,url,license CSV", violations[0])

    def test_quoted_csv_fields_are_supported(self):
        stream = io.StringIO(newline="")
        csv.writer(stream).writerow(
            ["example.org/pkg,sub", "https://example.org/LICENSE", "MIT"]
        )
        self.assertEqual(licenses.check_report(stream.getvalue()), [])

    def test_main_module_dual_license_is_excluded(self):
        report = (
            "github.com/example/project,https://example.org/LICENSE,MIT OR Apache-2.0\n"
            "github.com/example/project/internal,https://example.org/LICENSE,MIT OR Apache-2.0\n"
            "github.com/other/dependency,https://example.org/LICENSE,MIT\n"
        )
        self.assertEqual(
            licenses.check_report(report, "github.com/example/project"), []
        )

    def test_similarly_prefixed_external_module_is_not_excluded(self):
        report = "github.com/example/project-extra,https://example.org/LICENSE,GPL-3.0-only\n"
        violations = licenses.check_report(report, "github.com/example/project")
        self.assertEqual(len(violations), 1)
        self.assertIn("project-extra", violations[0])

    def test_main_accepts_a_saved_report_when_dependencies_exist(self):
        with tempfile.TemporaryDirectory() as tmp:
            report = Path(tmp) / "licenses.csv"
            report.write_text(
                "golang.org/x/example/pkg,https://example.org/LICENSE,Apache-2.0\n",
                encoding="utf-8",
            )
            with mock.patch(
                "licenses.subprocess.run",
                side_effect=[
                    completed("github.com/example/project\n"),
                    completed("github.com/example/project\ngolang.org/x/example v1.0.0\n"),
                    completed("github.com/example/project\n\ngolang.org/x/example\n"),
                ],
            ):
                self.assertEqual(licenses.main(["--report", str(report)]), 0)

    def test_module_rows_match_on_path_boundaries_and_longest_module(self):
        report = (
            "example.org/lib/pkg,https://example.org/LICENSE,MIT\n"
            "example.org/lib/child/pkg,https://example.org/LICENSE,Apache-2.0\n"
        )
        self.assertEqual(
            licenses.check_report(
                report,
                "github.com/example/project",
                require_external=True,
                external_modules=["example.org/lib", "example.org/lib/child"],
            ),
            [],
        )

    def test_missing_module_is_named_even_with_partial_report(self):
        violations = licenses.check_report(
            "example.org/present/pkg,https://example.org/LICENSE,MIT\n",
            "github.com/example/project",
            require_external=True,
            external_modules=["example.org/present", "example.org/missing"],
        )
        self.assertEqual(
            violations,
            ["example.org/missing: no matching package row in go-licenses report"],
        )

    def test_unmatched_and_similarly_prefixed_rows_are_refused(self):
        violations = licenses.check_report(
            "example.org/library-extra/pkg,https://example.org/LICENSE,MIT\n",
            "github.com/example/project",
            require_external=True,
            external_modules=["example.org/library"],
        )
        self.assertCountEqual(
            violations,
            [
                "example.org/library-extra/pkg: does not match a module from go list -m all",
                "example.org/library: no matching package row in go-licenses report",
                "go-licenses report contains no external dependency rows",
            ],
        )

    def test_nested_module_row_does_not_satisfy_parent_module(self):
        violations = licenses.check_report(
            "example.org/lib/child/pkg,https://example.org/LICENSE,MIT\n",
            "github.com/example/project",
            require_external=True,
            external_modules=["example.org/lib", "example.org/lib/child"],
        )
        self.assertEqual(
            violations,
            ["example.org/lib: no matching package row in go-licenses report"],
        )

    def test_no_external_modules_is_success_without_report(self):
        with mock.patch(
            "licenses.subprocess.run",
            side_effect=[
                completed("github.com/example/project\n"),
                completed("github.com/example/project\n"),
            ],
        ) as run:
            self.assertEqual(licenses.main([]), 0)
        self.assertEqual(run.call_count, 2)

    def test_dependency_graph_with_empty_report_fails(self):
        with mock.patch(
            "licenses.subprocess.run",
            side_effect=[
                completed("github.com/example/project\n"),
                completed("github.com/example/project\ngolang.org/x/example v1.0.0\n"),
                completed("github.com/example/project\n\ngolang.org/x/example\n"),
            ],
        ), tempfile.TemporaryDirectory() as tmp:
            report = Path(tmp) / "licenses.csv"
            report.write_text("", encoding="utf-8")
            self.assertEqual(licenses.main(["--report", str(report)]), 1)

    def test_dependency_graph_with_only_main_module_rows_fails(self):
        with mock.patch(
            "licenses.subprocess.run",
            side_effect=[
                completed("github.com/example/project\n"),
                completed("github.com/example/project\ngolang.org/x/example v1.0.0\n"),
                completed("github.com/example/project\n\ngolang.org/x/example\n"),
            ],
        ), tempfile.TemporaryDirectory() as tmp:
            report = Path(tmp) / "licenses.csv"
            report.write_text(
                "github.com/example/project,https://example.org/LICENSE,MIT OR Apache-2.0\n"
                "github.com/example/project/internal,https://example.org/LICENSE,MIT OR Apache-2.0\n",
                encoding="utf-8",
            )
            self.assertEqual(licenses.main(["--report", str(report)]), 1)

    def test_unused_module_of_the_graph_needs_no_row(self):
        report = "example.org/used/pkg,https://example.org/LICENSE,MIT\n"
        modules = ["example.org/used", "example.org/unused"]
        self.assertEqual(
            licenses.check_report(
                report,
                "github.com/example/project",
                require_external=True,
                external_modules=modules,
                required_modules=["example.org/used"],
            ),
            [],
        )
        self.assertEqual(
            licenses.check_report(
                report,
                "github.com/example/project",
                require_external=True,
                external_modules=modules,
                required_modules=modules,
            ),
            ["example.org/unused: no matching package row in go-licenses report"],
        )

    def test_the_other_module_of_the_repository_is_no_dependency(self):
        own = licenses.REPOSITORY
        modules = [own, "example.org/library"]
        report = (
            f"{own},Unknown,Unknown\n"
            f"{own}/quic/internal/native,Unknown,Unknown\n"
            "example.org/library,https://example.org/LICENSE,MIT\n"
        )
        for text in (report, "example.org/library,https://example.org/LICENSE,MIT\n"):
            self.assertEqual(
                licenses.check_report(
                    text,
                    own + "/quic",
                    require_external=True,
                    external_modules=modules,
                    required_modules=modules,
                ),
                [],
            )
        # Only a path below the repository belongs to it.
        self.assertEqual(
            licenses.check_report(
                f"{own}-fork,https://example.org/LICENSE,GPL-3.0-only\n",
                own + "/quic",
                require_external=True,
                external_modules=[own + "-fork"],
            ),
            [f"{own}-fork: license 'GPL-3.0-only' is not allowed"],
        )

    def test_used_module_without_a_row_fails(self):
        with mock.patch(
            "licenses.subprocess.run",
            side_effect=[
                completed("github.com/example/project\n"),
                completed(
                    "github.com/example/project\n"
                    "golang.org/x/example v1.0.0\n"
                    "golang.org/x/other v1.0.0\n"
                ),
                completed(
                    "github.com/example/project\n"
                    "golang.org/x/example\n"
                    "golang.org/x/other\n"
                ),
            ],
        ), tempfile.TemporaryDirectory() as tmp:
            report = Path(tmp) / "licenses.csv"
            report.write_text(
                "golang.org/x/example/pkg,https://example.org/LICENSE,BSD-3-Clause\n",
                encoding="utf-8",
            )
            self.assertEqual(licenses.main(["--report", str(report)]), 1)

    def test_used_module_list_failure_fails_closed(self):
        for used in (
            completed(stderr="package graph failed", returncode=1),
            completed(""),
        ):
            with mock.patch(
                "licenses.subprocess.run",
                side_effect=[
                    completed("github.com/example/project\n"),
                    completed("github.com/example/project\ngolang.org/x/example v1.0.0\n"),
                    used,
                ],
            ):
                self.assertEqual(licenses.main([]), 1)

    def test_module_list_failure_fails_closed(self):
        with mock.patch(
            "licenses.subprocess.run",
            return_value=completed(stderr="module graph failed", returncode=1),
        ):
            self.assertEqual(licenses.main([]), 1)

    def test_cli_failure_fails_closed(self):
        with mock.patch(
            "licenses.subprocess.run",
            side_effect=[
                completed("github.com/example/project\n"),
                completed("github.com/example/project\ngolang.org/x/example v1.0.0\n"),
                completed("github.com/example/project\n\ngolang.org/x/example\n"),
                completed(stderr="license discovery failed", returncode=2),
            ],
        ) as run:
            self.assertEqual(licenses.main([]), 1)
        command = run.call_args.args[0]
        self.assertIn("github.com/google/go-licenses/v2@v2.0.1", command)
        self.assertIn("--include_tests", command)


if __name__ == "__main__":
    unittest.main()
