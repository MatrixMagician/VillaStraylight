#!/bin/bash
# proto-473 control: is the idle-GPU reading a property of the sd.cpp and
# whisper.cpp HIP builds, or of any second ROCm process beside villa-llama?
# Starts a scratch llama-server from the pinned inference image itself with a
# small model, and samples the GPU before and after one completion.
root=${PROTO_ROOT:-$HOME/.cache/villa-proto-473}
models=${VILLA_MODELS:-$HOME/.local/share/villa/models}
image=docker.io/kyuz0/amd-strix-halo-toolboxes@sha256:3893b3e5474b7aaf0c4fab5632527f5fb4eef5c4a9f7e8eed8045fd20fc79bb1
name=proto-473-llama-ctl
port=18479
podman run -d --rm --name $name --device /dev/kfd --device /dev/dri --group-add keep-groups \
  --security-opt seccomp=unconfined --env HSA_OVERRIDE_GFX_VERSION=11.5.1 --env ROCBLAS_USE_HIPBLASLT=1 \
  -p 127.0.0.1:$port:8080 -v "$models":/models:ro,z "$image" \
  llama-server -m /models/Qwen3.5-0.8B-Q4_K_M.gguf -c 4096 --host 0.0.0.0 --port 8080 -ngl 999 >/dev/null || exit 1
for _ in $(seq 1 120); do curl -sf -o /dev/null http://127.0.0.1:$port/health && break; sleep 0.5; done
bash "$(dirname "$0")/idle-sample.sh" "scratch llama-server loaded, before its first request" 8
curl -s -o /dev/null -H 'Content-Type: application/json' \
  -d '{"messages":[{"role":"user","content":"Count from one to twenty in words."}],"max_tokens":120}' \
  http://127.0.0.1:$port/v1/chat/completions
sleep 2
bash "$(dirname "$0")/idle-sample.sh" "scratch llama-server idle, after one completion" 10
podman logs $name 2>&1 | grep -E 'load_tensors: offloaded|ROCm0 model buffer' | head -3
podman stop -t 2 $name >/dev/null
