#!/usr/bin/env bash
# One-command HCIE base image verifier & offline builder (rootless).
# Supports precompiled GitHub Release patches (--patch-dir) or compiling from source.
set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
NETSIM_ROOT="$(cd "$SCRIPT_DIR/../.." && pwd)"
IMAGES_DIR="${NETSIM_IMAGES_DIR:-$NETSIM_ROOT/images}"
DATA_DIR="${NETSIM_DATA_DIR:-$NETSIM_ROOT/data}"
PATCH_DIR=""
CHECK_ONLY=0
FORCE=0
ONLY="all"

usage() {
  cat <<'EOF'
Usage: bash scripts/images/prepare_hcie.sh [options]

Options:
  --images-dir DIR   Base images directory containing qemu/ and templates/ (default: $NETSIM_IMAGES_DIR or ./images)
  --data-dir DIR     Runtime data directory for ensp-pod CoW bases (default: $NETSIM_DATA_DIR or ./data)
  --patch-dir DIR    Optional directory extracted from GitHub Release netsim-hcie-patches-linux-amd64.tar.gz
                     (skips GCC/Go compilation when prebuilt patch binaries are present)
  --only TARGET      Build target: all (default), ar2220, s5700, s6700, ne8000, wlan
  --check            Verify presence and SHA-256 of user-supplied base qcow2 images and exit
  --force            Overwrite existing derived images / Pod bases
  -h, --help         Show this help
EOF
}

while [[ $# -gt 0 ]]; do
  case "$1" in
    --images-dir) IMAGES_DIR="$2"; shift 2 ;;
    --data-dir)   DATA_DIR="$2"; shift 2 ;;
    --patch-dir)  PATCH_DIR="$2"; shift 2 ;;
    --only)       ONLY="$2"; shift 2 ;;
    --check)      CHECK_ONLY=1; shift ;;
    --force)      FORCE=1; shift ;;
    -h|--help)    usage; exit 0 ;;
    *) echo "Unknown argument: $1" >&2; usage; exit 2 ;;
  esac
done

IMAGES_DIR="$(realpath -m "$IMAGES_DIR")"
DATA_DIR="$(realpath -m "$DATA_DIR")"
[[ -n "$PATCH_DIR" ]] && PATCH_DIR="$(realpath "$PATCH_DIR")"

# Verified base image SHA-256 table (EmulatedLab reference images)
declare -A EXPECTED_SHA=(
  ["huaweis6700-V600R025C10SPC500-NAC/virtioa.qcow2"]="0557c93a3324a793fde70e7ade784762fd17defbaa94fcae7b2e753094404e26"
  ["huaweis5700-V200R001C00-EmulatedLab/hda.qcow2"]="daeb2360880cd2e291201fbb161577ea9b66d4f13a57344ff661bb1eff5695f7"
  ["huaweiar2200-V200R003C00-EmulatedLab/hda.qcow2"]="11ae10cbdd84ee931d3dbb55b96d37fa7672643e66c2d95d948632ad1dade70f"
  ["huaweine8000-V800R025C10SPC500-EmulatedLab/virtioa.qcow2"]="cd22c19ed5b9e09d678011c8ccefeb0fb5b70f9cd83e11c39befaf9c08fa15dd"
  ["huaweiac-V600R025C10SPC500-EmulatedLab/virtioa.qcow2"]="e626620719b9d0f474b08c61bd64274b0e56a55d84cd1367370bc45731221637"
  ["huaweiap-V600R025C10SPC100-EmulatedLab/virtioa.qcow2"]="cc18dce0d6a8921cb6e86e02f82ab03f83d8258a64fba85ec4718dc506becafd"
  ["x-usg6000v/hda.qcow2"]="2703f584fd94b687f502c4fe4a68b21defd09276ba3b3eb83624d559a5b651ff"
)

ORDERED_KEYS=(
  "huaweis6700-V600R025C10SPC500-NAC/virtioa.qcow2"
  "huaweis5700-V200R001C00-EmulatedLab/hda.qcow2"
  "huaweiar2200-V200R003C00-EmulatedLab/hda.qcow2"
  "huaweine8000-V800R025C10SPC500-EmulatedLab/virtioa.qcow2"
  "huaweiac-V600R025C10SPC500-EmulatedLab/virtioa.qcow2"
  "huaweiap-V600R025C10SPC100-EmulatedLab/virtioa.qcow2"
  "x-usg6000v/hda.qcow2"
)

check_images() {
  echo "=== Checking base images under $IMAGES_DIR/qemu ==="
  local matched=0 mismatched=0 missing=0
  for rel in "${ORDERED_KEYS[@]}"; do
    local f="$IMAGES_DIR/qemu/$rel"
    local want="${EXPECTED_SHA[$rel]}"
    if [[ ! -f "$f" ]]; then
      printf "  [MISSING]  %s\n" "$rel"
      missing=$((missing + 1))
      continue
    fi
    local got
    got="$(sha256sum "$f" | awk '{print $1}')"
    if [[ "$got" == "$want" ]]; then
      printf "  [OK]       %s\n" "$rel"
      matched=$((matched + 1))
    else
      printf "  [MISMATCH] %s\n             want: %s\n             got:  %s\n" "$rel" "$want" "$got"
      mismatched=$((mismatched + 1))
    fi
  done
  echo "Summary: $matched matched, $mismatched mismatched, $missing missing."
  if [[ "$mismatched" -gt 0 ]]; then
    echo "NOTE: Newer upstream EmulatedLab revisions may not match the exact binary hooks"
    echo "      used by huaweis6700 (NAC adapter) or x-s5700-redirect. See scripts/images/README.md."
  fi
}

if [[ "$CHECK_ONLY" -eq 1 ]]; then
  check_images
  exit 0
fi

# Stage prebuilt patch binaries if --patch-dir was supplied
if [[ -n "$PATCH_DIR" ]]; then
  echo "[prepare] Using prebuilt patch directory: $PATCH_DIR"
  if [[ -f "$PATCH_DIR/libhws6700_nac_adapter.so" ]]; then
    mkdir -p "$SCRIPT_DIR/s6700/dist"
    cp "$PATCH_DIR/libhws6700_nac_adapter.so" "$SCRIPT_DIR/s6700/dist/libhws6700_nac_adapter.so"
  fi
  if [[ -f "$PATCH_DIR/libne8k_fastio.so" ]]; then
    mkdir -p "$SCRIPT_DIR/ne8000/dist"
    cp "$PATCH_DIR/libne8k_fastio.so" "$SCRIPT_DIR/ne8000/dist/libne8k_fastio.so"
  fi
  if [[ -f "$PATCH_DIR/ar-port-bridge" ]]; then
    export AR_PORT_BRIDGE_BIN="$PATCH_DIR/ar-port-bridge"
  fi
  if [[ -f "$PATCH_DIR/s5700-redirect-relay" ]]; then
    export S5700_RELAY_BIN="$PATCH_DIR/s5700-redirect-relay"
  fi
fi

export NETSIM_IMAGES_DIR="$IMAGES_DIR"
export NETSIM_DATA_DIR="$DATA_DIR"
export FORCE_REBUILD="$FORCE"

want_target() {
  [[ "$ONLY" == "all" || "$ONLY" == "$1" ]]
}

POD_FORCE_ARG=()
[[ "$FORCE" -eq 1 ]] && POD_FORCE_ARG+=(--force)

if want_target ar2220; then
  if [[ -f "$IMAGES_DIR/qemu/huaweiar2200-V200R003C00-EmulatedLab/hda.qcow2" ]]; then
    echo ""
    echo "=== [1/4] Building x-ar2220-full ==="
    bash "$NETSIM_ROOT/scripts/ar2220/build.sh"
  else
    echo "[skip] ar2220 base image not found under $IMAGES_DIR/qemu"
  fi
fi

if want_target s5700; then
  if [[ -f "$IMAGES_DIR/qemu/huaweis5700-V200R001C00-EmulatedLab/hda.qcow2" ]]; then
    if [[ ! -e "$IMAGES_DIR/qemu/x-s5700-redirect/hda.qcow2" || "$FORCE" -eq 1 ]]; then
      echo ""
      echo "=== [2/4] Building x-s5700-redirect ==="
      bash "$NETSIM_ROOT/scripts/redirect/guest/build.sh"
    else
      echo "[keep] x-s5700-redirect already exists (pass --force to rebuild)"
    fi
  else
    echo "[skip] s5700 base image not found under $IMAGES_DIR/qemu"
  fi
fi

if want_target s6700; then
  if [[ -f "$IMAGES_DIR/qemu/huaweis6700-V600R025C10SPC500-NAC/virtioa.qcow2" ]]; then
    echo ""
    echo "=== [3/4] Building huaweis6700 NAC Pod base ==="
    python3 "$SCRIPT_DIR/ensppod/build_pod_base.py" huaweis6700 \
      --images-dir "$IMAGES_DIR/qemu" --data-dir "$DATA_DIR" "${POD_FORCE_ARG[@]}"
  else
    echo "[skip] huaweis6700 base image not found under $IMAGES_DIR/qemu"
  fi
fi

if want_target ne8000; then
  if [[ -f "$IMAGES_DIR/qemu/huaweine8000-V800R025C10SPC500-EmulatedLab/virtioa.qcow2" ]]; then
    echo ""
    echo "=== [4/4] Building huaweine8000 FastIO + PIC Pod base ==="
    python3 "$SCRIPT_DIR/ensppod/build_pod_base.py" huaweine8000 \
      --images-dir "$IMAGES_DIR/qemu" --data-dir "$DATA_DIR" "${POD_FORCE_ARG[@]}"
  else
    echo "[skip] huaweine8000 base image not found under $IMAGES_DIR/qemu"
  fi
fi

if [[ "$ONLY" == "wlan" ]]; then
  echo ""
  echo "=== Building huaweiwlan (AC+AP shared Pod) base ==="
  python3 "$SCRIPT_DIR/ensppod/build_pod_base.py" huaweiwlan \
    --images-dir "$IMAGES_DIR/qemu" --data-dir "$DATA_DIR" "${POD_FORCE_ARG[@]}"
fi

echo ""
echo "[prepare] Done!"
