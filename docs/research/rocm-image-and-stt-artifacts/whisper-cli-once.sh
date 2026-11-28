#!/bin/bash
# proto-473: one whisper-cli transcription per image, load included, with no
# network. Core dumps are switched off for the container (RLIMIT_CORE=1 makes the
# kernel skip a piped core handler), because an untested third-party build that
# crashes would otherwise leave a core dump on the host.
# usage: whisper-cli-once.sh <side> <image> <vulkan|rocm> <whisper-cli-path>
side=$1; image=$2; mode=$3; cli=$4
root=${PROTO_ROOT:-$HOME/.cache/villa-proto-473}
models=${VILLA_MODELS:-$HOME/.local/share/villa/models}
case $mode in
  vulkan) access=(--device /dev/dri) ;;
  rocm)   access=(--device /dev/kfd --device /dev/dri --group-add keep-groups
                  --security-opt seccomp=unconfined
                  --env HSA_OVERRIDE_GFX_VERSION=11.5.1 --env ROCBLAS_USE_HIPBLASLT=1) ;;
esac
log=$root/logs/whisper-cli-$side.log
t0=$(date +%s.%N)
timeout 300 podman run --rm --name "proto-473-wcli-$side" --network none --ulimit core=1:1 "${access[@]}" \
  -v "$models":/models:ro,z -v "$root/audio":/audio:ro,z --entrypoint "$cli" "$image" \
  -m /models/ggml-large-v3-turbo.bin -f /audio/gb0.wav -nt > "$log" 2>&1
rc=$?
t1=$(date +%s.%N)
words=$(grep -vE '^(whisper_|ggml_|system_info|main:|load_backend|  Device|\s*$)' "$log" | wc -w)
echo "$side exit=$rc wall=$(printf '%.1f' "$(echo "$t1 - $t0" | bc)")s transcript_words=$words"
grep -E 'whisper_model_load:.*total size|ggml_cuda_init|ggml_vulkan: 0|Device 0|using .* backend|total time|fault|error' "$log" | cut -c1-170 | head -8
