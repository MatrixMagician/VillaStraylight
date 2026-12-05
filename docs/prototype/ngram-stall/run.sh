#!/bin/sh
# One trial of the #523 stall sequence against a candidate rocm-10.0 digest: a fresh
# scratch llama-server with villa-llama's rendered flags plus --spec-type ngram-mod,
# then stall.py. Run it with the stack down (`villa down`): it needs port 8080 and
# the GPU. Usage: run.sh <label> <sha256:digest> <model.gguf> [log dir]
set -eu
D="$(cd "$(dirname "$0")" && pwd)"; L=$1; IMG=$2; MF=$3; LOGS=${4:-.}
MDIR="${XDG_DATA_HOME:-$HOME/.local/share}/villa/models"
C=villa-ngram-stall
podman rm -f "$C" >/dev/null 2>&1 || true
podman run -d --name "$C" --device /dev/kfd --device /dev/dri --group-add keep-groups \
  --security-opt seccomp=unconfined -e HSA_OVERRIDE_GFX_VERSION=11.5.1 -e ROCBLAS_USE_HIPBLASLT=1 \
  --env-file "${XDG_CONFIG_HOME:-$HOME/.config}/villa/inference/llama.env" \
  -p 127.0.0.1:8080:8080 -v "$MDIR:/models:ro,z" \
  "docker.io/kyuz0/amd-strix-halo-toolboxes@$IMG" \
  llama-server -m "/models/$MF" -c 131072 --host 0.0.0.0 --port 8080 -ngl 999 -fa 1 --load-mode none -lv 4 \
  --metrics --cache-ram 8192 --jinja --spec-type ngram-mod >/dev/null
i=0
until curl -fsS -o /dev/null http://127.0.0.1:8080/health 2>/dev/null; do
  [ "$(podman inspect -f '{{.State.Running}}' "$C" 2>/dev/null)" = true ] || { echo "RUN $L: the server exited"; podman logs "$C" > "$LOGS/$L.log" 2>&1; exit 2; }
  i=$((i+2)); [ $i -lt 600 ] || { echo "RUN $L: not ready after 600 s"; exit 2; }
  sleep 2
done
podman exec "$C" llama-server --version 2>&1 | head -1
rc=0; python3 -I "$D/stall.py" || rc=$?
podman logs "$C" > "$LOGS/$L.log" 2>&1; podman rm -f "$C" >/dev/null 2>&1
echo "RUN $L rc=$rc"; exit $rc
