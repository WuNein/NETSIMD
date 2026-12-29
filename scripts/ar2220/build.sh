#!/bin/bash
set -euo pipefail
cd "$(dirname "$0")"
images="${NETSIM_IMAGES_DIR:-$(realpath ../../../images)}"
src=$images/qemu/huaweiar2200-V200R003C00-EmulatedLab/hda.qcow2
out=$images/qemu/x-ar2220-full
mkdir -p "$out" "$images/templates"

tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT

echo "[1/4] Preparing VLAN-aware ar-port-bridge and ar-autoconfig..."
cp ar-autoconfig.sh "$tmp/ar-autoconfig"
chmod 755 "$tmp/ar-autoconfig"
if [ -n "${AR_PORT_BRIDGE_BIN:-}" ] && [ -f "${AR_PORT_BRIDGE_BIN}" ]; then
    echo "      Using prebuilt ar-port-bridge: ${AR_PORT_BRIDGE_BIN}"
    cp "${AR_PORT_BRIDGE_BIN}" "$tmp/ar-port-bridge"
else
    gcc -m32 -O2 -ffreestanding -fno-builtin -nostdlib -fno-stack-protector -fno-pic -no-pie -Wall -Wextra \
        ar-port-bridge.c -o "$tmp/ar-port-bridge"
fi
chmod 755 "$tmp/ar-port-bridge"

echo "[2/4] Extracting ext partition from base AR2200 image..."
cd "$tmp"
qemu-img convert -O raw "$src" disk
read start count < <(sfdisk -d disk | sed -nE 's/^disk1 .*start= *([0-9]+), size= *([0-9]+),.*/\1 \2/p')
dd if=disk of=fs bs=1M skip=$((start*512)) count=$((count*512)) iflag=skip_bytes,count_bytes conv=sparse status=none

echo "[3/4] Injecting new /dev/upload/ar-autoconfig and /dev/upload/ar-port-bridge..."
printf 'rm /dev/upload/ar-autoconfig\nwrite ar-autoconfig /dev/upload/ar-autoconfig\nset_inode_field /dev/upload/ar-autoconfig mode 0100755\nrm /dev/upload/ar-port-bridge\nwrite ar-port-bridge /dev/upload/ar-port-bridge\nset_inode_field /dev/upload/ar-port-bridge mode 0100755\n' | debugfs -w fs
debugfs -R 'dump /dev/upload/ar-autoconfig verify1' fs
cmp ar-autoconfig verify1
debugfs -R 'dump /dev/upload/ar-port-bridge verify2' fs
cmp ar-port-bridge verify2

echo "[4/4] Repacking qcow2 and writing template x-ar2220-full.yml..."
dd if=fs of=disk bs=1M seek=$((start*512)) oflag=seek_bytes conv=notrunc status=none
qemu-img convert -O qcow2 -c disk "$out/hda.qcow2.new"
qemu-img check "$out/hda.qcow2.new"
mv "$out/hda.qcow2.new" "$out/hda.qcow2"

cat > "$images/templates/x-ar2220-full.yml" <<'YAML'
---
type: qemu
vendor: huawei_vrp5
name: AR2220 Full (L3+8FE1GE)
description: "Huawei AR2220 完整版（基于 eNSP V200R003C00）：Slot 0 主板 GE0/0/0~2 + Slot 1 4GEW-T (GE1/0/0~3) + Slot 2 1GEC (GE2/0/0) + Slot 4 8FE1GE (Eth4/0/0~7 + GE4/0/0 二层交换板，原生支持 Vlanif / Trunk / Access)。"
cpulimit: 1
icon: huaweiar.svg
cpu: 2
ram: 512
ethernet: 17
eth_name:
  - GE0/0/0
  - GE0/0/1
  - GE0/0/2
  - GE1/0/0
  - GE1/0/1
  - GE1/0/2
  - GE1/0/3
  - GE2/0/0
  - Eth4/0/0
  - Eth4/0/1
  - Eth4/0/2
  - Eth4/0/3
  - Eth4/0/4
  - Eth4/0/5
  - Eth4/0/6
  - Eth4/0/7
  - GE4/0/0
eth_format: "Port{0}"
console: telnet
qemu_arch: x86_64
qemu_version: 2.12.0
qemu_nic: virtio-net-pci
qemu_options: -machine type=pc,accel=kvm -serial mon:stdio -nographic -no-user-config -nodefaults -rtc base=utc -cpu qemu64
...
YAML
echo "Done -> $out/hda.qcow2"
