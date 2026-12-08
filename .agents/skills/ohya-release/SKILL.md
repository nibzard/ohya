---
name: ohya-release
description: Qualify, publish, and install an ohya release from local development hosts.
---

# ohya release runbook

Read [release operations](../../../docs/release-operations.md). Use one
exact source commit for all release evidence. GitHub hosts the source,
tags, and published bytes. Its optional Linux workflow is independent of
release qualification.

## 1. Prepare

- Choose a version. Record the shipped schema in DB.md and in
  `releasedSchemas` in `internal/store/migrate_released_test.go`.
- Start from clean `main` in sync with `origin/main`. Check out that
  exact revision on the local release hosts and fetch the existing tags.
- Keep the artifacts outside the source checkout. Run `make check-race`
  and `make tla` once locally. Read the exit status of each command.

## 2. Qualify the exact bytes

Run the following on an Ubuntu 22.04 amd64 development system and in both
the Apple Silicon and Intel macOS shells. Use a logged-in test account
without an ohya service. For the Intel shell on Apple Silicon, use
Rosetta with the amd64 Go toolchain and Homebrew.

```sh
python3 scripts/release-local.py archive "$version" "$artifacts"
```

Collect the three qualified outputs into one directory. On the Mac, run
the app and assembly commands in the native shell. Run the Homebrew
command in each shell. Run `verify` after both Homebrew tests pass.

```sh
python3 scripts/release-local.py app "$version" "$artifacts"
python3 scripts/release-local.py assemble "$version" "$artifacts"
python3 scripts/release-local.py homebrew "$version" "$artifacts"
python3 scripts/release-local.py verify "$version" "$artifacts"
```

Inspect the library reports and run the first-use checks in the release
operations guide. State any approved evidence limits in the release
notes. Record that Intel tests ran through Rosetta when applicable.
Describe signing status and the **Open Anyway** step for an ad-hoc app.

## 3. Publish

Publication requires explicit user approval. Set `revision` to the full
qualified source commit and `notes` to the path to the release notes.
Use the exact qualified files from the verified artifact directory.

```sh
git tag -a "$version" -m "$version" "$revision"
git push origin "$version"
gh release create "$version" --repo nibzard/ohya --verify-tag --latest \
  --title "$version" --notes-file "$notes" \
  "$artifacts/ohya_${version}_darwin_amd64.tar.gz" \
  "$artifacts/ohya_${version}_darwin_arm64.tar.gz" \
  "$artifacts/ohya_${version}_linux_amd64.tar.gz" \
  "$artifacts/Ohya_${version}_macos.dmg" \
  "$artifacts/SHA256SUMS" "$artifacts/install.sh"
```

The six release assets exclude the draft formula and cask. Download the
published files and compare their hashes with the qualified files.
Confirm that the latest release resolves to the new tag. Update
`Formula/ohya.rb` in `nibzard/homebrew-tap` with the exact qualified
formula and verify the published file. Keep the draft cask local.

## 4. Install and record

When installation is requested, run the published installer in the
current topology. On a hub, pass `--hub --json` and keep the JSON private
because it can contain a join code. Verify the installed version, schema,
service readiness, and `ohya doctor`. Report health findings individually.

Record results and open verification limits in `docs/release-operations.md`
and `NOTES.md`. Correct any stale version claims in the README. Commit the
records locally. Push the record commit only with approval.
