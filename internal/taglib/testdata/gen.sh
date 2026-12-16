#!/usr/bin/env bash
# Regenerates the zt-* fixtures (each ≤ 100 KB) with ffmpeg and mutagen. Output is committed; tests
# never run this. Bit-exact flags and sine sources keep the bytes stable for a given ffmpeg build
# (made with ffmpeg 9.0.2 and mutagen 1.48.1). Usage: PYTHON=<python with mutagen> ./gen.sh
set -euo pipefail
cd "$(dirname "${BASH_SOURCE[0]}")"
FFMPEG="${FFMPEG:-ffmpeg}"
PYTHON="${PYTHON:-python3}"
tmp="$(mktemp -d)"
trap 'rm -rf "$tmp"' EXIT

ff() { "$FFMPEG" -hide_banner -loglevel error -y "$@"; }
bitexact=(-fflags +bitexact -flags:a +bitexact -map_metadata -1)
tone=(-f lavfi -i "sine=frequency=440:sample_rate=22050:duration=6")

# Chapters and junk tags the replace tests must remove.
cat >"$tmp/meta.txt" <<'EOF'
;FFMETADATA1
title=Junk Title
artist=Junk Artist
comment=Ripped by someone
[CHAPTER]
TIMEBASE=1/1000
START=0
END=2000
title=Opening
[CHAPTER]
TIMEBASE=1/1000
START=2000
END=4000
title=Middle
[CHAPTER]
TIMEBASE=1/1000
START=4000
END=6000
title=End
EOF

ff -f lavfi -i "testsrc=size=64x64:rate=1:duration=1" -frames:v 1 -fflags +bitexact zt-cover.jpg
ff -f lavfi -i "testsrc=size=64x64:rate=1:duration=1" -frames:v 1 -fflags +bitexact zt-cover.png

# M4B, AAC, moov after mdat (ffmpeg's default), QT + Nero chapters.
ff "${tone[@]}" -i "$tmp/meta.txt" -map 0:a -map_chapters 1 -map_metadata 1 -c:a aac -b:a 24k -ac 1 \
	-fflags +bitexact -flags:a +bitexact -f mp4 zt-aac.m4b
# Same with moov before mdat (faststart).
ff -i zt-aac.m4b -map 0:a -c copy -map_chapters 0 -fflags +bitexact -movflags +faststart -f mp4 zt-faststart.m4b
# Fragmented.
ff "${tone[@]}" -c:a aac -b:a 24k -ac 1 "${bitexact[@]}" -movflags +frag_keyframe+empty_moov -f mp4 zt-frag.m4a
# mdta metadata.
ff "${tone[@]}" -c:a aac -b:a 24k -ac 1 -fflags +bitexact -flags:a +bitexact -metadata title=mdta \
	-movflags +use_metadata_tags -f mp4 zt-mdta.m4a
# E-AC-3 (Dolby files take the TagLib path).
ff -f lavfi -i "sine=frequency=440:sample_rate=48000:duration=2" -c:a eac3 -b:a 32k -ac 1 "${bitexact[@]}" -f mp4 zt-eac3.m4b

# MP3 with ID3v2.3, then an APEv2 tag, then ID3v1 at the very end (zentag strips ID3v1 and APE).
ff "${tone[@]}" -c:a libmp3lame -b:a 32k -ac 1 "${bitexact[@]}" -id3v2_version 3 \
	-metadata title="Junk Title" -metadata artist="Junk Artist" -metadata comment="Ripped by someone" zt.mp3
"$PYTHON" -I -c '
import sys
from mutagen.apev2 import APEv2
from mutagen.id3 import ID3
t = APEv2()
t["Title"] = "APE Junk"
t.save(sys.argv[1])
ID3(sys.argv[1]).save(v1=2, v2_version=3)
' zt.mp3

# FLAC 16/22.05 with Vorbis comments, a seektable, padding and a picture block.
ff "${tone[@]}" -c:a flac -sample_fmt s16 -ac 1 "${bitexact[@]}" -metadata TITLE="Junk Title" \
	-metadata ARTIST="Junk Artist" "$tmp/plain.flac"
ff -i "$tmp/plain.flac" -i zt-cover.jpg -map 0 -map 1 -c copy -disposition:v attached_pic \
	-fflags +bitexact zt.flac

ls -l zt*
