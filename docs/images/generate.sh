#!/bin/sh
# Redraws the front page's pictures of the card. Run it by hand; no build or test runs it.
# It needs Go, Google Chrome (or CHROME=<a headless Chromium>) and ffmpeg.
#
# The values are the program's own run over a synthetic sunny day (cmd/solcharge/front_page_day_test.go): a moment
# every 15 minutes, each taken at the next decision where every load has a reason of its own, not the passing wait
# for another load's measurement. card.html draws them in ha-card/solcharge-card.js.
set -eu
here=$(cd "$(dirname "$0")" && pwd)
root=$(cd "$here/../.." && pwd)
chrome=${CHROME:-"/Applications/Google Chrome.app/Contents/MacOS/Google Chrome"}
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

(cd "$root" && go test -timeout 600s -count=1 -run '^TestWriteFrontPageDay$' ./cmd/solcharge -args -front-page-day="$work/day.js")
cp "$here/card.html" "$root/ha-card/solcharge-card.js" "$work/"

# shot <frame> <theme> <file>
shot() {
	"$chrome" --headless --disable-gpu --hide-scrollbars --force-device-scale-factor=2 --window-size=512,400 \
		--user-data-dir="$work/profile" --screenshot="$3" "file://$work/card.html?frame=$1&theme=$2" 2>/dev/null
}

# The still: early afternoon (13:30), both loads running.
shot 22 light "$here/card-light.png"
shot 22 dark "$here/card-dark.png"

# The animation: every half hour from 08:30 to 16:30, then 17:30, when the sun is nearly gone. One second each.
n=0
for frame in 2 4 6 8 10 12 14 16 18 20 22 24 26 28 30 32 34 38; do
	shot "$frame" light "$work/$(printf 'step-%02d.png' "$n")"
	n=$((n + 1))
done
ffmpeg -y -loglevel error -framerate 1 -i "$work/step-%02d.png" \
	-vf "scale=768:-1:flags=lanczos,split[a][b];[a]palettegen=stats_mode=full[p];[b][p]paletteuse=dither=none" \
	-loop 0 "$here/day.gif"
