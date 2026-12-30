#!/usr/bin/env python3
"""Check tracked source-file and folder layout limits.

Only paths reported by ``git ls-files`` are considered: untracked files,
including newly created modules, do not count, and no baseline snapshot is
required. Every non-root folder may contain at most seven direct entries
(files or directories), and source files may contain at most 1000 physical
lines. Directories named ``testdata`` or ``generated`` and Go files bearing
the standard generated-code header before their package clause are excluded
from both limits.
"""

from __future__ import annotations

import re
import subprocess
import sys
from pathlib import Path

SOURCE_EXTS = (".go", ".rs", ".ts", ".py", ".sh")
EXCLUDED_DIR_NAMES = frozenset({"testdata", "generated"})
FOLDER_LIMIT = 7
FILE_LIMIT = 1000
GENERATED_GO_HEADER = re.compile(rb"^// Code generated .* DO NOT EDIT\.$")


def git_toplevel() -> Path:
    """Return the repository root containing this script."""
    result = subprocess.run(
        ["git", "rev-parse", "--show-toplevel"],
        cwd=Path(__file__).resolve().parent,
        capture_output=True,
        text=True,
        check=False,
    )
    if result.returncode:
        raise RuntimeError("cannot locate git repository: " + result.stderr.strip())
    return Path(result.stdout.strip())


def git_tracked_files(root: Path) -> list[str]:
    """Return tracked paths in stable, POSIX form."""
    result = subprocess.run(
        ["git", "-C", str(root), "ls-files", "-z"],
        capture_output=True,
        check=False,
    )
    if result.returncode:
        detail = result.stderr.decode("utf-8", "replace").strip()
        raise RuntimeError("git ls-files failed: " + detail)
    return sorted(path for path in result.stdout.decode("utf-8", "surrogateescape").split("\0") if path)


def is_excluded(rel: str) -> bool:
    """Whether a path is inside an excluded directory."""
    return any(part in EXCLUDED_DIR_NAMES for part in rel.split("/")[:-1])


def is_source_file(rel: str) -> bool:
    """Whether the path has a supported source suffix."""
    return rel.endswith(SOURCE_EXTS)


def _go_identifier_end(data: bytes, pos: int) -> int | None:
    """Return the end of a Go identifier beginning at pos, if any."""
    if pos >= len(data):
        return None
    cursor = pos
    while cursor < len(data):
        byte = data[cursor]
        if byte < 0x80:
            char = chr(byte)
            width = 1
        else:
            try:
                char = data[cursor:].decode("utf-8")[0]
            except UnicodeDecodeError:
                break
            width = len(char.encode("utf-8"))
        valid = char == "_" or char.isalpha() or (cursor > pos and char.isdecimal())
        if not valid:
            break
        cursor += width
    return cursor if cursor > pos else None


def _skip_go_trivia(data: bytes, pos: int, find_header: bool = False) -> tuple[int, bool, bool]:
    """Skip Go whitespace and comments, optionally recording a header line.

    The final boolean is false for an unterminated block comment.
    """
    found_header = False
    while pos < len(data):
        if data[pos] in b" \t\r\n":
            pos += 1
        elif data.startswith(b"//", pos):
            end = data.find(b"\n", pos)
            if end < 0:
                end = len(data)
            line = data[pos:end]
            if line.endswith(b"\r"):
                line = line[:-1]
            if find_header and GENERATED_GO_HEADER.fullmatch(line):
                found_header = True
            pos = end
        elif data.startswith(b"/*", pos):
            end = data.find(b"*/", pos + 2)
            if end < 0:
                return len(data), found_header, False
            pos = end + 2
        else:
            break
    return pos, found_header, True


def has_generated_go_header(data: bytes) -> bool:
    """Whether a generated marker occurs in leading comments before package."""
    pos = 3 if data.startswith(b"\xef\xbb\xbf") else 0
    pos, found_header, valid = _skip_go_trivia(data, pos, find_header=True)
    if not valid:
        return False

    package_end = _go_identifier_end(data, pos)
    if package_end is None or data[pos:package_end] != b"package":
        return False

    # The package name completes the package clause. Comments here are after
    # the clause's ``package`` keyword, so they cannot supply its generated tag.
    name_pos, _, valid = _skip_go_trivia(data, package_end)
    if not valid:
        return False
    name_end = _go_identifier_end(data, name_pos)
    if name_end is None or data[name_pos:name_end] in {
        b"break", b"default", b"func", b"interface", b"select", b"case", b"defer",
        b"go", b"map", b"struct", b"chan", b"else", b"goto", b"package", b"switch",
        b"const", b"fallthrough", b"if", b"range", b"type", b"continue", b"for",
        b"import", b"return", b"var",
    }:
        return False
    return found_header


def is_generated_go(root: Path, rel: str) -> bool:
    """Whether a Go file has the standard marker before its package clause."""
    if not rel.endswith(".go"):
        return False
    try:
        data = (root / rel).read_bytes()
    except OSError as exc:
        raise RuntimeError("cannot read tracked file %r: %s" % (rel, exc)) from exc
    return has_generated_go_header(data)


def count_lines(root: Path, rel: str) -> int:
    """Count physical lines, including a nonempty unterminated final line."""
    try:
        data = (root / rel).read_bytes()
    except OSError as exc:
        raise RuntimeError("cannot read tracked file %r: %s" % (rel, exc)) from exc
    return data.count(b"\n") + int(bool(data) and not data.endswith(b"\n"))


def scan(root: Path, tracked_files: list[str]) -> tuple[dict[str, int], dict[str, int]]:
    """Return (direct-entry counts by directory, line counts by source file)."""
    entries: dict[str, set[str]] = {}
    file_lines: dict[str, int] = {}

    for rel in tracked_files:
        if not is_excluded(rel) and is_generated_go(root, rel):
            continue
        parts = rel.split("/")
        excluded = False
        for index, part in enumerate(parts[:-1]):
            parent = "/".join(parts[:index])
            directory = "/".join(parts[: index + 1])
            entries.setdefault(parent, set()).add(directory)
            if part in EXCLUDED_DIR_NAMES:
                excluded = True
                break
        if excluded:
            continue

        parent = "/".join(parts[:-1])
        entries.setdefault(parent, set()).add(rel)
        if is_source_file(rel):
            file_lines[rel] = count_lines(root, rel)

    # The repository root is exempt; every non-root directory with tracked
    # descendants is checked, including directories containing only data.
    dir_counts = {path: len(children) for path, children in entries.items() if path}
    return dir_counts, file_lines


def check(root: Path, tracked_files: list[str]) -> list[str]:
    """Return deterministic descriptions of all layout violations."""
    dirs, files = scan(root, tracked_files)
    errors = [
        "VIOLATION dir %s: %d direct entries (limit %d)"
        % (path, count, FOLDER_LIMIT)
        for path, count in sorted(dirs.items())
        if count > FOLDER_LIMIT
    ]
    errors.extend(
        "VIOLATION file %s: %d lines (limit %d)"
        % (path, count, FILE_LIMIT)
        for path, count in sorted(files.items())
        if count > FILE_LIMIT
    )
    return errors


def main() -> int:
    try:
        root = git_toplevel()
        errors = check(root, git_tracked_files(root))
    except (OSError, RuntimeError) as exc:
        print("layout check: ERROR: %s" % exc, file=sys.stderr)
        return 2
    if errors:
        print("\n".join(errors))
        print("layout check: FAILED (%d violation(s))" % len(errors))
        return 1
    print("layout check: OK")
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
