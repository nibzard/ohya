#!/usr/bin/env python3
"""Compare the line anchors of a dated report with the code that they cited.

Usage: python3 audit/dated_anchors.py <BASE> <REPORT>=<REVISION> [<REPORT>=<REVISION>...]

A line anchor of a report cites lines of a file at the revision that the report
names. The script reads those lines and the same lines at HEAD. It prints one
summary line for each report. The count past_end_valid_then is the number of
anchors that are past the end at HEAD and were valid at the revision. Then the
script prints each anchor that is past the end of its target, has no target at
HEAD, or shows other lines.
An anchor whose link differs from every link of the report at BASE counts as
retargeted.
"""
import difflib
import posixpath
import re
import subprocess
import sys

LINK = re.compile(r"\]\(([^)\s]+)\)")
SPAN = re.compile(r"^L(\d+)(?:-L(\d+))?$")
KINDS = ("anchors", "same", "close", "retargeted", "changed", "past_end", "past_end_valid_then",
         "no_lines_at_revision", "missing")


def git(repo, *args):
    return subprocess.run(["git", "-C", repo, *args], capture_output=True, text=True,
                          errors="replace").stdout


def links(text):
    return [t for t in LINK.findall(text) if SPAN.match(t.partition("#")[2])]


def main():
    base, pairs = sys.argv[1], sys.argv[2:]
    repo = subprocess.run(["git", "rev-parse", "--show-toplevel"], capture_output=True,
                          text=True, check=True).stdout.strip()
    paths = set(git(repo, "ls-tree", "-r", "--name-only", "HEAD").split("\n"))
    for pair in pairs:
        report, _, revision = pair.partition("=")
        old_targets = links(git(repo, "show", f"{base}:{report}"))
        counts = dict.fromkeys(KINDS, 0)
        rows = []
        for number, line in enumerate(git(repo, "show", f"HEAD:{report}").split("\n"), 1):
            for target in links(line):
                counts["anchors"] += 1
                path, _, fragment = target.partition("#")
                resolved = posixpath.normpath(posixpath.join(posixpath.dirname(report), path)) if path else report
                span = SPAN.match(fragment)
                first, last = int(span.group(1)), int(span.group(2) or span.group(1))
                head_lines = git(repo, "show", f"HEAD:{resolved}").split("\n")[:-1]
                old_lines = git(repo, "show", f"{revision}:{resolved}").split("\n")[:-1]
                if target in old_targets:
                    old_targets.remove(target)
                else:
                    counts["retargeted"] += 1
                    continue
                valid_then = len(old_lines) >= last
                if resolved not in paths:
                    kind = "missing"
                elif last > len(head_lines):
                    kind = "past_end"
                    counts["past_end_valid_then"] += valid_then
                elif not valid_then or len(head_lines) < first:
                    kind = "no_lines_at_revision"
                else:
                    before = [row.strip() for row in old_lines[first - 1:last] if row.strip()]
                    after = [row.strip() for row in head_lines[first - 1:last] if row.strip()]
                    ratio = difflib.SequenceMatcher(None, before, after).ratio()
                    kind = "same" if before == after else "close" if ratio >= 0.9 else "changed"
                counts[kind] += 1
                if kind in ("past_end", "missing", "changed", "no_lines_at_revision"):
                    note = "" if valid_then else " (past the end at the revision too)"
                    rows.append("  line %d | %s | %s%s" % (number, kind, target, note))
        print("%s at %s | %s" % (report, revision, " | ".join("%s: %d" % item for item in counts.items())))
        print("\n".join(rows))


if __name__ == "__main__":
    main()
