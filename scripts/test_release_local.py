#!/usr/bin/env python3
import importlib.util
from pathlib import Path
import tempfile
import unittest
from unittest.mock import patch


spec = importlib.util.spec_from_file_location(
    "release_local", Path(__file__).with_name("release-local.py"),
)
release = importlib.util.module_from_spec(spec)
spec.loader.exec_module(release)

VERSION = "v0.8.6"
REVISION = "a" * 40


class LocalReleaseTest(unittest.TestCase):
    def setUp(self):
        temporary = tempfile.TemporaryDirectory()
        self.addCleanup(temporary.cleanup)
        self.directory = Path(temporary.name)
        self.manifests = {}
        for target in (*release.ARCHIVES, release.APP):
            platform, architecture = (
                ("darwin", "universal") if target == release.APP else target.split("-")
            )
            asset = self.directory / release.asset_name(VERSION, target)
            asset.write_bytes(target.encode())
            manifest = f"{release.digest(asset)}  {asset.name}\n"
            self.manifests[target] = manifest
            self.write(f"SHA256SUMS.{target}", manifest)
            self.write(
                f"candidate.{target}.txt",
                f"version={VERSION}\nrevision={REVISION}\ndirty=false\n"
                f"platform={platform}\narchitecture={architecture}\n",
            )
            mode = "rosetta" if target == "darwin-amd64" else "native"
            self.write(f"qualified.{target}.txt", manifest + f"execution={mode}\n")
            if target != release.APP:
                self.write(f"native-libraries.{target}.txt", "fixture\n")
        installer = patch.object(release, "run", return_value="#!/bin/sh\nversion=\n")
        installer.start()
        self.addCleanup(installer.stop)
        self.write("install.sh", f"#!/bin/sh\nversion={VERSION}\n")
        self.write("SHA256SUMS", "".join(self.manifests.values()))
        self.write("ohya.rb", "fixture")
        self.write("ohya-cask.rb", "fixture")

    def write(self, name, contents):
        (self.directory / name).write_text(contents)

    def test_verify_requires_evidence_from_both_homebrew_architectures(self):
        self.write("homebrew.darwin-arm64.txt", self.manifests["darwin-arm64"] + "execution=native\n")
        with self.assertRaises(FileNotFoundError):
            release.verify(self.directory, VERSION, REVISION)
        self.write("homebrew.darwin-amd64.txt", self.manifests["darwin-amd64"] + "execution=rosetta\n")
        release.verify(self.directory, VERSION, REVISION)

    def test_rejects_artifact_from_another_commit(self):
        metadata = self.directory / "candidate.darwin-amd64.txt"
        metadata.write_text(metadata.read_text().replace(REVISION, "b" * 40))
        with self.assertRaisesRegex(ValueError, "expected revision="):
            release.release_manifest(self.directory, VERSION, REVISION)

    def test_rejects_modified_archive_even_with_updated_checksum(self):
        target = "linux-amd64"
        asset = self.directory / release.asset_name(VERSION, target)
        asset.write_bytes(b"modified")
        with self.assertRaisesRegex(ValueError, "checksum mismatch"):
            release.release_manifest(self.directory, VERSION, REVISION)
        self.write(f"SHA256SUMS.{target}", f"{release.digest(asset)}  {asset.name}\n")
        with self.assertRaisesRegex(ValueError, "evidence does not match"):
            release.release_manifest(self.directory, VERSION, REVISION)

    def test_rejects_wrong_pinned_installer(self):
        self.write("install.sh", "#!/bin/sh\nversion=v0.8.5\n")
        with self.assertRaisesRegex(ValueError, "pinned bootstrap"):
            release.release_manifest(self.directory, VERSION, REVISION)


if __name__ == "__main__":
    unittest.main()
