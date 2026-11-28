#!/bin/bash
# proto-473: which parts of the ROCm device-access set does the HIP whisper build
# need? Runs whisper-cli on the bundled 11 s sample under four access sets (a fifth, kfd alone, is recorded but no longer run) and
# prints where the model loaded and whether a transcript came back.
models=${VILLA_MODELS:-$HOME/.local/share/villa/models}
image=localhost/proto-473-whisper-rocm:latest
env=(--env HSA_OVERRIDE_GFX_VERSION=11.5.1 --env ROCBLAS_USE_HIPBLASLT=1)
probe() {
  label=$1; shift
  out=$(timeout 120 podman run --rm --name proto-473-access "$@" -v "$models":/models:ro,z \
    --entrypoint /usr/local/bin/whisper-cli "$image" \
    -m /models/ggml-large-v3-turbo.bin -f /usr/local/share/proto-473/jfk.wav 2>&1)
  rc=$?
  echo "== $label (exit $rc)"
  echo "$out" | grep -E 'whisper_model_load:.*total size|ggml_cuda_init|ask not' | cut -c1-150
}
probe "full ROCm set" --device /dev/kfd --device /dev/dri --group-add keep-groups --security-opt seccomp=unconfined "${env[@]}"
probe "no seccomp=unconfined" --device /dev/kfd --device /dev/dri --group-add keep-groups "${env[@]}"
probe "devices only" --device /dev/kfd --device /dev/dri "${env[@]}"
probe "devices only, no HSA or hipBLASLt env" --device /dev/kfd --device /dev/dri
# Not run again: /dev/kfd without /dev/dri does not error. whisper-cli dies with SIGSEGV
# (exit 139) in a libhsa-runtime64 worker thread and leaves a 12 MB core dump on the
# host. The result of the two runs made on 2026-11-28 is in runs/stt-access-probe.txt.
