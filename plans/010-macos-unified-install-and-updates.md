# CLI-first macOS installation and updates

Status: Accepted (2026-12-08)

Related: [Menu bar app](005-macos-menubar.md),
[ADR 0017](../docs/adr/0017-macos-menubar-app.md),
[Release operations](../docs/release-operations.md)

## Outcome

Use Homebrew or the standalone installer for the command-line interface
(CLI). Offer the menu bar app as an optional download. Keep both paths
available without an Apple Developer Program membership.

## Distribution and ownership

- Publish the generated formula to `nibzard/homebrew-tap` after verifying
  the published archives. Homebrew owns the executable. Run `ohya setup`
  after installation or upgrade to configure or restart the services.
- The standalone installer owns its executable in `~/.local/bin` through
  the existing receipt. Use the same install method for upgrades.
- Ship the ad-hoc-signed disk image with the GitHub release. Document
  Apple’s **Open Anyway** flow. The app can use an existing CLI or install
  its bundled CLI on first run. A bundled update applies only to the
  default standalone location and still requires the installer receipt
  checks for an existing executable.

## Explicit bundled updates

The user clicks **Update** to run bundled setup with `--no-migrate`.
Setup checks the existing local database under the setup lock before it
stops services or replaces the executable. It validates the applied
migrations against the bundled migration list. An incompatible schema
produces an error. If a compatible upgrade needs a migration, the app
offers **Back Up and Update**. The second click starts the existing
recovery and migration process.

Check formula installation in the native and Intel macOS shells. Verify
that a pending migration leaves the executable, database, and services
untouched until the user confirms. If service startup fails, display the
setup results, including the recovery outcome.

## Deferred work

Defer the cask, automatic daemon updates, `install.sh --with-app`, and
Sparkle. Revisit warning-free app distribution if the project gains an
eligible publisher. Homebrew casks retain quarantine on downloads.
[Homebrew security](https://docs.brew.sh/Homebrew-Security-and-Supply-Chain)
[Apple fee waivers](https://developer.apple.com/help/account/membership/fee-waivers)
