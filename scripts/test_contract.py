"""Unit tests for the copy-only contract snapshot helpers (stdlib only)."""
import contextlib
import hashlib
import importlib.util
import io
import json
from pathlib import Path
import subprocess
import tempfile
import unittest
import urllib.error
from unittest import mock

SCRIPT = Path(__file__).with_name("contract.py")
SPEC = importlib.util.spec_from_file_location("contract", SCRIPT)
contract = importlib.util.module_from_spec(SPEC)
SPEC.loader.exec_module(contract)

COMMIT_A = "a" * 40
COMMIT_B = "b" * 40
FILES = {"vectors/item.json": b"exact\r\nbytes\x00", "docs/contract.txt": b"wire\n"}


class ContractSnapshotTest(unittest.TestCase):
    def setUp(self):
        self.tempdir = tempfile.TemporaryDirectory()
        self.snapshot = Path(self.tempdir.name) / "contract"
        self.snapshot_patch = mock.patch.object(contract, "SNAPSHOT", self.snapshot)
        self.snapshot_patch.start()
        self.addCleanup(self.snapshot_patch.stop)
        self.addCleanup(self.tempdir.cleanup)

    def test_update_writes_exact_files_and_sha256_manifest(self):
        contract.update_snapshot(COMMIT_A, FILES)
        self.assertEqual(contract.check_snapshot(COMMIT_A, FILES), [])
        self.assertEqual(contract.snapshot_path("vectors/item.json").read_bytes(), FILES["vectors/item.json"])
        manifest = contract.read_manifest()
        self.assertEqual(manifest["source_commit"], COMMIT_A)
        self.assertEqual(manifest["files"]["vectors/item.json"], hashlib.sha256(FILES["vectors/item.json"]).hexdigest())

    def test_check_reports_modified_missing_extra_and_bad_manifest(self):
        contract.update_snapshot(COMMIT_A, FILES)

        contract.snapshot_path("vectors/item.json").write_bytes(b"modified")
        problems = contract.check_snapshot(COMMIT_A, FILES)
        self.assertTrue(any("snapshot differs from source: vectors/item.json" in p for p in problems))

        contract.snapshot_path("vectors/item.json").write_bytes(FILES["vectors/item.json"])
        contract.snapshot_path("docs/contract.txt").unlink()
        problems = contract.check_snapshot(COMMIT_A, FILES)
        self.assertTrue(any("missing snapshot file: docs/contract.txt" in p for p in problems))

        contract.snapshot_path("docs/contract.txt").write_bytes(FILES["docs/contract.txt"])
        contract.snapshot_path("extra.json").write_bytes(b"extra")
        problems = contract.check_snapshot(COMMIT_A, FILES)
        self.assertTrue(any("unexpected snapshot file: extra.json" in p for p in problems))

        contract.snapshot_path("manifest.json").write_text("{}", encoding="utf-8")
        problems = contract.check_snapshot(COMMIT_A, FILES)
        self.assertTrue(any("manifest has an invalid format" in p for p in problems))

    def test_drift_ignores_commit_only_movement_but_detects_content_change(self):
        contract.update_snapshot(COMMIT_A, FILES)
        self.assertEqual(contract.check_snapshot(COMMIT_B, FILES, compare_commit=False), [])

        changed = dict(FILES, **{"vectors/item.json": b"changed"})
        problems = contract.check_snapshot(COMMIT_B, changed, compare_commit=False)
        self.assertTrue(any("snapshot differs from source: vectors/item.json" in p for p in problems))
        self.assertTrue(any("manifest SHA-256 list differs" in p for p in problems))

    def test_check_commit_must_match_manifest_commit(self):
        contract.update_snapshot(COMMIT_A, FILES)
        self.assertTrue(any("source_commit differs" in p
                            for p in contract.check_snapshot(COMMIT_B, FILES, compare_commit=True)))


class ContractCliTest(unittest.TestCase):
    REPOSITORY_URL = "https://github.com/shamir-db/shamir-db"

    def setUp(self):
        self.tempdir = tempfile.TemporaryDirectory()
        self.addCleanup(self.tempdir.cleanup)
        self.root = Path(self.tempdir.name)
        self.repo = self.root / "source"
        self.repo.mkdir()
        self.snapshot = self.root / "snapshot"
        self.config_path = self.root / "contract-sources.json"

        self.snapshot_patch = mock.patch.object(contract, "SNAPSHOT", self.snapshot)
        self.config_patch = mock.patch.object(contract, "CONFIG_PATH", self.config_path)
        self.snapshot_patch.start()
        self.config_patch.start()
        self.addCleanup(self.snapshot_patch.stop)
        self.addCleanup(self.config_patch.stop)

        # Every fixture is isolated; the only remote-tracking refs are the ones
        # explicitly created below with update-ref.
        self.git("init", "-b", "master")
        self.write_config()

    def git(self, *args):
        result = subprocess.run(
            ["git", "-c", "core.autocrlf=false", "-C", str(self.repo), *args],
            stdout=subprocess.PIPE,
            stderr=subprocess.PIPE,
            check=False,
        )
        if result.returncode != 0:
            self.fail("git {} failed: {}".format(
                " ".join(args), result.stderr.decode("utf-8", "replace")))
        return result.stdout

    def commit_files(self, files, message):
        for relative, content in files.items():
            path = self.repo / relative
            path.parent.mkdir(parents=True, exist_ok=True)
            path.write_bytes(content)
        self.git("add", "-A")
        self.git(
            "-c", "user.name=Contract Test", "-c", "user.email=contract@example.invalid",
            "commit", "-m", message,
        )
        return self.git("rev-parse", "HEAD").decode("ascii").strip()

    def set_origin_master(self, commit):
        self.git("update-ref", "refs/remotes/origin/master", commit)

    def write_config(self, files=None, globs=None, repository=None):
        config = {
            "repository": repository or self.REPOSITORY_URL,
            "files": ["docs/spec.txt"] if files is None else files,
            "globs": ["vectors/*.json"] if globs is None else globs,
        }
        self.config_path.write_text(json.dumps(config), encoding="utf-8")

    def invoke(self, *argv):
        with contextlib.redirect_stdout(io.StringIO()) as stdout, \
                contextlib.redirect_stderr(io.StringIO()) as stderr:
            result = contract.main(list(argv))
        return result, stdout.getvalue(), stderr.getvalue()

    def seed_contract(self):
        commit = self.commit_files({
            "docs/spec.txt": b"committed specification\n",
            "vectors/item.json": b'{"value":"committed"}\n',
        }, "seed contract")
        self.set_origin_master(commit)
        return commit

    def test_update_check_and_drift_use_committed_blobs_not_dirty_files(self):
        commit_a = self.seed_contract()
        (self.repo / "docs/spec.txt").write_bytes(b"dirty working-tree specification\n")
        (self.repo / "vectors/item.json").write_bytes(b"dirty working-tree vector\n")

        result, stdout, stderr = self.invoke(
            "update", "--repo", str(self.repo), "--commit", commit_a,
        )
        self.assertEqual(result, 0, stderr)
        self.assertIn("update: wrote 2 contract files", stdout)
        self.assertEqual(
            contract.snapshot_path("docs/spec.txt").read_bytes(),
            b"committed specification\n",
        )
        self.assertEqual(
            contract.snapshot_path("vectors/item.json").read_bytes(),
            b'{"value":"committed"}\n',
        )
        self.assertEqual(self.invoke("check", "--repo", str(self.repo))[0], 0)
        self.assertEqual(contract.read_manifest()["source_commit"], commit_a)

        # Moving origin/master without changing selected blobs is not drift.
        commit_b = self.commit_files({
            "docs/spec.txt": b"committed specification\n",
            "vectors/item.json": b'{"value":"committed"}\n',
            "notes.txt": b"unselected change\n",
        }, "unrelated source change")
        self.set_origin_master(commit_b)
        result, stdout, stderr = self.invoke("drift", "--repo", str(self.repo))
        self.assertEqual(result, 0, stderr)
        self.assertIn("drift: 2 contract files match source", stdout)

        # The dirty worktree is made to match the snapshot while the committed
        # upstream blob changes, proving drift also reads the selected commit.
        commit_c = self.commit_files({
            "docs/spec.txt": b"new committed specification\n",
            "vectors/item.json": b'{"value":"committed"}\n',
            "notes.txt": b"unselected change\n",
        }, "change contract")
        self.set_origin_master(commit_c)
        (self.repo / "docs/spec.txt").write_bytes(b"committed specification\n")
        result, _, stderr = self.invoke("drift", "--repo", str(self.repo))
        self.assertEqual(result, 1)
        self.assertIn("snapshot differs from source: docs/spec.txt", stderr)

    def test_update_and_drift_refuse_missing_origin_and_local_only_commit(self):
        commit_a = self.commit_files({
            "docs/spec.txt": b"spec\n", "vectors/item.json": b"{}\n",
        }, "seed without origin ref")

        result, _, stderr = self.invoke("update", "--repo", str(self.repo))
        self.assertEqual(result, 2)
        self.assertIn("no origin remote-tracking refs are available", stderr)
        result, _, stderr = self.invoke("drift", "--repo", str(self.repo))
        self.assertEqual(result, 2)
        self.assertIn("refs/remotes/origin/master is unavailable", stderr)
        self.assertIn("no fetch was performed", stderr)

        self.set_origin_master(commit_a)
        commit_b = self.commit_files({
            "docs/spec.txt": b"local-only spec\n", "vectors/item.json": b"{}\n",
        }, "local-only contract change")
        self.assertNotEqual(commit_a, commit_b)
        result, _, stderr = self.invoke("update", "--repo", str(self.repo))
        self.assertEqual(result, 2)
        self.assertIn("local update refused", stderr)
        self.assertIn("is not reachable from origin remote-tracking refs", stderr)

    def test_invalid_commit_and_check_commit_mismatch_are_refused(self):
        commit_a = self.seed_contract()
        result, _, stderr = self.invoke(
            "update", "--repo", str(self.repo), "--commit", "not-a-commit",
        )
        self.assertEqual(result, 2)
        self.assertIn("--commit must be a hexadecimal git commit SHA", stderr)

        self.assertEqual(self.invoke("update", "--repo", str(self.repo))[0], 0)
        commit_b = self.commit_files({
            "docs/spec.txt": b"second commit\n",
            "vectors/item.json": b'{"value":"committed"}\n',
        }, "second source commit")
        self.assertNotEqual(commit_a, commit_b)
        result, _, stderr = self.invoke(
            "check", "--repo", str(self.repo), "--commit", commit_b,
        )
        self.assertEqual(result, 2)
        self.assertIn("does not match snapshot manifest", stderr)

    def test_explicit_pin_refuses_local_only_and_nonexistent_commits(self):
        commit_a = self.seed_contract()
        commit_b = self.commit_files({
            "docs/spec.txt": b"local-only specification\n",
            "vectors/item.json": b'{"value":"local-only"}\n',
        }, "local-only pin target")
        self.assertNotEqual(commit_a, commit_b)

        result, _, stderr = self.invoke(
            "update", "--repo", str(self.repo), "--commit", commit_b,
        )
        self.assertEqual(result, 2)
        self.assertIn("local update refused", stderr)
        self.assertIn("is not reachable from origin remote-tracking refs", stderr)

        missing_commit = "f" * 40
        self.assertNotIn(missing_commit, (commit_a, commit_b))
        result, _, stderr = self.invoke(
            "update", "--repo", str(self.repo), "--commit", missing_commit,
        )
        self.assertEqual(result, 2)
        self.assertIn("git rev-parse --verify --quiet", stderr)

    def test_check_defaults_to_reachable_older_pinned_commit_with_local_head(self):
        commit_a = self.seed_contract()
        self.assertEqual(
            self.invoke("update", "--repo", str(self.repo), "--commit", commit_a)[0], 0,
        )
        commit_b = self.commit_files({
            "docs/spec.txt": b"newer committed specification\n",
            "vectors/item.json": b'{"value":"newer"}\n',
        }, "newer origin commit")
        self.set_origin_master(commit_b)
        commit_local = self.commit_files({
            "docs/spec.txt": b"local-only specification\n",
            "vectors/item.json": b'{"value":"local-only"}\n',
        }, "local-only HEAD")
        self.assertNotEqual(commit_b, commit_local)

        result, _, stderr = self.invoke(
            "update", "--repo", str(self.repo), "--commit", commit_a,
        )
        self.assertEqual(result, 0, stderr)
        self.assertEqual(contract.read_manifest()["source_commit"], commit_a)
        self.assertEqual(self.git("rev-parse", "HEAD").decode("ascii").strip(), commit_local)

        result, stdout, stderr = self.invoke("check", "--repo", str(self.repo))
        self.assertEqual(result, 0, stderr)
        self.assertIn("check: 2 contract files match source", stdout)

    def test_missing_required_source_and_empty_source_glob_are_refused(self):
        commit_a = self.commit_files({"other.txt": b"not selected\n"}, "missing required file")
        self.set_origin_master(commit_a)
        result, _, stderr = self.invoke("update", "--repo", str(self.repo))
        self.assertEqual(result, 2)
        self.assertIn("required contract input is missing from source commit: docs/spec.txt", stderr)

        commit_b = self.commit_files({"docs/spec.txt": b"present\n"}, "missing glob match")
        self.set_origin_master(commit_b)
        result, _, stderr = self.invoke("update", "--repo", str(self.repo))
        self.assertEqual(result, 2)
        self.assertIn("source glob matched no files: vectors/*.json", stderr)

    def test_local_repository_and_config_input_refusals(self):
        result, _, stderr = self.invoke(
            "update", "--repo", str(self.root / "missing-repository"),
        )
        self.assertEqual(result, 2)
        self.assertIn("repository path does not exist or is not a directory", stderr)

        not_a_repo = self.root / "not-a-repository"
        not_a_repo.mkdir()
        result, _, stderr = self.invoke("update", "--repo", str(not_a_repo))
        self.assertEqual(result, 2)
        self.assertIn("--repo is not a readable git repository", stderr)

        for config, expected in (
                ({"repository": self.REPOSITORY_URL, "files": "docs/spec.txt", "globs": []},
                 "field 'files' must be a string list"),
                ({"repository": self.REPOSITORY_URL, "files": ["docs/spec.txt"], "globs": ["*.json"]},
                 "only directory/*.json source globs are supported")):
            with self.subTest(config=config):
                self.config_path.write_text(json.dumps(config), encoding="utf-8")
                result, _, stderr = self.invoke("update", "--repo", str(self.repo))
                self.assertEqual(result, 2)
                self.assertIn(expected, stderr)

        commit = self.seed_contract()
        self.write_config(files=["docs/spec.txt", "docs/spec.txt"], globs=[])
        result, _, stderr = self.invoke("update", "--repo", str(self.repo), "--commit", commit)
        self.assertEqual(result, 2)
        self.assertIn("source-list data resolves to duplicate paths", stderr)

    def test_bad_config_and_manifest_are_refused(self):
        for contents, expected in (
                ("{", "cannot read source-list data"),
                (json.dumps({"repository": self.REPOSITORY_URL, "files": [], "globs": []}),
                 "contains no contract inputs"),
                (json.dumps({"repository": self.REPOSITORY_URL, "files": ["../escape"], "globs": []}),
                 "unsafe or unsupported source path"),
                (json.dumps({"repository": self.REPOSITORY_URL, "files": [], "globs": ["vectors/**/*.json"]}),
                 "only directory/*.json source globs are supported"),
                (json.dumps({"repository": 7, "files": ["docs/spec.txt"], "globs": []}),
                 "must define a repository URL")):
            with self.subTest(config=contents):
                self.config_path.write_text(contents, encoding="utf-8")
                result, _, stderr = self.invoke("update", "--repo", str(self.repo))
                self.assertEqual(result, 2)
                self.assertIn(expected, stderr)

        self.write_config()
        self.seed_contract()
        self.assertEqual(self.invoke("update", "--repo", str(self.repo))[0], 0)
        contract.snapshot_path("manifest.json").write_text("{}", encoding="utf-8")
        result, _, stderr = self.invoke("check", "--repo", str(self.repo))
        self.assertEqual(result, 2)
        self.assertIn("snapshot manifest has an invalid format", stderr)
        contract.snapshot_path("manifest.json").write_text("{", encoding="utf-8")
        result, _, stderr = self.invoke("check", "--repo", str(self.repo))
        self.assertEqual(result, 2)
        self.assertIn("cannot read snapshot manifest", stderr)
        contract.snapshot_path("manifest.json").unlink()
        result, _, stderr = self.invoke("check", "--repo", str(self.repo))
        self.assertEqual(result, 2)
        self.assertIn("snapshot manifest is missing", stderr)

    def _symlink_or_skip(self, link, target, target_is_directory=False):
        try:
            link.symlink_to(target, target_is_directory=target_is_directory)
        except (NotImplementedError, OSError) as exc:
            self.skipTest("symlinks are unavailable on this OS: {}".format(exc))

    def test_symlink_snapshot_root_is_refused(self):
        target = self.root / "snapshot-target"
        target.mkdir()
        self._symlink_or_skip(self.snapshot, target, target_is_directory=True)
        commit = self.seed_contract()
        result, _, stderr = self.invoke(
            "update", "--repo", str(self.repo), "--commit", commit,
        )
        self.assertEqual(result, 2)
        self.assertIn("refusing to use symlink as contract snapshot directory", stderr)

    def test_symlink_snapshot_child_is_refused(self):
        commit = self.seed_contract()
        self.assertEqual(self.invoke("update", "--repo", str(self.repo))[0], 0)
        external = self.root / "external-spec.txt"
        external.write_bytes(b"external\n")
        child = contract.snapshot_path("docs/spec.txt")
        child.unlink()
        self._symlink_or_skip(child, external)

        result, _, stderr = self.invoke("check", "--repo", str(self.repo))
        self.assertEqual(result, 2)
        self.assertIn("refusing to follow symlink in contract snapshot", stderr)

    def test_update_refuses_unexpected_snapshot_symlink(self):
        commit = self.seed_contract()
        self.assertEqual(self.invoke("update", "--repo", str(self.repo))[0], 0)
        external = self.root / "external-extra.txt"
        external.write_bytes(b"external\n")
        self._symlink_or_skip(self.snapshot / "unexpected-link", external)

        result, _, stderr = self.invoke("update", "--repo", str(self.repo))
        self.assertEqual(result, 2)
        self.assertIn("refusing to remove symlink from contract snapshot", stderr)

    def test_the_token_goes_to_the_api_only(self):
        seen = []

        def refuse(request, timeout):
            seen.append(request)
            raise urllib.error.URLError("offline")

        source = contract.RemoteSource(self.REPOSITORY_URL)
        urls = [source.api + "/commits/master", source.raw.format("c" * 40) + "/a.json"]
        for token in ("secret", ""):
            with mock.patch.dict(contract.os.environ, {"GITHUB_TOKEN": token}), \
                    mock.patch.object(contract.urllib.request, "urlopen", side_effect=refuse):
                for url in urls:
                    with self.assertRaises(contract.ContractError) as caught:
                        source._get(url)
                    self.assertNotIn("secret", str(caught.exception))
        self.assertEqual([request.get_header("Authorization") for request in seen],
                         ["Bearer secret", None, None, None])
        # A redirect must not take the token to another host.
        self.assertNotIn("Authorization", seen[0].headers)

    def test_remote_failures_are_mocked_only_at_http_boundary(self):
        class Response:
            def __init__(self, body):
                self.body = body

            def __enter__(self):
                return self

            def __exit__(self, *_args):
                return False

            def read(self):
                return self.body

        with mock.patch.object(
                contract.urllib.request, "urlopen",
                side_effect=urllib.error.URLError("offline")):
            result, _, stderr = self.invoke("update")
        self.assertEqual(result, 2)
        self.assertIn("cannot read remote server", stderr)

        with mock.patch.object(
                contract.urllib.request, "urlopen", return_value=Response(b"not json")):
            result, _, stderr = self.invoke("update")
        self.assertEqual(result, 2)
        self.assertIn("remote server returned an invalid commit record", stderr)

        commit = "c" * 40
        with mock.patch.object(
                contract.urllib.request, "urlopen", return_value=Response(
                    json.dumps({"sha": "not-a-sha"}).encode("utf-8"))):
            result, _, stderr = self.invoke("update")
        self.assertEqual(result, 2)
        self.assertIn("remote server returned an invalid commit id", stderr)

        self.write_config(repository="https://github.com/example/server")
        result, _, stderr = self.invoke("update")
        self.assertEqual(result, 2)
        self.assertIn("remote source must be the canonical upstream repository", stderr)
        self.write_config()

        # Successful ref resolution and directory listing followed by an HTTP
        # outage on a raw blob read exercises the normal remote CLI pipeline.
        with mock.patch.object(
                contract.urllib.request, "urlopen",
                side_effect=[
                    Response(json.dumps({"sha": commit}).encode("utf-8")),
                    Response(json.dumps([{"type": "file", "path": "vectors/item.json"}]).encode("utf-8")),
                    urllib.error.URLError("offline raw blob"),
                ]):
            result, _, stderr = self.invoke("update")
        self.assertEqual(result, 2)
        self.assertIn("cannot read remote server", stderr)

        with mock.patch.object(
                contract.urllib.request, "urlopen",
                side_effect=[
                    Response(json.dumps({"sha": commit}).encode("utf-8")),
                    Response(b"{}"),
                ]):
            result, _, stderr = self.invoke("update")
        self.assertEqual(result, 2)
        self.assertIn("remote server did not return a file list", stderr)

        with mock.patch.object(
                contract.urllib.request, "urlopen",
                side_effect=[
                    Response(json.dumps({"sha": commit}).encode("utf-8")),
                    Response(b"not json"),
                ]):
            result, _, stderr = self.invoke("update")
        self.assertEqual(result, 2)
        self.assertIn("remote server returned invalid directory data", stderr)

        with mock.patch.object(
                contract.urllib.request, "urlopen",
                side_effect=[
                    Response(json.dumps({"sha": commit}).encode("utf-8")),
                    Response(json.dumps([
                        {"type": "file", "path": "vectors/item.json"},
                        {"type": "file", "path": "vectors/item.json"},
                    ]).encode("utf-8")),
                ]):
            self.write_config(files=["vectors/item.json"], globs=["vectors/*.json"])
            result, _, stderr = self.invoke("update")
        self.assertEqual(result, 2)
        self.assertIn("source-list data resolves to duplicate paths", stderr)

        self.write_config()
        with mock.patch.object(
                contract.urllib.request, "urlopen",
                side_effect=[
                    Response(json.dumps({"sha": commit}).encode("utf-8")),
                    Response(b"[]"),
                ]):
            result, _, stderr = self.invoke("update")
        self.assertEqual(result, 2)
        self.assertIn("source glob matched no files at commit", stderr)


if __name__ == "__main__":
    unittest.main()
