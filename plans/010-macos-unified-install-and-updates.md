# Unified macOS installation and updates (`Ohya.app`)

Status: Proposed (2026-12-08)
Planned against: `caf9443` (post-`v0.9.0`)
Related: [Plan 005: macOS menu bar app](005-macos-menubar.md), [ADR 0017: macOS menu bar app](../docs/adr/0017-macos-menubar-app.md), [Release operations](../docs/release-operations.md)
Priority: P2

## Outcome

On macOS, a user downloads or installs `Ohya.app` once, clicks **Use this Mac** or **Join a hub**, and never thinks separately about `~/.local/bin/ohya`, `launchd` agents, Gatekeeper prompts, or swapping `.dmg` bundles by hand. Updating `Ohya.app` (via Homebrew Cask, `install.sh`, or in-app self-update) upgrades the desktop app, the CLI, the `launchd` capture daemon, and agent integrations cleanly in one step.

Linux and headless macOS hubs keep the standalone CLI installer (`install.sh` and Homebrew formula) unchanged.

## Problem and current state

Today `Ohya.app` already implements half of a single-install lifecycle ([`macos/OhyaMenuBar/README.md`](../macos/OhyaMenuBar/README.md)):

- `Ohya.app/Contents/MacOS/ohya` bundles a universal (`arm64` + `x86_64`) CLI binary built alongside each release (`macos/OhyaMenuBar/scripts/package-app.sh`).
- On first run, **Use this Mac** and **Join a hub** install the bundled CLI to `~/.local/bin/ohya`, write `~/.ohya` state, register detected agents, and start `com.nibzard.ohya`.
- When the bundled `ohya` is newer than the installed copy, the **Status** tab shows an **Update** action that runs the bundled `ohya install`.

Three remaining gaps break the single-install experience:

1. **`Ohya.app` cannot update itself.** Upgrading the menu bar app requires manually downloading `Ohya_vX.Y.Z_macos.dmg`, quitting the app, copying over `/Applications/Ohya.app`, and relaunching.
2. **Ad-hoc signing (`signing=adhoc`) triggers Gatekeeper.** Browser-downloaded DMGs carry `com.apple.quarantine` and show *"Apple could not verify 'Ohya.app' is free of malware"*, requiring manual **System Settings → Privacy & Security → Open Anyway**.
3. **CLI and app upgrades do not stay coordinated.** `install.sh` updates `~/.local/bin/ohya` and restarts `com.nibzard.ohya` while leaving an older `/Applications/Ohya.app` behind; conversely, replacing `/Applications/Ohya.app` leaves the daemon on the old binary until the user opens the popover and clicks **Update**.

## Design principles

- **Keep Linux and headless macOS first-class:** `install.sh` and the standalone CLI formula must never depend on `Ohya.app`.
- **Single Mac binary owner at steady state:** The installed `launchd` service, interactive CLI, and menu bar app must resolve the same `ohya` version without receipt conflicts (`~/.local/bin/ohya` vs `/opt/homebrew/bin/ohya` vs bundled binary).
- **Never ambush the user with a long hub migration:** Auto-syncing the bundled daemon is safe when no SQLite schema migration is needed (including most joined-device updates). When a primary hub upgrade requires a schema backup and migration, prompt explicitly with the expected backup behavior before stopping services.
- **Cryptographic verification everywhere:** Keep `SHA256SUMS` verification, Apple Developer ID notarization, and signed appcast / signature checks intact.

## Phases

### Phase 1 — Zero-infrastructure unified channels (actionable now)

#### 1A. Publish `nibzard/homebrew-tap` (Formula + Cask)

- `scripts/prepare-formula.py` and `scripts/prepare-cask.py` already generate verified `ohya.rb` and `ohya-cask.rb` artifacts during `scripts/release-local.py assemble`.
- Create the public `nibzard/homebrew-tap` repository and extend `.agents/skills/ohya-release/SKILL.md` / `docs/release-operations.md` to push the verified formula and cask alongside each release.
- Update `scripts/prepare-cask.py` so installing the cask exposes `ohya` on `PATH` (for example via `binary "#{appdir}/Ohya.app/Contents/MacOS/ohya"` or documented handoff to `~/.local/bin/ohya` via `ohya setup`) and verify that cask upgrades and `ohya install` receipts do not conflict.
- **Verification:** `brew install --cask nibzard/tap/ohya`, `brew upgrade --cask ohya`, and `ohya doctor` pass cleanly on Apple Silicon and Intel/Rosetta.

#### 1B. Safe automatic CLI/daemon sync from `Ohya.app`

- In `macos/OhyaMenuBar/`, check whether the bundled `ohya` (`Ohya.app/Contents/MacOS/ohya`) is newer than the active installed binary whenever the app launches or reloads status.
- Query `ohya doctor --json` / schema state (or dry-run setup) to classify the upgrade:
  - **Safe upgrade** (no schema migration required on the local DB — true for joined devices and non-schema releases): automatically sync `~/.local/bin/ohya` using the bundled binary (only when `~/.local/bin/ohya` is receipt-managed or absent, preserving non-receipted user binaries) and restart `com.nibzard.ohya`, configurable via a toggle in Settings (default on for bundled updates).
  - **Migration required** (primary hub with pending SQLite migrations): surface a clear prompt/action noting that setup will save a compressed recovery point before upgrading, and run only on explicit click.
- **Verification:** Extend `macos/OhyaMenuBar/Tests/OhyaMenuBarTests/` covering bundled-vs-installed version checks, safe auto-sync gating, migration confirmation gating, and preservation of unmanaged binaries.

#### 1C. Make `install.sh` macOS-app-aware

- Teach `install.sh` an explicit `--with-app` flag (and optionally detect an existing `/Applications/Ohya.app` during interactive upgrades on macOS).
- When updating the app:
  1. Download `Ohya_${version}_macos.dmg` alongside `SHA256SUMS` and verify the exact SHA-256 digest before mounting.
  2. Quit `com.nibzard.ohya.menubar` if running.
  3. Mount read-only with `diskutil image attach --mountOptions nobrowse --readOnly --mountPoint` (falling back to `hdiutil attach` on older builds), stage existing `/Applications/Ohya.app` for rollback, `ditto` the verified `Ohya.app` into `/Applications`, detach cleanly, and relaunch `Ohya.app`.
  4. Restore the previous `/Applications/Ohya.app` if copying fails.
- **Verification:** Add shell / `internal/install` tests verifying `SHA256SUMS` check enforcement, rejection of missing/tampered DMG checksums, and rollback on failure.

### Phase 2 — Apple Developer ID signing and notarization

Prerequisite for seamless browser installs and Phase 3 self-updates.

- Enroll in Apple Developer Program and provision a **Developer ID Application** certificate plus a `notarytool` keychain profile (`ohya-notary` or similar).
- Run `scripts/release-local.py archive` and `scripts/release-local.py app` with `--sign-identity` and `--notary-profile` (the flags and verification logic already exist in `scripts/package.sh` and `macos/OhyaMenuBar/scripts/package-app.sh` and are documented in `docs/release-operations.md#sign-macos-artifacts`).
- Publish notarized CLI archives and stapled `Ohya_vX.Y.Z_macos.dmg` assets in GitHub Releases (`signing=notarized`).
- **Acceptance gate:** Download `Ohya_vX.Y.Z_macos.dmg` in Safari/browser (retaining `com.apple.quarantine`), copy `Ohya.app` to `/Applications`, launch with **zero** Gatekeeper warning or **Open Anyway** step, and confirm `spctl -a -vv /Applications/Ohya.app` reports `accepted` (`Notarized Developer ID`).

### Phase 3 — In-app self-updates inside `Ohya.app`

Requires Phase 2 (signed & notarized app bundles so macOS accepts replaced bundles without breaking code-signing trust).

- Evaluate and choose between:
  1. **Sparkle 2** (recommended standard macOS updater): EdDSA-signed `appcast.xml` generated during release assembly and uploaded as a GitHub Release asset; `SUFeedURL` + `SUPublicEDKey` stamped into `Info.plist`; native "Check for Updates…" menu item, release-notes sheet, background check toggle, and atomic **Restart & Update** flow.
  2. **Minimal zero-dependency Swift updater** (if keeping zero SwiftPM dependencies wins per `MANIFEST.md`/KISS): check GitHub Releases latest tag, verify `Ohya_vX.Y.Z_macos.dmg` against `SHA256SUMS`, verify Apple Developer Team ID via `codesign`, extract/swap via helper, and relaunch.
- Record the updater choice in a short ADR before implementation.
- Connect the post-update relaunch cleanly to **Phase 1B**: clicking **Restart & Update** updates `/Applications/Ohya.app`, and on relaunch `Ohya.app` syncs `~/.local/bin/ohya` and `com.nibzard.ohya` automatically (or prompts cleanly if a local hub migration is pending).
- **Acceptance gate:** Upgrade from `Ohya_vX.Y.Z_macos.dmg` (`N`) to release `N+1` inside the menu bar UI alone — resulting in `Ohya.app`, `~/.local/bin/ohya`, and `com.nibzard.ohya` all running `N+1`, verified by `ohya doctor`.

## Open decisions before implementation

1. **Homebrew Cask CLI ownership (`Phase 1A`):** Should `ohya-cask.rb` expose `binary "#{appdir}/Ohya.app/Contents/MacOS/ohya"` directly in `/opt/homebrew/bin/ohya`, or let `Ohya.app` own `~/.local/bin/ohya` exclusively so CLI and GUI updates never leave two binaries on `PATH`?
2. **`install.sh` default when `/Applications/Ohya.app` exists (`Phase 1C`):** Opt-in `--with-app` only, or update `/Applications/Ohya.app` automatically when detected (with `--no-app` to skip)?
3. **Updater mechanism (`Phase 3`):** Sparkle 2 (industry-standard UX + EdDSA appcast, adds one SwiftPM dependency) vs zero-dependency Swift downloader/verifier.
