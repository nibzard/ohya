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
import tempfile
import time

args = sys.argv[1:]
if "-cleanup" in args:
    shutil.rmtree("states", ignore_errors=True)
metadir = Path("states")
if "-metadir" in args:
    metadir = Path(args[args.index("-metadir") + 1])
metadir.mkdir(parents=True, exist_ok=True)
run = Path(tempfile.mkdtemp(prefix=time.strftime("%y-%m-%d-%H-%M-%S."), dir=metadir))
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

    def state_link(self, name):
        target = self.root / "disk" / name
        target.mkdir(parents=True)
        (self.root / "states").mkdir(exist_ok=True)
        (self.root / "states" / name).symlink_to(target, target_is_directory=True)
        return target

    def entries(self, keep):
        states = self.root / "states"
        if not states.exists():
            return []
        return sorted(path.relative_to(states).as_posix() for path in states.rglob("*") if keep(path))

    def files(self):
        return self.entries(lambda path: path.is_file() and not path.is_symlink())

    def directories(self):
        return self.entries(lambda path: path.is_dir() and not path.is_symlink())

    def links(self):
        return self.entries(lambda path: path.is_symlink())

    def test_passing_run_leaves_only_what_it_did_not_make(self):
        foreign = self.root / "states" / "Other"
        foreign.mkdir(parents=True)
        (foreign / "index.fp").write_bytes(b"\0")
        (self.root / "states" / "loose.bin").write_bytes(b"\0")
        retired = self.state_link("Retired")
        (retired / "keep.bin").write_bytes(b"\0")
        result = self.run_tlc()
        self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
        self.assertIn("All models checked: no errors.", result.stdout)
        self.assertEqual(self.files(), ["Other/index.fp", "loose.bin"])
        self.assertEqual(self.directories(), ["Other"])
        self.assertEqual(self.links(), ["Retired"])
        self.assertEqual([path.name for path in retired.iterdir()], ["keep.bin"])

    def test_passing_run_keeps_the_link_of_a_configuration(self):
        target = self.state_link("SyncConcurrent")
        leftover = target / "26-12-09-06-09-00.000"
        leftover.mkdir()
        (leftover / "index.fp").write_bytes(b"\0")
        result = self.run_tlc()
        self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
        self.assertEqual(self.links(), ["SyncConcurrent"])
        self.assertEqual(self.directories(), [])
        self.assertEqual(self.files(), [])
        self.assertEqual(list(target.iterdir()), [])

    def test_next_run_removes_what_a_killed_run_left(self):
        result = self.run_tlc("kill")
        self.assertNotEqual(result.returncode, 0)
        leftovers = self.files()
        self.assertEqual(len(leftovers), 1, leftovers)

        result = self.run_tlc()
        self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
        self.assertEqual(self.files(), [])
        self.assertEqual(self.directories(), [])
        self.assertRegex(leftovers[0], r"^SyncConcurrent/[^/]+/index\.fp$")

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
