#!/bin/bash
# proto-473: one sd-cli render per image, load included, with no network. Used to
# put a third-party image beside villa's two candidates on the same footing, since
# its sd.cpp predates the server flags villa renders.
# usage: sd-cli-once.sh <side> <image> <vulkan|rocm> <sd-cli-path> [extra sd-cli args...]
side=$1; image=$2; mode=$3; cli=$4; shift 4
root=${PROTO_ROOT:-$HOME/.cache/villa-proto-473}
models=${VILLA_MODELS:-$HOME/.local/share/villa/models}
case $mode in
  vulkan) access=(--device /dev/dri --group-add keep-groups) ;;
  rocm)   access=(--device /dev/kfd --device /dev/dri --group-add keep-groups
                  --security-opt seccomp=unconfined
                  --env HSA_OVERRIDE_GFX_VERSION=11.5.1 --env ROCBLAS_USE_HIPBLASLT=1) ;;
esac
mkdir -p "$root/out/cli"
log=$root/logs/sd-cli-$side.log
t0=$(date +%s.%N)
timeout 600 podman run --rm --name "proto-473-sdcli-$side" --network none "${access[@]}" \
  -v "$models":/models:ro,z -v "$root/out/cli":/out:z --entrypoint "$cli" "$image" \
  --diffusion-model /models/z_image_turbo-Q8_0.gguf \
  --llm /models/Qwen3-4B-Instruct-2507-Q4_K_M.gguf \
  --vae /models/z-image-turbo-ae.safetensors \
  --vae-tiling --diffusion-fa --cfg-scale 1 --steps 8 -W 512 -H 512 -s 42 \
  -p "a red bicycle leaning on a blue wall, photo" -o "/out/$side.png" "$@" > "$log" 2>&1
rc=$?
t1=$(date +%s.%N)
echo "$side exit=$rc wall=$(printf '%.1f' "$(echo "$t1 - $t0" | bc)")s png=$(file -b "$root/out/cli/$side.png" 2>/dev/null | cut -c1-40)"
grep -E 'total params memory size|ggml_cuda_init|ggml_vulkan: 0|Device 0|sampling completed|\[E\]|\[ERROR\]|fault' "$log" | cut -c1-200 | head -8
