#!/usr/bin/env bash
# Build and unit-test the S6730H-V2 NAC dynamic-VLAN LD_PRELOAD adapter offline.
# Outputs: dist/libhws6700_nac_adapter.so (to be baked into /opt/ensp-appliance/adapter.so
# inside the S6730H-V2 Pod base image via scripts/images/ensppod/build_pod_base.py).
set -euo pipefail

HERE="$(cd "$(dirname "$0")" && pwd)"
DIST="${HERE}/dist"
mkdir -p "${DIST}"

echo "[s6700] Compiling libhws6700_nac_adapter.so..."
gcc -O2 -Wall -Werror -shared -fPIC -fno-strict-aliasing \
    "${HERE}/s6700_nac_adapter.c" -ldl -o "${DIST}/libhws6700_nac_adapter.so"

echo "[s6700] Running unit test testdata/nac_vlan.c..."
TEST_BIN="$(mktemp)"
trap 'rm -f "${TEST_BIN}"' EXIT
gcc -O2 -Wall -Werror -fno-strict-aliasing \
    "${HERE}/testdata/nac_vlan.c" -ldl -o "${TEST_BIN}"
"${TEST_BIN}"

echo "[s6700] OK -> ${DIST}/libhws6700_nac_adapter.so ($(stat -c%s "${DIST}/libhws6700_nac_adapter.so") bytes)"
