#!/usr/bin/env bash
# Record the short demo clip live and render it for a phone: demo/out/guard-demo.mp4, H.264, yuv420p,
# faststart, exactly 1080x1350 (4:5), 20 to 30 seconds, no audio. demo/out is ignored by git.
#
#   demo/down.sh && demo/up.sh      # a fresh demo install (the clip's rollback changes api for good)
#   demo/clip/record.sh             # record demo/clip/scenes.sh with asciinema, then render
#   demo/down.sh
#
# RENDER_ONLY=1 renders the last recording again (demo/out/clip/guard-demo.cast) without the cluster.
# Tools: asciinema 2.x (ASCIINEMA), agg (AGG), ffmpeg and ffprobe, a monospace font (JetBrains Mono or
# DejaVu Sans Mono). Nothing is rendered unless scenes.sh got through every check: it writes its PASS
# marker (demo/out/clip/scenes.pass) only then. A recording without it is moved to
# guard-demo.failed.cast, and RENDER_ONLY=1 also requires the marker, so a failed run is never rendered.
#
# Timing: Guard's real waits (the rollout, the 30-second outcome window) show as idle time, which the
# recording caps at IDLE seconds; the reading pauses in scenes.sh print an invisible no-op every quarter
# second and so stay whole. If the result is still longer than TARGET seconds, agg plays it faster
# (--speed). Output is never dropped or reordered. agg ends the GIF at the last change on screen (the
# final pause of scenes.sh prints nothing visible), so the last screen is held for LAST_FRAME seconds.
set -euo pipefail
here="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
# shellcheck source=demo/lib.sh
source "${here}/../lib.sh"

ASCIINEMA="${ASCIINEMA:-asciinema}"
AGG="${AGG:-agg}"
need ffmpeg ffprobe jq awk
command -v "${AGG}" >/dev/null || die "agg not found: set AGG (github.com/asciinema/agg releases)"

# 44 columns at 38 px: about 1048 pixels wide, scaled to 1080, so the text is large on a phone. 15 rows
# hold the longest scene (13 lines); ffmpeg centres the terminal in the 4:5 frame.
COLS=44 ROWS=15
FONT_SIZE=38
IDLE="${IDLE:-0.8}"
TARGET="${TARGET:-24}"    # seconds, the longest the clip should be before the last frame
LAST_FRAME=5             # seconds on the last screen (the audit result and the URL)
WIDTH=1080 HEIGHT=1350

out="${E2E_OUT}/clip"
cast="${out}/guard-demo.cast"
pass="${out}/scenes.pass"
gif="${out}/guard-demo.gif"
mp4="${E2E_OUT}/guard-demo.mp4"
mkdir -p "${out}"

if [[ "${RENDER_ONLY:-0}" != 1 ]]; then
  command -v "${ASCIINEMA}" >/dev/null || die "asciinema not found: set ASCIINEMA (pip install asciinema)"
  rm -f "${pass}" "${out}/guard-demo.failed.cast"
  log "recording ${cast}"
  rec=0
  TERM=xterm-256color CLIP_RECORDING=1 CLIP_PASS_FILE="${pass}" CLIP_COLS="${COLS}" \
    "${ASCIINEMA}" rec --overwrite -q --cols "${COLS}" --rows "${ROWS}" -i "${IDLE}" \
    -c "bash ${here}/scenes.sh" "${cast}" || rec=$?
  if [[ "${rec}" != 0 || "$(cat "${pass}" 2>/dev/null)" != PASS ]]; then
    rm -f "${pass}"
    [[ -e "${cast}" ]] && mv -f "${cast}" "${out}/guard-demo.failed.cast"
    die "scenes.sh did not pass every check (see the end of ${out}/guard-demo.failed.cast);" \
      "nothing rendered"
  fi
fi
[[ -s "${cast}" ]] || die "no recording at ${cast}"
[[ "$(cat "${pass}" 2>/dev/null)" == PASS ]] \
  || die "${cast} has no PASS marker from scenes.sh (${pass}): record again; nothing rendered"

# The length after the idle cap, and the speed that brings it under TARGET seconds.
length="$(jq -s --argjson idle "${IDLE}" '
  [.[1:][] | .[0]] as $t
  | reduce range(0; $t | length) as $i (0; . + ([($t[$i] - (if $i == 0 then 0 else $t[$i - 1] end)), $idle] | min))' \
  "${cast}")"
speed="$(awk -v l="${length}" -v t="${TARGET}" 'BEGIN { s = l / t; if (s < 1) s = 1; printf "%.3f", s }')"
log "recording plays ${length} s after the idle cap; speed ${speed}"

"${AGG}" --font-family "JetBrains Mono,DejaVu Sans Mono" --font-size "${FONT_SIZE}" --line-height 1.4 \
  --theme github-dark --idle-time-limit "${IDLE}" --speed "${speed}" --fps-cap 30 \
  --last-frame-duration "${LAST_FRAME}" --cols "${COLS}" --rows "${ROWS}" "${cast}" "${gif}" >/dev/null

# Pad with the terminal's own background colour (a pixel inside the GIF's margin). The GIF's rounded
# corners are transparent, so 4 pixels of margin are cropped away first.
bg="$(ffmpeg -v error -i "${gif}" -vf 'crop=1:1:12:12' -frames:v 1 -f rawvideo -pix_fmt rgb24 - | od -An -tx1 | tr -d ' \n')"
[[ "${bg}" =~ ^[0-9a-f]{6}$ ]] || die "could not read the background colour of ${gif}"
ffmpeg -v error -y -i "${gif}" -an \
  -vf "crop=iw-8:ih-8:4:4,scale=${WIDTH}:${HEIGHT}:force_original_aspect_ratio=decrease:flags=lanczos,pad=${WIDTH}:${HEIGHT}:(ow-iw)/2:(oh-ih)/2:color=0x${bg},fps=30,format=yuv420p" \
  -c:v libx264 -preset slow -crf 16 -tune animation -movflags +faststart "${mp4}"

# Check what was made.
probe="$(ffprobe -v error -select_streams v:0 -show_entries stream=codec_name,width,height,pix_fmt \
  -show_entries format=duration -of json "${mp4}")"
jq -e --argjson w "${WIDTH}" --argjson h "${HEIGHT}" '
  .streams[0].codec_name == "h264" and .streams[0].width == $w and .streams[0].height == $h
  and .streams[0].pix_fmt == "yuv420p"
  and (.format.duration | tonumber) >= 20 and (.format.duration | tonumber) <= 30' <<<"${probe}" >/dev/null \
  || die "the clip does not have the expected properties: $(jq -c . <<<"${probe}")"
duration="$(jq -r '.format.duration' <<<"${probe}")"

# Stills for a look before posting: five points through the clip.
rm -rf "${out}/frames"
mkdir -p "${out}/frames"
for p in 8 30 52 75 95; do
  t="$(awk -v d="${duration}" -v p="${p}" 'BEGIN { printf "%.2f", d * p / 100 }')"
  ffmpeg -v error -y -ss "${t}" -i "${mp4}" -frames:v 1 "${out}/frames/at-${p}pct.png"
done
log "clip: ${mp4} (${WIDTH}x${HEIGHT}, h264, ${duration} s); stills in ${out}/frames"
