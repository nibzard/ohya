#!/bin/sh
set -eu
[ "$#" = 1 ] || { printf 'usage: native-install-smoke.sh ARCHIVE | --check-account\n' >&2; exit 2; }
check_account() {
    case "$(uname -s)" in
        Linux)
            for unit in ohya.service ohya-serve.service ohya-hub.service; do
                load_state=$(systemctl --user show --property=LoadState --value "$unit") || return 1
                [ "$load_state" = not-found ] || return 1
            done
            ;;
        Darwin)
            domain="gui/$(id -u)"
            launchctl print "$domain" >/dev/null 2>&1 || return 1
            for label in com.nibzard.ohya com.nibzard.ohya.serve; do
                plist="$HOME/Library/LaunchAgents/$label.plist"
                [ ! -e "$plist" ] && [ ! -L "$plist" ] || return 1
                if launchctl print "$domain/$label" >/dev/null 2>&1; then return 1; fi
            done
            ;;
        *) return 1 ;;
    esac
}
check_account || {
    printf 'Native smoke needs a logged-in test account without existing ohya services.\n' >&2
    exit 1
}
[ "$1" != --check-account ] || exit 0
archive=$1
work=$(mktemp -d "${TMPDIR:-/tmp}/ohya-native.XXXXXXXX")
mkdir "$work/package" "$work/sessions"
tar -xzf "$archive" -C "$work/package"
ohya="$work/package/ohya"
state="$work/state"
cleanup() {
    result=$?
    trap - EXIT HUP INT TERM
    if "$ohya" uninstall --state "$state" --json; then
        rm -rf "$work"
    else
        printf 'Cleanup incomplete; retained synthetic state at %s\n' "$work" >&2
        exit 1
    fi
    exit "$result"
}
trap cleanup EXIT HUP INT TERM
"$ohya" setup --no-agents --no-modify-path --state "$state" --claude-root "$work/sessions" --codex-root '' --pi-root '' --antigravity-root '' --opencode-db '' --json
cp testdata/claude-code/main-session.jsonl "$work/sessions/session.jsonl"
python3 - "$state/hub.db" "$work/sessions/session.jsonl" <<'PY'
import pathlib
import sqlite3
import sys
import time

database = pathlib.Path(sys.argv[1])
expected = pathlib.Path(sys.argv[2]).stat().st_size
deadline = time.monotonic() + 90
while time.monotonic() < deadline:
    try:
        with sqlite3.connect(database.as_uri() + "?mode=ro", uri=True, timeout=1) as connection:
            count = connection.execute("SELECT count(*) FROM events").fetchone()[0]
            cursor = connection.execute("SELECT max(cursor_bytes) FROM sources").fetchone()[0]
            if count == 16 and cursor == expected:
                print("Native user service imported 16 events and acknowledged the complete source")
                break
    except sqlite3.Error:
        pass
    time.sleep(0.2)
else:
    raise SystemExit("Native user service did not import the synthetic source")
PY
"$ohya" doctor --state "$state" --db "$state/hub.db" --json
