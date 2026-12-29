#!/usr/bin/env python3
"""
Offline rootless builder for eNSP Pro shared Pod base images (<data-dir>/ensp-pod/<group>-base.qcow2).

Previously this GRUB -> init=/bin/sh patching + binary .so injection lived inside netsimd
(internal/runtime/ensppod/pod.go & agent.go). Decoupling it here keeps netsimd 100% pure
infrastructure with ZERO embedded .so binaries, ZERO ELF offset hardcoding, and ZERO
runtime docker-commit mutations.

Supported targets:
  - huaweine8000 : Base Pod overlay + optional FastIO libpcap shim (/etc/ld.so.preload)
                   + pre-generated PIC slot 1..9 stubs (/opt/ensp-appliance/pic-slots/)
  - huaweis6700  : Base Pod overlay + optional S6730H-V2 NAC dynamic-VLAN adapter.so
  - huaweiwlan   : Unified AC + AP Pod overlay (masks ensp-* + copies AP_qemu.tar.gz)

Usage:
  python3 build_pod_base.py huaweis6700 [--force] [--no-patches]
  python3 build_pod_base.py huaweine8000 [--force] [--no-patches]
  python3 build_pod_base.py huaweiwlan [--force]
"""

import argparse
import hashlib
import io
import os
import shutil
import socket
import subprocess
import sys
import tarfile
import tempfile
import time
from pathlib import Path

HERE = Path(__file__).resolve().parent
IMAGES_SCRIPTS = HERE.parent
NETSIM_ROOT = HERE.parents[2]
WORKSPACE_ROOT = Path(os.environ.get("NETSIM_WORKSPACE", str(NETSIM_ROOT.parent)))
DEFAULT_IMAGES_DIR = Path(os.environ.get("NETSIM_QEMU_DIR", str(WORKSPACE_ROOT / "images" / "qemu")))
DEFAULT_DATA_DIR = Path(os.environ.get("NETSIM_DATA_DIR", str(WORKSPACE_ROOT / "netsim-data")))
NAC_SERVICE_SHA256 = "331d027de44d2211f1770abad952be362c04ea8a609baf7b13effb8d6e3c3889"

TARGETS = {
    "huaweine8000": {
        "backing": "huaweine8000-V800R025C10SPC500-EmulatedLab/virtioa.qcow2",
        "grub_downs": 2,
        "ram": 2048,
    },
    "huaweis6700": {
        "backing": "huaweis6700-V600R025C10SPC500-NAC/virtioa.qcow2",
        "grub_downs": 2,
        "ram": 1280,
    },
    "huaweiwlan": {
        "backing": "huaweiac-V600R025C10SPC500-EmulatedLab/virtioa.qcow2",
        "extra_ap": "huaweiap-V600R025C10SPC100-EmulatedLab/virtioa.qcow2",
        "grub_downs": 2,
        "ram": 1280,
    },
}


def make_padded_tar(files: dict[str, Path], out_path: Path):
    """Pack host files into a 4096-byte aligned tar image attachable as read-only raw virtio disk."""
    buf = io.BytesIO()
    with tarfile.open(fileobj=buf, mode="w") as tf:
        for arcname, src in files.items():
            tf.add(str(src), arcname=arcname)
    data = buf.getvalue()
    pad = (4096 - (len(data) % 4096)) % 4096
    out_path.write_bytes(data + b"\x00" * pad)


def run_grub_init_sh(
    qcow2_path: Path,
    grub_downs: int,
    ram_mb: int,
    extra_disks: list[Path],
    steps: list[str],
    required_markers: list[str] | None = None,
):
    """Boot qcow2 rootlessly via GRUB -> init=/bin/sh, execute steps, sync, and poweroff."""
    with tempfile.TemporaryDirectory(prefix="ensp-prep-") as td:
        ser_sock = Path(td) / "serial.sock"
        cmd = [
            "qemu-system-x86_64",
            "-machine", "type=pc,accel=kvm",
            "-cpu", "host",
            "-smp", "2",
            "-m", str(ram_mb),
            "-nographic", "-no-user-config", "-nodefaults",
            "-drive", f"file={qcow2_path},if=virtio,cache=writeback",
        ]
        for disk in extra_disks:
            fmt = ",format=raw" if disk.suffix == ".tar" else ""
            cmd += ["-drive", f"file={disk},if=virtio,readonly=on{fmt}"]
        cmd += [
            "-chardev", f"socket,id=s0,path={ser_sock},server=on,wait=off",
            "-serial", "chardev:s0",
        ]
        proc = subprocess.Popen(cmd, stdout=subprocess.DEVNULL, stderr=subprocess.PIPE)
        try:
            conn = None
            for _ in range(50):
                try:
                    conn = socket.socket(socket.AF_UNIX, socket.SOCK_STREAM)
                    conn.connect(str(ser_sock))
                    conn.settimeout(0.25)
                    break
                except OSError:
                    time.sleep(0.1)
            if conn is None:
                raise RuntimeError("failed to connect to QEMU serial socket")

            acc = ""
            grub_edited = False
            shell_sent = False
            deadline = time.time() + 120
            while time.time() < deadline:
                try:
                    chunk = conn.recv(4096)
                    if chunk:
                        acc += chunk.decode("utf-8", errors="ignore")
                except socket.timeout:
                    if grub_edited and not shell_sent:
                        conn.sendall(b"\n")
                except OSError:
                    break

                if not grub_edited and any(k in acc for k in ("GNU GRUB", "highlighted entry", "eNSP SW")):
                    grub_edited = True
                    conn.sendall(b"e")
                    time.sleep(0.25)
                    for _ in range(grub_downs):
                        conn.sendall(b"\x1b[B")
                        time.sleep(0.08)
                    pin = " root=/dev/vda1 init=/bin/sh" if extra_disks else " init=/bin/sh"
                    conn.sendall(b"\x05" + pin.encode())
                    time.sleep(0.15)
                    conn.sendall(b"\x18")  # Ctrl-X
                    acc = ""
                    continue

                if grub_edited and not shell_sent and any(k in acc for k in ("sh-4", "sh-5", "# ")):
                    shell_sent = True
                    full = steps + [
                        "(sync || python3 -c 'import os; os.sync()')",
                        "echo PREP_PATCH_''OK",
                        "poweroff -f",
                    ]
                    conn.sendall((" && ".join(full) + "\n").encode())
                    continue

                if shell_sent and "PREP_PATCH_OK" in acc:
                    for marker in (required_markers or []):
                        if marker not in acc:
                            raise RuntimeError(f"missing required patch marker {marker!r}; tail={acc[-600:]!r}")
                    time.sleep(0.8)
                    conn.close()
                    return
            conn.close()
            raise RuntimeError(f"timeout during init=/bin/sh prep; tail={acc[-600:]!r}")
        finally:
            if proc.poll() is None:
                proc.kill()
            proc.wait()


def run_normal_boot_patch(qcow2_path: Path, ram_mb: int, payload_tar: Path, steps: list[str]):
    """Boot prepared base overlay normally (into systemd + docker via pod-shell.service)
    to bake container-level patches (e.g. NE8000 FastIO + PIC slot stubs) cleanly offline."""
    with tempfile.TemporaryDirectory(prefix="ensp-bake-") as td:
        ser_sock = Path(td) / "serial.sock"
        cmd = [
            "qemu-system-x86_64",
            "-machine", "type=pc,accel=kvm",
            "-cpu", "host",
            "-smp", "2",
            "-m", str(ram_mb),
            "-nographic", "-no-user-config", "-nodefaults",
            "-drive", f"file={qcow2_path},if=virtio,cache=writeback",
            "-drive", f"file={payload_tar},if=virtio,readonly=on,format=raw",
            "-chardev", f"socket,id=s0,path={ser_sock},server=on,wait=off",
            "-serial", "chardev:s0",
        ]
        proc = subprocess.Popen(cmd, stdout=subprocess.DEVNULL, stderr=subprocess.PIPE)
        try:
            conn = None
            for _ in range(50):
                try:
                    conn = socket.socket(socket.AF_UNIX, socket.SOCK_STREAM)
                    conn.connect(str(ser_sock))
                    conn.settimeout(0.3)
                    break
                except OSError:
                    time.sleep(0.1)
            if conn is None:
                raise RuntimeError("failed to connect to QEMU serial socket")

            acc = ""
            sent = False
            deadline = time.time() + 180
            while time.time() < deadline:
                try:
                    chunk = conn.recv(8192)
                    if chunk:
                        acc += chunk.decode("utf-8", errors="ignore")
                except socket.timeout:
                    if not sent:
                        conn.sendall(b"\n")
                except OSError:
                    break

                if not sent and "Pod Root Serial Shell" in acc and "bash-" in acc[-40:]:
                    sent = True
                    time.sleep(0.3)
                    script = " && ".join(steps + ["(sync 2>/dev/null || python3 -c 'import os; os.sync()')", "echo BAKE_PATCH_''OK", "poweroff -f"]) + "\n"
                    conn.sendall(script.encode())
                    continue

                if sent and "BAKE_PATCH_OK" in acc:
                    time.sleep(1.0)
                    conn.close()
                    return
            conn.close()
            raise RuntimeError(f"timeout during Docker bake; tail={acc[-800:]!r}")
        finally:
            if proc.poll() is None:
                proc.kill()
            proc.wait()


def build_target(target: str, images_dir: Path, data_dir: Path, force: bool, with_patches: bool):
    cfg = TARGETS[target]
    backing = images_dir / cfg["backing"]
    if not backing.is_file():
        raise FileNotFoundError(f"Backing image not found: {backing}")

    pod_dir = data_dir / "ensp-pod"
    pod_dir.mkdir(parents=True, exist_ok=True)
    out_qcow2 = pod_dir / f"{target}-base.qcow2"
    if out_qcow2.exists() and not force:
        print(f"[ensppod] {out_qcow2} already exists (pass --force to rebuild)")
        return

    tmp_qcow2 = pod_dir / f"{target}-base.qcow2.tmp"
    if tmp_qcow2.exists():
        tmp_qcow2.unlink()

    print(f"[ensppod] Creating CoW overlay {tmp_qcow2.name} backed by {backing.name}...")
    subprocess.run(
        ["qemu-img", "create", "-f", "qcow2", "-b", str(backing), "-F", "qcow2", str(tmp_qcow2)],
        check=True,
    )

    with tempfile.TemporaryDirectory(prefix="ensp-assets-") as asset_dir:
        extra_disks: list[Path] = []
        steps = [
            "mount -o remount,rw /",
            "ln -sf /dev/null /etc/systemd/system/ensp-appliance.service",
            "ln -sf /dev/null /etc/systemd/system/ensp-console.service",
            "ln -sf /dev/null /etc/systemd/system/ensp-phy.service",
            "ln -sf /dev/null /etc/systemd/system/ensp-reboot.service",
            (
                "printf '[Unit]\\nDescription=Pod Root Serial Shell\\n"
                "After=docker.service multi-user.target\\n[Service]\\nType=simple\\n"
                "ExecStart=/bin/bash -i\\nStandardInput=tty\\nStandardOutput=tty\\n"
                "StandardError=tty\\nTTYPath=/dev/ttyS0\\nTTYReset=yes\\nTTYVHangup=yes\\n"
                "Restart=always\\n[Install]\\nWantedBy=multi-user.target\\n' "
                "> /etc/systemd/system/pod-shell.service"
            ),
            "ln -sf /etc/systemd/system/pod-shell.service /etc/systemd/system/multi-user.target.wants/pod-shell.service",
        ]

        if target == "huaweiwlan":
            ap_disk = images_dir / cfg["extra_ap"]
            if not ap_disk.is_file():
                raise FileNotFoundError(f"AP backing image not found: {ap_disk}")
            extra_disks.append(ap_disk)
            steps += [
                "mkdir -p /mnt /root/workspace/cc_packages",
                "mount -o ro,noload /dev/vdb1 /mnt",
                "cp -a /mnt/root/workspace/cc_packages/AP_qemu.tar.gz /root/workspace/cc_packages/AP_qemu.tar.gz",
                "umount /mnt",
                "test -s /root/workspace/cc_packages/AP_qemu.tar.gz",
            ]

        if target == "huaweis6700" and with_patches:
            nac_so = IMAGES_SCRIPTS / "s6700" / "dist" / "libhws6700_nac_adapter.so"
            if not nac_so.is_file():
                subprocess.run(["bash", str(IMAGES_SCRIPTS / "s6700" / "build.sh")], check=True)
            adapter_sha256 = hashlib.sha256(nac_so.read_bytes()).hexdigest()
            tar_path = Path(asset_dir) / "s6700-nac.tar"
            make_padded_tar({"libhws6700_nac_adapter.so": nac_so}, tar_path)
            extra_disks.append(tar_path)
            steps += [
                "mkdir -p /tmp/patch",
                "tar -xf /dev/vdb -C /tmp/patch",
                "test -f /opt/ensp-appliance/libsvc_sfe_nac.so",
                f'test "$(sha256sum /opt/ensp-appliance/libsvc_sfe_nac.so | awk \'{{print $1}}\')" = "{NAC_SERVICE_SHA256}"',
                "(test -f /opt/ensp-appliance/adapter.so.orig || cp -a /opt/ensp-appliance/adapter.so /opt/ensp-appliance/adapter.so.orig)",
                "install -m 0755 /tmp/patch/libhws6700_nac_adapter.so /opt/ensp-appliance/adapter.so",
                f'test "$(sha256sum /opt/ensp-appliance/adapter.so | awk \'{{print $1}}\')" = "{adapter_sha256}"',
                "rm -rf /tmp/patch",
                "echo S6700_NAC_''PATCH_VERIFIED",
            ]

        required_markers = ["S6700_NAC_PATCH_VERIFIED"] if (target == "huaweis6700" and with_patches) else None
        print(f"[ensppod] Stage 1: Offline rootfs patch for {target} via GRUB -> init=/bin/sh...")
        run_grub_init_sh(tmp_qcow2, cfg["grub_downs"], cfg["ram"], extra_disks, steps, required_markers=required_markers)

        if target == "huaweine8000" and with_patches:
            fastio_so = IMAGES_SCRIPTS / "ne8000" / "dist" / "libne8k_fastio.so"
            if not fastio_so.is_file():
                subprocess.run(["bash", str(IMAGES_SCRIPTS / "ne8000" / "build.sh")], check=True)
            patch_py = IMAGES_SCRIPTS / "ne8000" / "patch_pic_slot.py"
            bake_sh = Path(asset_dir) / "bake.sh"
            bake_sh.write_text("\n".join([
                "#!/bin/bash",
                "set -euo pipefail",
                "for i in $(seq 1 30); do docker info >/dev/null 2>&1 && break; sleep 1; done",
                "IMG=$(python3 -c \"import json; print(json.load(open('/opt/ensp-appliance/device.json'))['image'])\")",
                "docker image inspect \"$IMG\" >/dev/null 2>&1 || docker load -i /opt/ensp-appliance/device-image.tar.gz",
                "CID=$(docker create \"$IMG\")",
                "docker cp \"$CID:/lib/libdrv_basic_stub.so\" /tmp/ne8k/libdrv_basic_stub_orig.so",
                "python3 /tmp/ne8k/patch_pic_slot.py --input /tmp/ne8k/libdrv_basic_stub_orig.so --out-dir /opt/ensp-appliance/pic-slots --slots 1-9",
                "docker cp /tmp/ne8k/libne8k_fastio.so \"$CID:/usr/lib64/libne8k_fastio.so\"",
                "(docker cp \"$CID:/etc/ld.so.preload\" /tmp/ne8k/ld.so.preload 2>/dev/null || touch /tmp/ne8k/ld.so.preload)",
                "grep -q libne8k_fastio.so /tmp/ne8k/ld.so.preload || echo /usr/lib64/libne8k_fastio.so >> /tmp/ne8k/ld.so.preload",
                "docker cp /tmp/ne8k/ld.so.preload \"$CID:/etc/ld.so.preload\"",
                "docker commit \"$CID\" \"$IMG\"",
                "docker rm -f \"$CID\"",
                "rm -rf /tmp/ne8k",
            ]) + "\n")
            tar_path = Path(asset_dir) / "ne8k-assets.tar"
            make_padded_tar(
                {"libne8k_fastio.so": fastio_so, "patch_pic_slot.py": patch_py, "bake.sh": bake_sh},
                tar_path,
            )
            print("[ensppod] Stage 2: Offline Docker bake for NE8000 FastIO + PIC slots 1..9...")
            bake_steps = [
                "mkdir -p /tmp/ne8k && tar -xf /dev/vdb -C /tmp/ne8k && bash /tmp/ne8k/bake.sh",
            ]
            run_normal_boot_patch(tmp_qcow2, cfg["ram"], tar_path, bake_steps)

    shutil.move(str(tmp_qcow2), str(out_qcow2))
    print(f"[ensppod] Built {out_qcow2} ({out_qcow2.stat().st_size // 1024} KiB)")


def main():
    ap = argparse.ArgumentParser(description="Offline eNSP Pro Pod base image builder")
    ap.add_argument("target", choices=list(TARGETS.keys()) + ["all"])
    ap.add_argument("--images-dir", type=Path, default=DEFAULT_IMAGES_DIR)
    ap.add_argument("--data-dir", type=Path, default=DEFAULT_DATA_DIR)
    ap.add_argument("--force", action="store_true", help="Overwrite existing base overlay")
    ap.add_argument("--no-patches", action="store_true", help="Skip FastIO/PIC/NAC image patches")
    args = ap.parse_args()

    targets = list(TARGETS.keys()) if args.target == "all" else [args.target]
    for t in targets:
        build_target(t, args.images_dir, args.data_dir, args.force, not args.no_patches)


if __name__ == "__main__":
    main()
