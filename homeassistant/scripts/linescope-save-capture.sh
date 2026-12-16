#!/bin/sh
# Fetch a linescope capture (WAV from the device) and store it as FLAC.
# Usage: linescope-save-capture.sh <url> <name>   -> media/linescope/<name>.flac (in the config dir, HA's cwd)
# ffmpeg is on HA's PATH (nix); it carries the WAV's INFO tags (gains, trigger offset) into the FLAC.
set -eu
dir=media/linescope
mkdir -p "$dir"
ffmpeg -nostdin -hide_banner -loglevel error -y -i "$1" -c:a flac -compression_level 8 "$dir/$2.flac"
