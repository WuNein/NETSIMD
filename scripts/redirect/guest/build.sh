#!/bin/bash
set -euo pipefail
SCRIPT_DIR="$(cd "$(dirname "$0")" && pwd)"
cd "$SCRIPT_DIR"
images="${NETSIM_IMAGES_DIR:-$(realpath "$SCRIPT_DIR/../../../../images")}"
src=$images/qemu/huaweis5700-V200R001C00-EmulatedLab/hda.qcow2
out=$images/qemu/x-s5700-redirect
if [ -e "$out/hda.qcow2" ] && [ "${FORCE_REBUILD:-0}" != "1" ]; then
    echo "Target already exists: $out/hda.qcow2 (set FORCE_REBUILD=1 to overwrite)" >&2
    exit 1
fi
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
if [ -n "${S5700_RELAY_BIN:-}" ] && [ -f "${S5700_RELAY_BIN}" ]; then
    echo "Using prebuilt s5700-redirect-relay: ${S5700_RELAY_BIN}"
    cp "${S5700_RELAY_BIN}" "$tmp/relay"
else
    GOARCH=386 CGO_ENABLED=0 go build -ldflags='-s -w' -o "$tmp/relay" .
fi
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
mkdir -p "$out" "$images/templates"
qemu-img convert -O qcow2 -c disk "$out/hda.qcow2.new"
qemu-img check "$out/hda.qcow2.new"
mv "$out/hda.qcow2.new" "$out/hda.qcow2"
tpl_src="$images/templates/huaweis5700.yml"
if [ ! -f "$tpl_src" ]; then
    tpl_src="$(realpath "$SCRIPT_DIR/../../../templates/huaweis5700.yml")"
fi
sed 's/^name: S5700$/name: S5700 Redirect Lab/' "$tpl_src" > "$images/templates/x-s5700-redirect.yml"
echo "Done -> $out/hda.qcow2"
