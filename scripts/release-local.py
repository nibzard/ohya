#!/usr/bin/env python3
import argparse
import hashlib
import os
from pathlib import Path
import re
import shutil
import subprocess
import sys
import tarfile
import tempfile


ROOT = Path(__file__).resolve().parents[1]
ARCHIVES = ("linux-amd64", "darwin-amd64", "darwin-arm64")
APP = "macos-app"


def run(*args, capture=False, env=None):
    return subprocess.run(
        args, cwd=ROOT, check=True, text=True, capture_output=capture, env=env
    ).stdout


def write_once(path, text):
    with path.open("x") as output:
        output.write(text)


def digest(path):
    checksum = hashlib.sha256()
    with path.open("rb") as source:
        for block in iter(lambda: source.read(1024 * 1024), b""):
            checksum.update(block)
    return checksum.hexdigest()


def asset_name(version, target):
    if target == APP:
        return f"Ohya_{version}_macos.dmg"
    return f"ohya_{version}_{target.replace('-', '_')}.tar.gz"


def machine_target():
    system = run("uname", "-s", capture=True).strip().lower()
    machine = run("uname", "-m", capture=True).strip()
    arch = {"x86_64": "amd64", "aarch64": "arm64", "arm64": "arm64"}.get(machine)
    target = f"{system}-{arch}"
    if target not in ARCHIVES:
        raise ValueError(f"unsupported release target {system}/{machine}")
    return target


def execution_mode(target):
    if target == "darwin-amd64":
        probe = subprocess.run(
            ["sysctl", "-in", "sysctl.proc_translated"], check=True,
            text=True, capture_output=True,
        )
        if probe.stdout.strip() == "1":
            return "rosetta"
    return "native"


def candidate(directory, version, revision, target):
    filename = asset_name(version, target)
    asset = directory / filename
    metadata = dict(
        line.split("=", 1)
        for line in (directory / f"candidate.{target}.txt").read_text().splitlines()
    )
    platform, arch = ("darwin", "universal") if target == APP else target.split("-")
    expected = {
        "version": version, "revision": revision, "dirty": "false",
        "platform": platform, "architecture": arch,
    }
    for key, value in expected.items():
        if metadata.get(key) != value:
            raise ValueError(f"{target}: expected {key}={value}")
    checksum = digest(asset)
    manifest = f"{checksum}  {filename}\n"
    if (directory / f"SHA256SUMS.{target}").read_text() != manifest:
        raise ValueError(f"{filename}: checksum mismatch")
    return asset, manifest


def qualify(directory, step, target, manifest):
    write_once(directory / f"{step}.{target}.txt", manifest + f"execution={execution_mode(target)}\n")


def qualified(directory, version, revision, target, step="qualified"):
    asset, manifest = candidate(directory, version, revision, target)
    record = (directory / f"{step}.{target}.txt").read_text()
    modes = ("native", "rosetta") if target == "darwin-amd64" else ("native",)
    if record not in [manifest + f"execution={mode}\n" for mode in modes]:
        raise ValueError(f"{asset.name}: {step} evidence does not match the archive")
    return asset, manifest


def extract_binary(archive, output):
    with tarfile.open(archive, "r:gz") as package:
        member = package.getmember("ohya")
        if not member.isfile():
            raise ValueError(f"{archive.name}: ohya must be a regular file")
        with package.extractfile(member) as source, output.open("xb") as target:
            shutil.copyfileobj(source, target)
    output.chmod(0o700)


def platform_archive(directory, version, revision, signing):
    target = machine_target()
    platform, arch = target.split("-")
    env = os.environ.copy()
    go_target = run("go", "env", "GOHOSTOS", "GOHOSTARCH", "GOOS", "GOARCH", capture=True)
    if go_target.split() != [platform, arch] * 2:
        raise ValueError(f"use the {target} Go toolchain and target")
    if platform == "darwin":
        env["MACOSX_DEPLOYMENT_TARGET"] = "15.0"
    run("scripts/native-install-smoke.sh", "--check-account")
    run("make", "check", env=dict(env, GOFLAGS="-count=1"))
    run("scripts/package.sh", "--version", version, "--out", str(directory), *signing, env=env)
    archive, manifest = candidate(directory, version, revision, target)
    run(
        "go", "test", "-tags", "sqlite_fts5", "./internal/install",
        "-run", "^TestBootstrapRealReleaseArchive$", "-count=1",
        env=dict(env, OHYA_TEST_RELEASE_DIR=str(directory)),
    )
    run("scripts/native-install-smoke.sh", str(archive))
    with tempfile.TemporaryDirectory() as work:
        binary = Path(work) / "ohya"
        extract_binary(archive, binary)
        command = ["otool", "-L"] if platform == "darwin" else ["ldd"]
        libraries = run(*command, str(binary), capture=True)
        if "not found" in libraries:
            raise ValueError(f"{target}: a shared library is missing")
        write_once(directory / f"native-libraries.{target}.txt", libraries)
    qualify(directory, "qualified", target, manifest)


def verify_disk_image(asset, version, revision, work):
    mount = work / "mounted"
    run("hdiutil", "attach", "-nobrowse", "-readonly", "-mountpoint", str(mount), str(asset))
    try:
        bundle = mount / "Ohya.app"
        run("codesign", "--verify", "--strict", "--deep", str(bundle))
        binaries = bundle / "Contents" / "MacOS"
        for binary in (binaries / "OhyaMenuBar", binaries / "ohya"):
            if set(run("lipo", "-archs", str(binary), capture=True).split()) != {"x86_64", "arm64"}:
                raise ValueError(f"{binary.name}: expected a universal executable")
            build = run("vtool", "-show-build", str(binary), capture=True)
            if re.findall(r"^\s*minos\s+(\S+)", build, re.M) != ["15.0"] * 2:
                raise ValueError(f"{binary.name}: expected macOS 15 as the minimum on both slices")
        identity = run(str(binaries / "ohya"), "version", capture=True).split()
        if not {f"version={version}", f"revision={revision[:7]}", "dirty=false"} <= set(identity):
            raise ValueError("the bundled ohya does not match the release identity")
        plist = bundle / "Contents" / "Info.plist"
        app_version = run("plutil", "-extract", "CFBundleShortVersionString", "raw", str(plist), capture=True)
        if app_version.strip() != re.split(r"[-+]", version[1:])[0]:
            raise ValueError("the app version does not match the release")
    finally:
        run("hdiutil", "detach", str(mount))


def app(directory, version, revision, signing):
    target = machine_target()
    if not target.startswith("darwin-") or execution_mode(target) != "native":
        raise ValueError("build the universal app in a native macOS shell")
    arm, _ = qualified(directory, version, revision, "darwin-arm64")
    intel, _ = qualified(directory, version, revision, "darwin-amd64")
    run("make", "check-macos")
    with tempfile.TemporaryDirectory() as scratch:
        work = Path(scratch)
        arm_binary, intel_binary = work / "ohya-arm64", work / "ohya-amd64"
        extract_binary(arm, arm_binary)
        extract_binary(intel, intel_binary)
        run(
            "macos/OhyaMenuBar/scripts/package-app.sh", "--version", version,
            "--ohya-arm64", str(arm_binary), "--ohya-amd64", str(intel_binary),
            "--out", str(directory), *signing,
        )
        asset, manifest = candidate(directory, version, revision, APP)
        verify_disk_image(asset, version, revision, work)
    qualify(directory, "qualified", APP, manifest)


def release_manifest(directory, version, revision):
    for target in ARCHIVES:
        if not (directory / f"native-libraries.{target}.txt").is_file():
            raise ValueError(f"{target}: missing native library report")
    installer = run("git", "show", f"{revision}:install.sh", capture=True)
    if (directory / "install.sh").read_text() != installer.replace("\nversion=\n", f"\nversion={version}\n", 1):
        raise ValueError("install.sh does not match the release's pinned bootstrap")
    return "".join(qualified(directory, version, revision, target)[1] for target in (*ARCHIVES, APP))


def assemble(directory, version, revision):
    manifest = release_manifest(directory, version, revision)
    run("make", "check-packaging")
    for kind, filename in (("formula", "ohya.rb"), ("cask", "ohya-cask.rb")):
        run("python3", f"scripts/prepare-{kind}.py", "--version", version,
            "--artifacts", str(directory), "--output", str(directory / filename))
    write_once(directory / "SHA256SUMS", manifest)


def assembled(directory, version, revision):
    if (directory / "SHA256SUMS").read_text() != release_manifest(directory, version, revision):
        raise ValueError("SHA256SUMS does not match the qualified assets")
    for formula in ("ohya.rb", "ohya-cask.rb"):
        if not (directory / formula).is_file():
            raise ValueError(f"missing assembled {formula}")


def homebrew(directory, version, revision):
    target = machine_target()
    if not target.startswith("darwin-"):
        raise ValueError("run the Homebrew smoke on macOS")
    assembled(directory, version, revision)
    _, manifest = qualified(directory, version, revision, target)
    run("scripts/homebrew-install-smoke.sh", str(directory))
    qualify(directory, "homebrew", target, manifest)


def verify(directory, version, revision):
    assembled(directory, version, revision)
    for target in ("darwin-arm64", "darwin-amd64"):
        qualified(directory, version, revision, target, "homebrew")
    print(f"Verified the local assets and test evidence for {version} at {revision}.")


def main():
    parser = argparse.ArgumentParser(description="Prepare and verify an ohya release on local hosts.")
    parser.add_argument("step", choices=("archive", "app", "assemble", "homebrew", "verify"))
    parser.add_argument("version")
    parser.add_argument("directory", type=Path)
    parser.add_argument("--sign-identity")
    parser.add_argument("--notary-profile")
    args = parser.parse_args()
    if not re.fullmatch(r"v[0-9]+\.[0-9]+\.[0-9]+", args.version):
        parser.error("use a stable release version such as v0.8.6")
    signing = []
    if args.sign_identity or args.notary_profile:
        if args.step not in ("archive", "app") or not (args.sign_identity and args.notary_profile):
            parser.error("archive or app signing requires both signing options")
        signing = ["--sign-identity", args.sign_identity, "--notary-profile", args.notary_profile]
    directory = args.directory.resolve()
    try:
        revision = run("git", "rev-parse", "HEAD", capture=True).strip()
        if run("git", "status", "--porcelain", capture=True):
            raise ValueError("use a clean checkout of the exact release commit")
        if args.step in ("archive", "app"):
            {"archive": platform_archive, "app": app}[args.step](directory, args.version, revision, signing)
        else:
            {"assemble": assemble, "homebrew": homebrew, "verify": verify}[args.step](
                directory, args.version, revision
            )
    except (OSError, ValueError, tarfile.TarError, subprocess.CalledProcessError) as error:
        parser.exit(1, f"release-local: {error}\n")


if __name__ == "__main__":
    main()
