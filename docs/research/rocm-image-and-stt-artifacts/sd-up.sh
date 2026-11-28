#!/bin/bash
# proto-473: start one scratch sd-server the way villa-image is rendered, wait for
# readiness, and record load time, the placement line and GTT at ready.
# usage: sd-up.sh <side> <host-port> <image> <vulkan|rocm> <device-token> <entrypoint>
set -u
side=$1; port=$2; image=$3; mode=$4; dev=$5; entry=$6
root=${PROTO_ROOT:-$HOME/.cache/villa-proto-473}
models=${VILLA_MODELS:-$HOME/.local/share/villa/models}
name=proto-473-sd-$side
log=$root/logs/sd-$side
gtt() { cat /sys/class/drm/card1/device/mem_info_gtt_used; }

case $mode in
  vulkan) access=(--device /dev/dri --group-add keep-groups) ;;
  rocm)   access=(--device /dev/kfd --device /dev/dri --group-add keep-groups
                  --security-opt seccomp=unconfined
                  --env HSA_OVERRIDE_GFX_VERSION=11.5.1 --env ROCBLAS_USE_HIPBLASLT=1) ;;
  *) echo "unknown mode $mode"; exit 2 ;;
esac

base=$(gtt)
t0=$(date +%s.%N)
podman run -d --rm --name "$name" "${access[@]}" \
  -p 127.0.0.1:$port:1234 -v $models:/models:ro,z \
  --entrypoint "$entry" "$image" \
  --listen-ip 0.0.0.0 --listen-port 1234 \
  --diffusion-model /models/z_image_turbo-Q8_0.gguf \
  --llm /models/Qwen3-4B-Instruct-2507-Q4_K_M.gguf \
  --vae /models/z-image-turbo-ae.safetensors \
  --backend "$dev" --params-backend "$dev" \
  --eager-load --vae-tiling --diffusion-fa \
  --cfg-scale 1 --steps 8 -W 1024 -H 1024 >/dev/null || exit 1

ready=no
for _ in $(seq 1 600); do
  if curl -sf -o /dev/null http://127.0.0.1:$port/sdapi/v1/options; then ready=yes; break; fi
  podman container exists "$name" || break
  sleep 1
done
t1=$(date +%s.%N)
podman logs "$name" > "$log.start.log" 2>&1
at_ready=$(gtt)
{
  echo "side=$side image=$image mode=$mode device=$dev"
  echo "ready=$ready load_wall_s=$(echo "$t1 - $t0" | bc)"
  echo "gtt_base=$base gtt_at_ready=$at_ready gtt_delta=$((at_ready - base))"
  grep -E 'total params memory size' "$log.start.log" | tail -1
} | tee "$log.up.txt"
[ "$ready" = yes ]
