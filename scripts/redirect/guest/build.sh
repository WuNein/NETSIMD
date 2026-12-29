#!/bin/bash
set -euo pipefail
cd "$(dirname "$0")"
images=$(realpath ../../../../images)
src=$images/qemu/huaweis5700-V200R001C00-EmulatedLab/hda.qcow2
out=$images/qemu/x-s5700-redirect
test ! -e "$out/hda.qcow2"
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
GOARCH=386 CGO_ENABLED=0 go build -ldflags='-s -w' -o "$tmp/relay" .
cd "$tmp"
qemu-img convert -O raw "$src" disk
read start count < <(sfdisk -d disk | sed -nE 's/^disk1 .*start= *([0-9]+), size= *([0-9]+),.*/\1 \2/p')
dd if=disk of=fs bs=1M skip=$((start*512)) count=$((count*512)) iflag=skip_bytes,count_bytes conv=sparse status=none
debugfs -R 'dump /boot/core.gz core.gz' fs
gzip -dc core.gz | cpio -id init
grep -q '31000+n,32000+n' init
sed -i 's/31000+n,32000+n/33000+n,34000+n/; /^\/port-bridge /i if [ "$count" -gt 0 ]; then /relay "$count" \& fi
' init
chmod 755 init relay
printf 'init\nrelay\n' | cpio --owner=0:0 -o -H newc | gzip >> core.gz
printf 'rm /boot/core.gz\nwrite core.gz /boot/core.gz\n' | debugfs -w fs
debugfs -R 'dump /boot/core.gz verify' fs
cmp core.gz verify
dd if=fs of=disk bs=1M seek=$((start*512)) oflag=seek_bytes conv=notrunc status=none
mkdir -p "$out"
qemu-img convert -O qcow2 -c disk "$out/hda.qcow2"
qemu-img check "$out/hda.qcow2"
sed 's/^name: S5700$/name: S5700 Redirect Lab/' "$images/templates/huaweis5700.yml" > "$images/templates/x-s5700-redirect.yml"
