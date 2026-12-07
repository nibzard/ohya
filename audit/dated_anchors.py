#!/usr/bin/env python3
"""Compare the line anchors of a dated report with the code that they cited.

Usage: python3 audit/dated_anchors.py <BASE> <REPORT>=<REVISION> [<REPORT>=<REVISION>...]

A line anchor of a report cites lines of a file at the revision that the report
names. The script reads those lines and the same lines at HEAD. It prints one
summary line for each report. The count past_end_valid_then is the number of
anchors that are past the end at HEAD and were valid at the revision. Then the
script prints each anchor that is past the end of its target, has no target at
HEAD, or shows other lines.
The script pairs each anchor of the report at HEAD with an anchor of the report
at BASE: a link with the same text and the same target first, then the other
anchors in document order. A pair with another target is retargeted. An anchor
without a pair is new. The script compares neither with the revision. The
script stops when a revision or the report at BASE does not exist.
"""
import difflib
import posixpath
import re
import subprocess
import sys

LINK = re.compile(r"\[([^\]]*)\]\(([^)\s]+)\)")
SPAN = re.compile(r"^L(\d+)(?:-L(\d+))?$")
KINDS = ("anchors", "same", "close", "retargeted", "new", "changed", "past_end",
         "past_end_valid_then", "no_lines_at_revision", "missing")
SHOWN = ("past_end", "missing", "changed", "no_lines_at_revision")


def git(repo, *args, optional=False):
    run = subprocess.run(["git", "-C", repo, *args], capture_output=True, text=True, errors="replace")
    if run.returncode and not optional:
        sys.exit("git %s failed: %s" % (" ".join(args), run.stderr.strip()))
    return run.stdout if not run.returncode else None


def lines(text):
    return (text or "").splitlines()


def anchors(text):
    return [(name, target) for name, target in LINK.findall(text)
            if SPAN.match(target.partition("#")[2])]


def pair(old_links, new_links):
    rest = list(old_links)
    pairs = []
    for anchor in new_links:
        same = anchor[1:] if anchor[1:] in rest else None
        if same:
            rest.remove(same)
        pairs.append((same, anchor))
    rest = iter(rest)
    return [(old or next(rest, None), anchor) for old, anchor in pairs]


def compare(head_lines, old_lines, first, last):
    if last > len(head_lines):
        return "past_end"
    if last > len(old_lines):
        return "no_lines_at_revision"
    before = [row.strip() for row in old_lines[first - 1:last] if row.strip()]
    after = [row.strip() for row in head_lines[first - 1:last] if row.strip()]
    ratio = difflib.SequenceMatcher(None, before, after).ratio()
    return "same" if before == after else "close" if ratio >= 0.9 else "changed"


def kind_of_anchor(repo, paths, revision, report, target):
    path, _, fragment = target.partition("#")
    resolved = posixpath.normpath(posixpath.join(posixpath.dirname(report), path)) if path else report
    span = SPAN.match(fragment)
    first, last = int(span.group(1)), int(span.group(2) or span.group(1))
    head_lines = lines(git(repo, "show", f"HEAD:{resolved}", optional=True))
    old_lines = lines(git(repo, "show", f"{revision}:{resolved}", optional=True))
    valid_then = last <= len(old_lines)
    if resolved not in paths:
        return "missing", valid_then
    return compare(head_lines, old_lines, first, last), valid_then


def report_counts(repo, base, paths, report, revision):
    git(repo, "rev-parse", "--verify", "--quiet", revision + "^{commit}")
    old_links = anchors(git(repo, "show", f"{base}:{report}"))
    new_links = [(number, name, target)
                 for number, line in enumerate(lines(git(repo, "show", f"HEAD:{report}")), 1)
                 for name, target in anchors(line)]
    counts = dict.fromkeys(KINDS, 0)
    rows = []
    for old, (number, _, target) in pair(old_links, new_links):
        counts["anchors"] += 1
        if old is None:
            counts["new"] += 1
            continue
        if old[1] != target:
            counts["retargeted"] += 1
            continue
        kind, valid_then = kind_of_anchor(repo, paths, revision, report, target)
        counts[kind] += 1
        if kind == "past_end" and valid_then:
            counts["past_end_valid_then"] += 1
        if kind in SHOWN:
            note = " (past the end at the revision too)" if kind == "past_end" and not valid_then else ""
            rows.append("  line %d | %s | %s%s" % (number, kind, target, note))
    return counts, rows


def main():
    base, items = sys.argv[1], sys.argv[2:]
    repo = subprocess.run(["git", "rev-parse", "--show-toplevel"], capture_output=True,
                          text=True, check=True).stdout.strip()
    paths = set(git(repo, "ls-tree", "-r", "--name-only", "HEAD").split("\n"))
    for item in items:
        report, _, revision = item.partition("=")
        counts, rows = report_counts(repo, base, paths, report, revision)
        summary = " | ".join("%s: %d" % (name, value) for name, value in counts.items())
        print("%s at %s | %s" % (report, revision, summary))
        print("\n".join(rows))


if __name__ == "__main__":
    main()
