#!/usr/bin/env python3
from pathlib import Path
import os
import shutil
import subprocess
import tempfile
import unittest

TLA = Path(__file__).resolve().parent.parent / "tla"

FAKE_TLC = r"""#!/usr/bin/env python3
from pathlib import Path
import os
import shutil
import sys

args = sys.argv[1:]
parent = Path("states")
if "-metadir" in args:
    parent = Path(args[args.index("-metadir") + 1])
parent.mkdir(parents=True, exist_ok=True)
if "-cleanup" in args:
    for entry in parent.iterdir():
        if entry.is_dir():
            shutil.rmtree(entry)
run = parent / f"run-{os.getpid()}"
run.mkdir()
(run / "index.fp").write_bytes(b"\0" * 4096)
ending = os.environ.get("FAKE_TLC_ENDING", "pass")
if ending == "kill":
    os.kill(os.getpid(), 9)
if ending == "fail":
    sys.exit(1)
shutil.rmtree(run)
"""


class RunTlcTest(unittest.TestCase):
    def setUp(self):
        temporary = tempfile.TemporaryDirectory()
        self.addCleanup(temporary.cleanup)
        self.root = Path(temporary.name)
        shutil.copy(TLA / "run-tlc.sh", self.root / "run-tlc.sh")
        (self.root / "vendor").mkdir()
        jar = TLA / "vendor" / "tla2tools-1.8.0.jar"
        shutil.copy(jar, self.root / "vendor" / jar.name)
        fake = self.root / "java"
        fake.write_text(FAKE_TLC)
        fake.chmod(0o755)
        self.env = dict(os.environ, PATH=f"{self.root}{os.pathsep}{os.environ['PATH']}")

    def run_tlc(self, ending="pass"):
        env = dict(self.env, FAKE_TLC_ENDING=ending)
        return subprocess.run(["./run-tlc.sh"], cwd=self.root, env=env, capture_output=True, text=True)

    def directories(self):
        states = self.root / "states"
        if not states.exists():
            return []
        return sorted(path.relative_to(states).as_posix() for path in states.rglob("*") if path.is_dir())

    def files(self):
        states = self.root / "states"
        if not states.exists():
            return []
        return sorted(path.relative_to(states).as_posix() for path in states.rglob("*") if path.is_file())

    def test_passing_run_leaves_only_what_it_did_not_make(self):
        foreign = self.root / "states" / "Other"
        foreign.mkdir(parents=True)
        (foreign / "index.fp").write_bytes(b"\0")
        (self.root / "states" / "loose.bin").write_bytes(b"\0")
        result = self.run_tlc()
        self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
        self.assertIn("All models checked: no errors.", result.stdout)
        self.assertEqual(self.files(), ["Other/index.fp", "loose.bin"])
        self.assertEqual(self.directories(), ["Other"])

    def test_next_run_removes_what_a_killed_run_left(self):
        result = self.run_tlc("kill")
        self.assertNotEqual(result.returncode, 0)
        leftovers = self.files()
        self.assertEqual(len(leftovers), 1, leftovers)

        result = self.run_tlc()
        self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
        self.assertEqual(self.files(), [])
        self.assertEqual(self.directories(), [])
        self.assertRegex(leftovers[0], r"^SyncConcurrent/run-[^/]+/index\.fp$")

    def test_next_run_removes_what_a_failing_run_left(self):
        result = self.run_tlc("fail")
        self.assertEqual(result.returncode, 1, result.stdout + result.stderr)
        self.assertEqual(len(self.files()), 1, self.files())
        self.assertNotIn("All models checked", result.stdout)

        result = self.run_tlc()
        self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
        self.assertEqual(self.files(), [])
        self.assertEqual(self.directories(), [])


if __name__ == "__main__":
    unittest.main()
