#!/usr/bin/env python3
"""Check demo/record.sh without a recording. Usage: python3 -m unittest demo.test_record"""
import re
import shlex
import subprocess
import unittest
from pathlib import Path

HERE = Path(__file__).resolve().parent
SCRIPT = HERE / "record.sh"


def function(text, name):
    match = re.search(r"(?ms)^%s\(\) \{\n(.*?)^\}" % re.escape(name), text)
    return match.group(1) if match else None


def ingest_command(text):
    lines = text.splitlines()
    first = next(n for n, line in enumerate(lines) if line.strip().startswith("ohya ingest"))
    words = []
    for line in lines[first:]:
        words.append(line.rstrip("\\").strip())
        if not line.endswith("\\"):
            break
    return " ".join(words)


class RecordScriptTest(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.text = SCRIPT.read_text()

    def test_the_script_parses(self):
        subprocess.run(["bash", "-n", str(SCRIPT)], check=True)

    def test_an_early_exit_stops_the_scene(self):
        trap = re.search(r"(?m)^trap (\w+) EXIT$", self.text)
        self.assertIsNotNone(trap, "record.sh arms no trap on EXIT")
        body = function(self.text, trap.group(1))
        self.assertIsNotNone(body, "the trap names no function")
        stubs = ('set -euo pipefail\ntmux() { echo "tmux $*"; }\nstop_codex_daemon() { echo "daemon $1"; }\n'
                 'pane=ohya-demo\nwork=/demo\n' + body)
        out = subprocess.run(["bash", "-c", stubs], capture_output=True, text=True, check=True)
        self.assertEqual(out.stdout.splitlines(),
                         ["tmux kill-session -t ohya-demo", "daemon /demo/codex-home"])

    def test_the_demo_hub_reads_the_claude_code_sessions_only(self):
        args = shlex.split(ingest_command(self.text))
        roots = (HERE.parent / "cmd" / "ohya" / "roots.go").read_text()
        flags = ['--' + name for name in re.findall(r'fs\.String\("([a-z]+-(?:root|db))"', roots)]
        self.assertEqual(len(flags), 5)
        for flag in flags:
            self.assertIn(flag, args, flag)
        values = {flag: args[args.index(flag) + 1] for flag in flags}
        self.assertEqual({flag for flag, value in values.items() if value}, {"--claude-root"})


if __name__ == "__main__":
    unittest.main()
