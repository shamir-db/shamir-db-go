#!/usr/bin/env python3
"""Copy-only snapshot/checker for the ShamirDB wire contract inputs."""

import argparse
import fnmatch
import hashlib
import json
import os
from pathlib import Path, PurePosixPath
import re
import sys
import urllib.error
import urllib.parse
import urllib.request

ROOT = Path(__file__).resolve().parents[1]
CONFIG_PATH = ROOT / "scripts" / "contract-sources.json"
SNAPSHOT = ROOT / "testdata" / "contract"
MANIFEST_NAME = "manifest.json"
DEFAULT_TIMEOUT = 30
UPSTREAM_OWNER = "shamir-db"
UPSTREAM_NAME = "shamir-db"


class ContractError(Exception):
    pass


def load_config():
    try:
        data = json.loads(CONFIG_PATH.read_text(encoding="utf-8"))
    except (OSError, json.JSONDecodeError) as exc:
        raise ContractError("cannot read source-list data {}: {}".format(CONFIG_PATH, exc))
    if not isinstance(data, dict) or not isinstance(data.get("repository"), str):
        raise ContractError("source-list data must define a repository URL")
    for key in ("files", "globs"):
        if not isinstance(data.get(key), list) or any(not isinstance(x, str) for x in data[key]):
            raise ContractError("source-list data field {!r} must be a string list".format(key))
    if not data["files"] and not data["globs"]:
        raise ContractError("source-list data contains no contract inputs")
    for name in data["files"] + data["globs"]:
        validate_repo_path(name, allow_glob=name in data["globs"])
    return data


def validate_repo_path(name, allow_glob=False):
    path = PurePosixPath(name)
    if (not name or path.is_absolute() or ".." in path.parts or "\\" in name
            or (not allow_glob and any(ch in name for ch in "*?[]"))):
        raise ContractError("unsafe or unsupported source path in data: {!r}".format(name))
    if allow_glob and (path.name.count("*") != 1 or path.name != "*.json"
                       or len(path.parts) < 2 or any(ch in str(path.parent) for ch in "*?[]")):
        raise ContractError("only directory/*.json source globs are supported: {!r}".format(name))
    return name


def run_git(repo, *args):
    import subprocess

    try:
        result = subprocess.run(
            ["git", "-C", str(repo)] + list(args),
            stdout=subprocess.PIPE,
            stderr=subprocess.PIPE,
            check=False,
        )
    except OSError as exc:
        raise ContractError("cannot run git for repository {}: {}".format(repo, exc))
    if result.returncode != 0:
        detail = result.stderr.decode("utf-8", "replace").strip()
        raise ContractError("git {} failed{}".format(
            " ".join(args), ": " + detail if detail else ""))
    return result.stdout


class LocalSource:
    def __init__(self, repo):
        candidate = Path(repo).expanduser()
        if not candidate.exists() or not candidate.is_dir():
            raise ContractError("repository path does not exist or is not a directory: {}".format(candidate))
        try:
            top = run_git(candidate, "rev-parse", "--show-toplevel").decode("utf-8").strip()
        except ContractError as exc:
            raise ContractError("--repo is not a readable git repository (read-only access required): {}".format(exc))
        self.repo = Path(top)

    def resolve(self, requested=None, drift=False):
        if requested:
            if not re.fullmatch(r"[0-9a-fA-F]{7,64}", requested):
                raise ContractError("--commit must be a hexadecimal git commit SHA")
            ref = requested + "^{commit}"
            return self._resolve_ref(ref)
        if drift:
            try:
                return self._resolve_ref("refs/remotes/origin/master")
            except ContractError:
                raise ContractError(
                    "cannot resolve latest upstream master: refs/remotes/origin/master is unavailable; "
                    "no fetch was performed")
        return self._resolve_ref("HEAD")

    def require_origin_reachable(self, commit):
        refs = run_git(
            self.repo, "for-each-ref", "--format=%(refname)", "refs/remotes/origin/")
        tracking_refs = [ref for ref in refs.decode("utf-8", "strict").splitlines()
                         if ref.startswith("refs/remotes/origin/")
                         and ref != "refs/remotes/origin/HEAD"]
        if not tracking_refs:
            raise ContractError(
                "local update refused: no origin remote-tracking refs are available")
        containing = run_git(
            self.repo, "for-each-ref", "--format=%(refname)", "--contains", commit,
            "refs/remotes/origin/")
        reachable_refs = [ref for ref in containing.decode("utf-8", "strict").splitlines()
                          if ref.startswith("refs/remotes/origin/")
                          and ref != "refs/remotes/origin/HEAD"]
        if not reachable_refs:
            raise ContractError(
                "local update refused: commit {} is not reachable from origin remote-tracking refs".format(
                    commit))

    def _resolve_ref(self, ref):
        out = run_git(self.repo, "rev-parse", "--verify", "--quiet", ref)
        commit = out.decode("ascii", "strict").strip()
        if not re.fullmatch(r"[0-9a-fA-F]{40,64}", commit):
            raise ContractError("git resolved an invalid commit id for {!r}".format(ref))
        return commit.lower()

    def paths(self, commit, config):
        raw = run_git(self.repo, "ls-tree", "-r", "--name-only", "-z", commit)
        available = [item.decode("utf-8", "strict") for item in raw.split(b"\0") if item]
        return expand_paths(available, config)

    def read(self, commit, path):
        return run_git(self.repo, "show", "{}:{}".format(commit, path))


class RemoteSource:
    """Read the configured public GitHub repository without cloning/fetching."""
    def __init__(self, repository_url):
        parsed = urllib.parse.urlparse(repository_url)
        parts = [part for part in parsed.path.strip("/").split("/") if part]
        owner = parts[0] if len(parts) == 2 else ""
        name = parts[1].removesuffix(".git") if len(parts) == 2 else ""
        if (parsed.scheme != "https" or parsed.netloc != "github.com"
                or parsed.query or parsed.fragment
                or owner.lower() != UPSTREAM_OWNER or name.lower() != UPSTREAM_NAME):
            raise ContractError(
                "remote source must be the canonical upstream repository "
                "https://github.com/{}/{} (got {})".format(
                    UPSTREAM_OWNER, UPSTREAM_NAME, repository_url))
        self.owner, self.name = UPSTREAM_OWNER, UPSTREAM_NAME
        self.api = "https://api.github.com/repos/{}/{}".format(self.owner, self.name)
        self.raw = "https://raw.githubusercontent.com/{}/{}/{}".format(
            self.owner, self.name, "{}")

    def _get(self, url):
        request = urllib.request.Request(url, headers={
            "Accept": "application/vnd.github+json",
            "User-Agent": "shamir-db-contract-copy",
        })
        # Hosted machines share one address, and with it the small anonymous limit.
        token = os.environ.get("GITHUB_TOKEN")
        if token and url.startswith(self.api + "/"):
            request.add_unredirected_header("Authorization", "Bearer " + token)
        try:
            with urllib.request.urlopen(request, timeout=DEFAULT_TIMEOUT) as response:
                return response.read()
        except (OSError, urllib.error.URLError) as exc:
            raise ContractError("cannot read remote server {}: {}".format(url, exc))

    def resolve(self, requested=None, drift=False):
        ref = requested or "master"
        if requested and not re.fullmatch(r"[0-9a-fA-F]{7,64}", requested):
            raise ContractError("--commit must be a hexadecimal git commit SHA")
        url = self.api + "/commits/" + urllib.parse.quote(ref, safe="")
        try:
            record = json.loads(self._get(url).decode("utf-8"))
            commit = record["sha"]
        except (KeyError, ValueError, UnicodeError) as exc:
            raise ContractError("remote server returned an invalid commit record for {!r}: {}".format(ref, exc))
        if not re.fullmatch(r"[0-9a-fA-F]{40,64}", commit):
            raise ContractError("remote server returned an invalid commit id for {!r}".format(ref))
        return commit.lower()

    def paths(self, commit, config):
        paths = list(config["files"])
        for pattern in config["globs"]:
            directory = str(PurePosixPath(pattern).parent)
            url = self.api + "/contents/" + urllib.parse.quote(directory, safe="/") + "?ref=" + commit
            try:
                entries = json.loads(self._get(url).decode("utf-8"))
            except (ValueError, UnicodeError) as exc:
                raise ContractError("remote server returned invalid directory data for {}: {}".format(directory, exc))
            if not isinstance(entries, list):
                raise ContractError("remote server did not return a file list for {}".format(directory))
            matches = [entry.get("path") for entry in entries
                       if isinstance(entry, dict) and entry.get("type") == "file"
                       and isinstance(entry.get("path"), str)
                       and path_matches(pattern, entry["path"])]
            if not matches:
                raise ContractError("source glob matched no files at commit {}: {}".format(commit, pattern))
            paths.extend(matches)
        if len(paths) != len(set(paths)):
            raise ContractError("source-list data resolves to duplicate paths")
        return sorted(paths)

    def read(self, commit, path):
        url = self.raw.format(commit) + "/" + urllib.parse.quote(path, safe="/")
        return self._get(url)


def path_matches(pattern, path):
    parent = str(PurePosixPath(pattern).parent)
    candidate = PurePosixPath(path)
    return str(candidate.parent) == parent and fnmatch.fnmatchcase(candidate.name, PurePosixPath(pattern).name)


def expand_paths(available, config):
    available_set = set(available)
    selected = list(config["files"])
    for required in config["files"]:
        if required not in available_set:
            raise ContractError("required contract input is missing from source commit: {}".format(required))
    for pattern in config["globs"]:
        matches = [path for path in available if path_matches(pattern, path)]
        if not matches:
            raise ContractError("source glob matched no files: {}".format(pattern))
        selected.extend(matches)
    if len(selected) != len(set(selected)):
        raise ContractError("source-list data resolves to duplicate paths")
    return sorted(selected)


def collect(source, commit, config):
    paths = source.paths(commit, config)
    return {path: source.read(commit, path) for path in paths}


def make_manifest(commit, files):
    return {
        "source_commit": commit,
        "files": {path: hashlib.sha256(content).hexdigest() for path, content in sorted(files.items())},
    }


def encode_manifest(manifest):
    return (json.dumps(manifest, indent=2, sort_keys=True) + "\n").encode("utf-8")


def snapshot_path(relative):
    validate_repo_path(relative)
    if SNAPSHOT.is_symlink():
        raise ContractError("refusing to use symlink as contract snapshot directory: {}".format(SNAPSHOT))
    path = SNAPSHOT.joinpath(*PurePosixPath(relative).parts)
    current = SNAPSHOT
    for part in PurePosixPath(relative).parts:
        current = current / part
        if current.is_symlink():
            raise ContractError("refusing to follow symlink in contract snapshot: {}".format(current))
    return path


def read_manifest():
    path = snapshot_path(MANIFEST_NAME)
    try:
        value = json.loads(path.read_text(encoding="utf-8"))
    except FileNotFoundError:
        raise ContractError("snapshot manifest is missing: {}".format(path))
    except (OSError, json.JSONDecodeError) as exc:
        raise ContractError("cannot read snapshot manifest {}: {}".format(path, exc))
    if (not isinstance(value, dict) or not isinstance(value.get("source_commit"), str)
            or not re.fullmatch(r"[0-9a-fA-F]{40,64}", value["source_commit"])
            or not isinstance(value.get("files"), dict)
            or any(not isinstance(path, str) or not isinstance(digest, str)
                   or not re.fullmatch(r"[0-9a-f]{64}", digest)
                   for path, digest in value["files"].items())):
        raise ContractError("snapshot manifest has an invalid format: {}".format(path))
    return value


def update_snapshot(commit, files):
    SNAPSHOT.mkdir(parents=True, exist_ok=True)
    manifest = encode_manifest(make_manifest(commit, files))
    expected = set(files) | {MANIFEST_NAME}
    for relative in files:
        path = snapshot_path(relative)
        path.parent.mkdir(parents=True, exist_ok=True)
        path.write_bytes(files[relative])
    manifest_path = snapshot_path(MANIFEST_NAME)
    manifest_path.write_bytes(manifest)
    for path in list(SNAPSHOT.rglob("*")):
        if path.is_file() and not path.is_symlink():
            relative = path.relative_to(SNAPSHOT).as_posix()
            if relative not in expected:
                path.unlink()
        elif path.is_symlink():
            raise ContractError("refusing to remove symlink from contract snapshot: {}".format(path))


def check_snapshot(commit, files, compare_commit=True):
    problems = []
    expected_paths = set(files) | {MANIFEST_NAME}
    expected_hashes = {path: hashlib.sha256(content).hexdigest()
                       for path, content in sorted(files.items())}
    for relative, content in files.items():
        path = snapshot_path(relative)
        try:
            actual = path.read_bytes()
        except OSError:
            problems.append("missing snapshot file: {}".format(relative))
            continue
        if actual != content:
            problems.append("snapshot differs from source: {}".format(relative))
    try:
        manifest = read_manifest()
        if compare_commit and manifest["source_commit"] != commit:
            problems.append("manifest source_commit differs from requested source commit")
        if manifest["files"] != expected_hashes:
            problems.append("manifest SHA-256 list differs from source files")
    except ContractError as exc:
        problems.append(str(exc))
    if SNAPSHOT.exists():
        for path in SNAPSHOT.rglob("*"):
            if path.is_file() and path.relative_to(SNAPSHOT).as_posix() not in expected_paths:
                problems.append("unexpected snapshot file: {}".format(path.relative_to(SNAPSHOT).as_posix()))
    return problems


def main(argv=None):
    parser = argparse.ArgumentParser(description="copy-only wire-contract snapshot tooling")
    parser.add_argument("command", choices=("update", "check", "drift"))
    parser.add_argument("--repo", help="read-only local git repository (reads committed blobs only)")
    parser.add_argument("--commit", help="source git commit SHA")
    args = parser.parse_args(argv)
    try:
        config = load_config()
        source = LocalSource(args.repo) if args.repo else RemoteSource(config["repository"])
        if args.command == "check":
            recorded = read_manifest()["source_commit"]
            commit = source.resolve(args.commit or recorded)
            if commit != recorded:
                raise ContractError("--commit {} does not match snapshot manifest source_commit {}".format(
                    args.commit, recorded))
        else:
            commit = source.resolve(args.commit, drift=args.command == "drift")
        if args.command == "update" and args.repo:
            source.require_origin_reachable(commit)
        files = collect(source, commit, config)
        if args.command == "update":
            update_snapshot(commit, files)
            print("update: wrote {} contract files from {}".format(len(files), commit))
            return 0
        problems = check_snapshot(commit, files, compare_commit=args.command == "check")
        if problems:
            prefix = "drift" if args.command == "drift" else "check"
            for problem in problems:
                print("{}: {}".format(prefix, problem), file=sys.stderr)
            return 1
        print("{}: {} contract files match source {}".format(args.command, len(files), commit))
        return 0
    except ContractError as exc:
        print("contract.py: error: {}".format(exc), file=sys.stderr)
        return 2


if __name__ == "__main__":
    sys.exit(main())
