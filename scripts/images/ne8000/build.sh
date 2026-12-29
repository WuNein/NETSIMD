#!/usr/bin/env bash
# Build NE8000 FastIO event-driven libpcap shim offline.
# Outputs: dist/libne8k_fastio.so (compatible with GLIBC 2.2.5+ inside eNSP Pro NE8000 containers).
set -euo pipefail

HERE="$(cd "$(dirname "$0")" && pwd)"
DIST="${HERE}/dist"
mkdir -p "${DIST}"

echo "[ne8000] Compiling libne8k_fastio.so..."
gcc -O2 -Wall -shared -fPIC \
    "${HERE}/ne8k_fastio.c" -ldl -o "${DIST}/libne8k_fastio.so"

echo "[ne8000] OK -> ${DIST}/libne8k_fastio.so ($(stat -c%s "${DIST}/libne8k_fastio.so") bytes)"
