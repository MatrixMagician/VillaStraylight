#!/bin/bash
# proto-473: what does the GPU report while nothing is being asked of it?
# Prints the mean and range of gpu_busy_percent and the mean GPU power over N
# one-second samples. usage: idle-sample.sh <label> [seconds]
label=$1; n=${2:-10}
gpu=/sys/class/drm/card1/device
power=$(ls $gpu/hwmon/hwmon*/power1_average 2>/dev/null | head -1)
for _ in $(seq 1 "$n"); do
  echo "$(cat $gpu/gpu_busy_percent) $( [ -n "$power" ] && cat "$power" || echo 0)"
  sleep 1
done | awk -v l="$label" 'BEGIN{min=101} {s+=$1; p+=$2; if($1<min)min=$1; if($1>max)max=$1}
  END{printf "%s: gpu_busy mean=%.0f%% range=%d-%d%%, power mean=%.1f W, n=%d\n", l, s/NR, min, max, p/NR/1e6, NR}'
