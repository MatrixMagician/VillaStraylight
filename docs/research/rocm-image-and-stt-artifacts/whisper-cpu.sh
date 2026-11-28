#!/bin/bash
# proto-473: how much CPU does the whisper-server process burn during one request?
# Reads utime+stime of the container's main process before and after one POST.
# A share well under one core with gpu_busy at 100% names the GPU as the limiter.
# usage: whisper-cpu.sh <audio> <mime> <side:port>...
audio=$1; mime=$2; shift 2
tick=$(getconf CLK_TCK)
cpu() { awk '{print $14 + $15}' "/proc/$1/stat"; }
for sp in "$@"; do
  side=${sp%%:*}; port=${sp##*:}
  pid=$(podman inspect --format '{{.State.Pid}}' "proto-473-stt-$side")
  c0=$(cpu "$pid"); t0=$(date +%s.%N)
  curl -s -o /dev/null --max-time 600 -F "file=@$audio;type=$mime" --form-string response_format=json \
    "http://127.0.0.1:$port/v1/audio/transcriptions"
  t1=$(date +%s.%N); c1=$(cpu "$pid")
  echo "$side wall=$(echo "$t1 - $t0" | bc)s server_cpu=$(echo "scale=2; ($c1 - $c0) / $tick" | bc)s"
done
