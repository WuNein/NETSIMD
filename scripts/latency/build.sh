#!/bin/bash
# Build standalone, version-specific QEMU variants alongside the lab images.
set -euo pipefail
here=$(cd "$(dirname "$0")" && pwd)
root=$(cd "$here/../../.." && pwd)
images="$root/images"
ar="$images/qemu/huaweiar2200-V200R003C00-EmulatedLab/hda.qcow2"
sw="$images/qemu/huaweis6700-V600R025C10SPC500-NAC/virtioa.qcow2"
check_hash() { printf '%s  %s\n' "$1" "$2" | sha256sum -c -; }
check_hash 11ae10cbdd84ee931d3dbb55b96d37fa7672643e66c2d95d948632ad1dade70f "$ar"
check_hash 0557c93a3324a793fde70e7ade784762fd17defbaa94fcae7b2e753094404e26 "$sw"
for id in x-ar2200-fast x-s6730-fast; do
    if [[ -e "$images/qemu/$id" || -e "$images/templates/$id.yml" ]]; then
        echo "Already exists: $id" >&2
        exit 1
    fi
done
work=$(mktemp -d "$images/.fastio.XXXXXXXX")
trap 'python3 -c "import shutil,sys; shutil.rmtree(sys.argv[1])" "$work"' EXIT
cd "$work"
mkdir x-ar2200-fast x-s6730-fast
# AR MBR starts Linux at sector 63. Compile against the guest i386 libc.
qemu-img convert -O raw "$ar" ar.raw
dd if=ar.raw of=part bs=1M iflag=skip_bytes,count_bytes skip=32256 count=$((2216907*512)) conv=sparse status=none
debugfs -R 'dump /boot/core.gz core.gz' part
gzip -dc core.gz | cpio -id --no-absolute-filenames lib/libc-2.13.so
gcc -m32 -Os -nostdlib -shared -fPIC "$here/ar_wait.c" -o ar.so lib/libc-2.13.so
debugfs -R 'dump /dev/upload/boot.sh original' part
sed '/^chmod +x dev?/a mv dev1 dev1.real\ncp dev1.sh dev1\nchmod +x dev1' original >boot.sh
grep -q 'mv dev1 dev1.real' boot.sh
cat >dev1.sh <<'EOF'
#!/bin/sh
LD_PRELOAD=/mnt/sda1/dev/upload/ar.so exec ./dev1.real "$@"
EOF
debugfs -w -f - part <<'EOF'
rm /dev/upload/boot.sh
write boot.sh /dev/upload/boot.sh
set_inode_field /dev/upload/boot.sh mode 0100755
write ar.so /dev/upload/ar.so
write dev1.sh /dev/upload/dev1.sh
EOF
verify_file() {
    debugfs -R "dump $2 verify-$3" "$1"
    cmp "$3" "verify-$3"
}
for f in boot.sh ar.so dev1.sh; do verify_file part "/dev/upload/$f" "$f"; done
dd if=part of=ar.raw bs=1M oflag=seek_bytes seek=32256 conv=notrunc status=none
qemu-img convert -O qcow2 ar.raw x-ar2200-fast/hda.qcow2
# S6730 keeps the existing NAC module and adds FastIO only to sfed.
qemu-img convert -O raw "$sw" sw.raw
dd if=sw.raw of=header bs=1M count=1 status=none
fallocate -c -o 0 -l 1048576 sw.raw
app=/opt/ensp-appliance
debugfs -R "dump $app/guest_start.py guest.py" sw.raw
debugfs -R "dump $app/model-sfe.conf sfe.conf" sw.raw
sed -i "/^        return mounts/i\        mounts[str(APP/'fastio.so')]={'bind':'/ensp-fastio.so','mode':'ro'}" guest.py
sed -i 's@LD_PRELOAD=@LD_PRELOAD=/ensp-fastio.so:@' sfe.conf
grep -q 'LD_PRELOAD=/ensp-fastio.so:/ensp-nac.so' sfe.conf
grep -q 'ensp-fastio.so' guest.py
gcc -O2 -shared -fPIC -DFASTIO_WAIT_MS=250 -DFASTIO_READ_TRIES=8 "$here/../images/ne8000/ne8k_fastio.c" -o fastio.so -ldl
debugfs -w -f - sw.raw <<EOF
rm $app/guest_start.py
write guest.py $app/guest_start.py
set_inode_field $app/guest_start.py mode 0100755
rm $app/model-sfe.conf
write sfe.conf $app/model-sfe.conf
write fastio.so $app/fastio.so
EOF
verify_file sw.raw "$app/guest_start.py" guest.py
verify_file sw.raw "$app/model-sfe.conf" sfe.conf
verify_file sw.raw "$app/fastio.so" fastio.so
fallocate -i -o 0 -l 1048576 sw.raw
dd if=header of=sw.raw conv=notrunc status=none
qemu-img convert -O qcow2 sw.raw x-s6730-fast/virtioa.qcow2
qemu-img check x-s6730-fast/virtioa.qcow2
qemu-img check x-ar2200-fast/hda.qcow2
install_variant() {
    sed -E '/^(name|description):/s/\r?$/ FastIO/' "$images/templates/$1.yml" >"$2.yml"
    sed -i "/^type:/i vendor: $3" "$2.yml"
    grep -q "^vendor: $3" "$2.yml"
    mv -T "$2" "$images/qemu/$2"
    ln "$2.yml" "$images/templates/$2.yml"
}
install_variant huaweiar2200 x-ar2200-fast huawei_vrp5
install_variant huaweis6700 x-s6730-fast huawei_vrp8
