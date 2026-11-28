#!/bin/bash
# proto-473: drive villa's image-proof request against several resident scratch
# sd-servers in alternating rounds (A, B, C, A, B, C, ...), so host noise lands on
# every side alike. Each request is timed on the wall, its PNG is saved and
# checked, and GTT and gpu_busy are sampled every 0.25 s for the whole request.
# usage: sd-gen.sh <side-px> <rounds> <side:port>...
set -u
px=$1; rounds=$2; shift 2
root=${PROTO_ROOT:-$HOME/.cache/villa-proto-473}
gpu=/sys/class/drm/card1/device
body=$(printf '{"prompt":"a red bicycle leaning on a blue wall, photo","seed":42,"steps":8,"cfg_scale":1,"width":%d,"height":%d,"batch_size":1}' "$px" "$px")
out=$root/logs/sd-gen-$px.tsv
[ -s "$out" ] || printf 'side\tpx\tround\twall_s\thttp\tpng_bytes\tpng_dims\tgtt_before\tgtt_peak\tbusy_max\tbusy_mean\tload1\n' > "$out"

for r in $(seq 1 "$rounds"); do
  for sp in "$@"; do
    side=${sp%%:*}; port=${sp##*:}
    samples=$(mktemp -p $root/tmp)
    ( while :; do echo "$(cat $gpu/mem_info_gtt_used) $(cat $gpu/gpu_busy_percent)"; sleep 0.25; done ) > "$samples" &
    sampler=$!
    resp=$root/out/sd-$side-$px-r$r.json
    t0=$(date +%s.%N)
    http=$(curl -s -o "$resp" -w '%{http_code}' -X POST -H 'Content-Type: application/json' \
      --max-time 900 -d "$body" http://127.0.0.1:$port/sdapi/v1/txt2img)
    t1=$(date +%s.%N)
    kill $sampler 2>/dev/null; wait $sampler 2>/dev/null
    png=$root/out/sd-$side-$px-r$r.png
    python3 -I -c 'import json,sys,base64; d=json.load(open(sys.argv[1])); open(sys.argv[2],"wb").write(base64.b64decode(d["images"][0]))' "$resp" "$png" 2>/dev/null
    rm -f "$resp"
    bytes=$(stat -c %s "$png" 2>/dev/null || echo 0)
    dims=$(file -b "$png" 2>/dev/null | grep -oE '[0-9]+ x [0-9]+' | tr -d ' ' || echo -)
    g0=$(head -1 "$samples" | cut -d" " -f1)
    peak=$(awk 'BEGIN{m=0} $1>m{m=$1} END{print m}' "$samples")
    bmax=$(awk 'BEGIN{m=0} $2>m{m=$2} END{print m}' "$samples")
    bmean=$(awk '{s+=$2} END{if(NR) printf "%.0f", s/NR; else print 0}' "$samples")
    rm -f "$samples"
    printf '%s\t%s\t%s\t%.2f\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\n' "$side" "$px" "$r" "$(echo "$t1 - $t0" | bc)" \
      "$http" "$bytes" "${dims:--}" "$g0" "$peak" "$bmax" "$bmean" "$(cut -d' ' -f1 /proc/loadavg)" | tee -a "$out"
  done
done
