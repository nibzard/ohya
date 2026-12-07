#!/usr/bin/env python3
"""Test audit/dated_anchors.py on a temporary repository. Usage: python3 audit/test_dated_anchors.py"""
import os
import subprocess
import sys
import tempfile

SCRIPT = os.path.join(os.path.dirname(os.path.abspath(__file__)), "dated_anchors.py")
IDENTITY = ["-c", "user.name=test", "-c", "user.email=test@example.invalid", "-c", "commit.gpgsign=false"]
ENV = dict(os.environ, GIT_CONFIG_NOSYSTEM="1", GIT_CONFIG_GLOBAL="/dev/null")
REPORT = "docs/r.md"
OLD = "[a](../x.go#L1-L2) [b](../x.go#L1-L2) [old/x.go](../old/x.go#L1-L3) [gone](../gone.go#L1)\n" \
      "[f](../y.go#L5) [c](../z.go#L1-L10) [d](../y.go#L9) [n](../x.go#L3) [m](../z.go#L6-L10) [t](../y.go#L1)\n"
NEW = "[a](../x.go#L2-L3) [new](../x.go#L1) [b](../x.go#L1-L2) [x.go](../x.go#L1-L3) [gone](../gone.go#L1)\n" \
      "[f](../y.go#L5) [c](../z.go#L1-L10) [d](../y.go#L9) [n](../x.go#L3) [m](../z.go#L6-L10) [t](../y.go#L1)\n"
SUMMARY = "anchors: 11 | same: 2 | close: 1 | retargeted: 2 | new: 1 | changed: 1 | past_end: 2 | " \
          "past_end_valid_then: 1 | no_lines_at_revision: 1 | missing: 1"
ROWS = ("  line 2 | changed | ../x.go#L1-L2", "  line 2 | missing | ../gone.go#L1", "  line 3 | past_end | ../y.go#L5",
        "  line 3 | past_end | ../y.go#L9 (past the end at the revision too)",
        "  line 3 | no_lines_at_revision | ../x.go#L3")


def git(repo, *args):
    run = subprocess.run(["git", "-C", repo, *IDENTITY, *args], capture_output=True, text=True, env=ENV)
    if run.returncode:
        sys.exit(run.stderr)
    return run.stdout


def commit(repo, files):
    for path, text in files.items():
        target = os.path.join(repo, path)
        if text is None:
            os.remove(target)
            continue
        os.makedirs(os.path.dirname(target), exist_ok=True)
        with open(target, "w") as handle:
            handle.write(text)
    git(repo, "add", "-A")
    git(repo, "commit", "-q", "-m", "state")


def run_script(repo, *args):
    return subprocess.run([sys.executable, SCRIPT, *args], cwd=repo, capture_output=True, text=True)


def main():
    checks = []

    def check(name, ok, out=None):
        checks.append(ok)
        print("%s %s" % ("PASS" if ok else "FAIL", name))
        if not ok and out is not None:
            print(out.stdout + out.stderr)

    with tempfile.TemporaryDirectory() as repo:
        git(repo, "init", "-q")
        ten = "".join("s%d\n" % n for n in range(1, 11))
        commit(repo, {"x.go": "r1\nr2\n", "y.go": "".join("y%d\n" % n for n in range(1, 6)), "z.go": ten,
                      "old/x.go": "o1\no2\no3\n", "gone.go": "g1\n"})
        git(repo, "branch", "cited")
        commit(repo, {REPORT: "# Report\n" + OLD, "docs/empty.md": "# Empty\n", "x.go": "r1\nb2\nr3\n", "y.go": "y1\n"})
        base = git(repo, "rev-parse", "HEAD").strip()
        commit(repo, {REPORT: "# Report\n" + NEW, "docs/empty.md": "# Empty\n[a](../x.go#L1)\n",
                      "z.go": ten.replace("s5\n", "changed\n"), "y.go": "y1", "gone.go": None})

        out = run_script(repo, base, REPORT + "=cited")
        check("exit code 0", out.returncode == 0, out)
        check("summary counts", SUMMARY in out.stdout, out)
        check("shown rows", all(row in out.stdout for row in ROWS) and out.stdout.count("\n  line ") == len(ROWS), out)

        out = run_script(repo, base, "docs/empty.md=cited")
        new_only = "anchors: 1 | same: 0 | close: 0 | retargeted: 0 | new: 1 | changed: 0"
        check("each anchor of a report without anchors at BASE is new",
              out.returncode == 0 and new_only in out.stdout, out)

        out = run_script(repo, base, REPORT + "=no-such-revision")
        check("an unknown revision stops the script", out.returncode == 1 and "rev-parse" in out.stderr, out)

        out = run_script(repo, "1" * 40, REPORT + "=cited")
        check("an unknown BASE stops the script", out.returncode == 1 and "git show" in out.stderr, out)

        out = run_script(repo, base, "docs/none.md=cited")
        check("an unknown report stops the script", out.returncode == 1 and "git show" in out.stderr, out)

    print("ALL PASS" if all(checks) else "FAILED: %d of %d" % (checks.count(False), len(checks)))
    sys.exit(0 if all(checks) else 1)


if __name__ == "__main__":
    main()
