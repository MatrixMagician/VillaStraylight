#!/bin/bash
# proto-473: post one audio file to several resident scratch whisper-servers in
# alternating rounds, the way villa's voice proof posts it (multipart, JSON reply).
# Each request is timed on the wall, the transcript is kept, and gpu_busy is
# sampled every 0.1 s for the whole request.
# usage: whisper-gen.sh <label> <audio-file> <mime> <rounds> <side:port>...
set -u
label=$1; audio=$2; mime=$3; rounds=$4; shift 4
root=${PROTO_ROOT:-$HOME/.cache/villa-proto-473}
gpu=/sys/class/drm/card1/device
out=$root/logs/stt-gen.tsv
[ -s "$out" ] || printf 'side\tclip\tround\twall_s\thttp\tbusy_max\tbusy_mean\tload1\ttext\n' > "$out"

for r in $(seq 1 "$rounds"); do
  for sp in "$@"; do
    side=${sp%%:*}; port=${sp##*:}
    samples=$(mktemp -p $root/tmp)
    ( while :; do cat $gpu/gpu_busy_percent; sleep 0.1; done ) > "$samples" &
    sampler=$!
    resp=$root/out/stt-$side-$label-r$r.json
    t0=$(date +%s.%N)
    http=$(curl -s -o "$resp" -w '%{http_code}' --max-time 600 \
      -F "file=@$audio;filename=probe.${audio##*.};type=$mime" \
      --form-string response_format=json \
      http://127.0.0.1:$port/v1/audio/transcriptions)
    t1=$(date +%s.%N)
    kill $sampler 2>/dev/null; wait $sampler 2>/dev/null
    bmax=$(awk 'BEGIN{m=0} $1>m{m=$1} END{print m}' "$samples")
    bmean=$(awk '{s+=$1} END{if(NR) printf "%.0f", s/NR; else print 0}' "$samples")
    rm -f "$samples"
    text=$(python3 -I -c 'import json,sys; print(" ".join(json.load(open(sys.argv[1])).get("text","").split())[:400])' "$resp" 2>/dev/null || head -c 200 "$resp")
    printf '%s\t%s\t%s\t%.2f\t%s\t%s\t%s\t%s\t%s\n' "$side" "$label" "$r" "$(echo "$t1 - $t0" | bc)" \
      "$http" "$bmax" "$bmean" "$(cut -d' ' -f1 /proc/loadavg)" "$text" | tee -a "$out"
  done
done
