#!/bin/bash
# proto-473: start one scratch whisper-server the way villa-stt is rendered, wait
# for readiness, and record load time, the model-load lines and GTT at ready.
# usage: whisper-up.sh <side> <host-port> <image> <vulkan|rocm|cpu> <entrypoint>
set -u
side=$1; port=$2; image=$3; mode=$4; entry=$5
root=${PROTO_ROOT:-$HOME/.cache/villa-proto-473}
models=${VILLA_MODELS:-$HOME/.local/share/villa/models}
name=proto-473-stt-$side
log=$root/logs/stt-$side
gtt() { cat /sys/class/drm/card1/device/mem_info_gtt_used; }

case $mode in
  vulkan) access=(--device /dev/dri) ;;   # villa-stt renders the device alone
  rocm)   access=(--device /dev/kfd --device /dev/dri --group-add keep-groups
                  --security-opt seccomp=unconfined
                  --env HSA_OVERRIDE_GFX_VERSION=11.5.1 --env ROCBLAS_USE_HIPBLASLT=1) ;;
  cpu)    access=() ;;                     # the negative control: no device at all
  *) echo "unknown mode $mode"; exit 2 ;;
esac

base=$(gtt)
t0=$(date +%s.%N)
podman run -d --rm --name "$name" "${access[@]}" \
  -p 127.0.0.1:$port:8081 -v $models:/models:ro,z \
  --entrypoint "$entry" "$image" \
  -m /models/ggml-large-v3-turbo.bin --host 0.0.0.0 --port 8081 \
  --inference-path /v1/audio/transcriptions --convert >/dev/null || exit 1

ready=no
for _ in $(seq 1 300); do
  if curl -sf -o /dev/null http://127.0.0.1:$port/; then ready=yes; break; fi
  podman container exists "$name" || break
  sleep 0.5
done
t1=$(date +%s.%N)
podman logs "$name" > "$log.start.log" 2>&1
at_ready=$(gtt)
{
  echo "side=$side image=$image mode=$mode"
  echo "ready=$ready load_wall_s=$(echo "$t1 - $t0" | bc)"
  echo "gtt_base=$base gtt_at_ready=$at_ready gtt_delta=$((at_ready - base))"
  grep -E 'whisper_model_load:.*total size|whisper_backend_init_gpu|whisper_init_with_params_no_state: (use gpu|devices)|ggml_vulkan: [0-9]|ggml_cuda_init|Device [0-9]' "$log.start.log"
} | tee "$log.up.txt"
[ "$ready" = yes ]
