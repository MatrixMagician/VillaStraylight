#!/bin/bash
# proto-473: save each named scratch container's full log, then stop it. Only
# containers whose name starts with proto-473- are touched.
# usage: down.sh <container-name>...
root=${PROTO_ROOT:-$HOME/.cache/villa-proto-473}
for name in "$@"; do
  case $name in proto-473-*) ;; *) echo "refusing $name"; continue ;; esac
  podman logs "$name" > "$root/logs/${name#proto-473-}.final.log" 2>&1
  podman stop -t 2 "$name" >/dev/null 2>&1 && echo "stopped $name"
done
