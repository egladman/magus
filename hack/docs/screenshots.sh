#!/usr/bin/env bash
# screenshots.sh - regenerate the committed console screenshots.
#
# Run directly with a local Chrome or Chromium. The console treats a loopback
# /console/ URL as a daemon, so mount the static build at the hosted path.
#
#   ./hack/docs/screenshots.sh
#   ./hack/docs/screenshots.sh console-dashboard
set -euo pipefail

repo_root=$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)
cd "$repo_root"

out_dir=assets/screenshots
port=${MAGUS_SHOT_PORT:-8231}

find_chrome() {
  local c
  for c in \
    "${CHROME:-}" \
    "/Applications/Google Chrome.app/Contents/MacOS/Google Chrome" \
    "/Applications/Chromium.app/Contents/MacOS/Chromium" \
    "$(command -v google-chrome || true)" \
    "$(command -v chromium || true)"; do
    [ -n "$c" ] && [ -x "$c" ] && { printf '%s' "$c"; return 0; }
  done
  echo "screenshots: no Chrome or Chromium found. Set CHROME=/path/to/binary." >&2
  return 1
}

# name|path under the served tree|width|height|scale|mobile(0|1)|keys (optional)
#
# The trailing keys field presses its comma-separated list once the app has settled. Five of
# these pictures live behind a keystroke and cannot be reached by a URL: the send box, which is the
# only place magus names the host a write is about to reach; the overview that carries the threads
# the stream has nowhere to put; the diff's one-hunk reading mode; and the dashboard's two modes,
# the presentation board and the work plan.
#
# A key only lands if the app has focus, which is why each of these apps focuses its own
# root once it is ready. A binding added without that comes out here as a silent recapture of the
# resting state.
# The #demo fragment is what each app reads to enter the server-free showcase, so
# these need no server and no workspace.
# Only what the site actually shows. Adding a line here is the whole cost of adding a
# screenshot; committing one nothing references is just weight in the repo.
#
# The -mobile shots are a real phone: 375x812 at 3x with mobile emulation ON, so they carry BOTH
# things that make the console different there - the layout below the shell's 48rem inversion (the
# navigation rail gives way to the launcher grid, the diff's file index collapses to a reopen rail,
# the log waterfall holds its drawn width and scrolls) AND the touch-target sizing, which is keyed
# on (pointer: coarse) rather than on width and so does not follow from a narrow window alone.
#
# Both of those need CDP device emulation; the plain --screenshot flag form cannot express either.
# hack/docs/screenshot.mjs is that driver and explains the two limits it exists to get past.
shots=(
  "console-dashboard|console/dashboard/#demo|1280|820|2|0"
  "console-dashboard-bigpicture|console/dashboard/#demo|1280|820|2|0|b"
  "console-dashboard-plan|console/dashboard/#demo|1280|820|2|0|p"
  "console-graph|console/graph/#demo|1280|820|2|0"
  "console-logs|console/logs/#demo|1280|820|2|0"
  "console-activity|console/activity/#demo|1280|820|2|0"
  "console-diff|console/diff/#demo|1280|820|2|0"
  "console-diff-focus|console/diff/#demo|1280|820|2|0|f"
  "console-diff-send|console/diff/#demo|1280|820|2|0|s"
  "console-diff-overview|console/diff/#demo|1280|820|2|0|Escape"
  "console-diff-mobile|console/diff/#demo|375|812|3|1"
  "console-logs-mobile|console/logs/#demo|375|812|3|1"
  "console-dashboard-mobile|console/dashboard/#demo|375|812|3|1"
)

want=${1:-}

chrome=$(find_chrome)

# ./magus over whatever is on PATH. A released binary can be older than this tree - it
# rejects a magusfile key or module it does not carry yet and fails at workspace load,
# which surfaces here as a confusing "module not found" from inside the assembly step.
magus_bin=magus
[ -x ./magus ] && magus_bin=./magus

echo "==> building the console"
"$magus_bin" run build console --silent

mkdir -p "$out_dir"
scratch=$(mktemp -d "${TMPDIR:-/tmp}/magus-shots.XXXXXX")
cleanup() {
  if [ -n "${server:-}" ]; then kill "$server" 2>/dev/null || true; fi
  rm -rf "$scratch"
}
trap cleanup EXIT
mkdir -p "$scratch/site/magus"
ln -s "$repo_root/console/gen" "$scratch/site/magus/console"
base="http://127.0.0.1:$port/magus"
python3 -m http.server "$port" --bind 127.0.0.1 --directory "$scratch/site" &
server=$!
for _ in $(seq 1 40); do
  kill -0 "$server"
  curl -fsS -o /dev/null "$base/console/" 2>/dev/null && break
  sleep 0.25
done
curl -fsS -o /dev/null "$base/console/"

for shot in "${shots[@]}"; do
  IFS='|' read -r name path w h scale mobile keys <<<"$shot"
  [ -n "$want" ] && [ "$want" != "$name" ] && continue
  label=$([ "$mobile" = 1 ] && echo "mobile" || echo "desktop")
  echo "==> $name  (${w}x${h} @${scale}x, $label${keys:+, keys $keys})"
  MAGUS_SHOT_PROFILE="$scratch/$name" node "$repo_root/hack/docs/screenshot.mjs" \
    "$chrome" "$base/$path" "$out_dir/$name.png" "$w" "$h" "$scale" "$mobile" "${keys:-}"
  [ -s "$out_dir/$name.png" ] || { echo "screenshots: $name produced nothing" >&2; exit 1; }
done

echo "==> wrote:"
ls -la "$out_dir"
