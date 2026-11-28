#!/bin/bash
# proto-473: does a binary built against the devel stage resolve every library in
# the unmodified runtime stage, and which ROCm libraries does it bind?
for b in "$@"; do
  echo "== $b"
  ldd "$b" | grep -c . | sed 's/^/libs: /'
  ldd "$b" | grep 'not found' || echo "not found: none"
  ldd "$b" | grep -E 'amdhip|hipblas|rocblas|libgomp|libomp|libstdc' | awk '{print $1, "->", $3}'
done
cat /usr/local/share/proto-473/*.txt 2>/dev/null | grep -vE '^amdrocm' | sed 's/^/commit: /'
rpm -q libstdc++ libgomp
