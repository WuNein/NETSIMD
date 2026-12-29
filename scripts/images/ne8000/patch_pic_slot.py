#!/usr/bin/env python3
"""
Offline ELF patcher for Huawei eNSP Pro NE8000 PIC subcard slot relocation (slots 1..9).

Stock NE8000 V800R025C10SPC500 ships /lib/libdrv_basic_stub.so hardcoded to PIC slot 7
(GE0/7/0..9). This offline tool patches the 15 slot-7 byte locations to any target slot
1..9 (e.g. slot 5 -> GE0/5/0..9 for HCIE topologies) and writes the resulting shared
libraries for offline baking into /opt/ensp-appliance/pic-slots/ inside the NE8000 Pod
base image.

Usage:
  python3 patch_pic_slot.py --input /path/to/libdrv_basic_stub.so --out-dir ./dist/pic-slots --slots 1-9
"""

import argparse
import os
from pathlib import Path


def patch_stub_bytes(orig: bytes, pic_slot: int) -> bytes:
    if not (1 <= pic_slot <= 9):
        raise ValueError(f"pic_slot must be 1..9, got {pic_slot}")
    raw = bytearray(orig)
    sb = bytes([pic_slot])
    sc = str(pic_slot).encode("ascii")

    def patch(off: int, old: bytes, new: bytes, desc: str):
        if raw[off : off + len(old)] != old:
            raise RuntimeError(f"stub mismatch at {hex(off)} ({desc}): got {raw[off:off+len(old)]!r}, expected {old!r}")
        raw[off : off + len(old)] = new

    patch(0x831B, b"phymbusnode7", b"phymbusnode" + sc, "phymbusnode")
    patch(0xA6A5, b"extchnode7", b"extchnode" + sc, "extchnode")
    patch(0x10546 - 0x1000, b"\x83\xff\x07", b"\x83\xff" + sb, "drv_board_get_type_boardtype")
    patch(0x13CF9 - 0x1000, b"\x83\xfe\x07", b"\x83\xfe" + sb, "DRV_CmdGet_LinkStatus")
    patch(0x142AD - 0x1000, b"\x41\x83\xfc\x07", b"\x41\x83\xfc" + sb, "DRV_ThisPIC_Set_PortShut")
    for vaddr in (
        0x14F02, 0x14F3B, 0x14F77, 0x14FB3, 0x14FEF,
        0x1502B, 0x15067, 0x150A3, 0x150DF, 0x1511B,
    ):
        patch(vaddr - 0x1000, b"\x41\xb8\x07\x00\x00\x00", b"\x41\xb8" + sb + b"\x00\x00\x00", f"Mbus@{hex(vaddr)}")
    return bytes(raw)


def parse_slots(spec: str) -> list[int]:
    out = []
    for part in spec.split(","):
        part = part.strip()
        if "-" in part:
            lo, hi = part.split("-", 1)
            out.extend(range(int(lo), int(hi) + 1))
        elif part:
            out.append(int(part))
    return sorted(set(out))


def main():
    ap = argparse.ArgumentParser(description="Offline NE8000 libdrv_basic_stub.so PIC slot patcher")
    ap.add_argument("--input", required=True, help="Original /lib/libdrv_basic_stub.so extracted from NE8000 image")
    ap.add_argument("--out-dir", required=True, help="Output directory for libdrv_basic_stub_slot<N>.so files")
    ap.add_argument("--slots", default="1-9", help="Slots to generate (e.g. '5' or '1-9')")
    args = ap.parse_args()

    orig = Path(args.input).read_bytes()
    out_dir = Path(args.out_dir)
    out_dir.mkdir(parents=True, exist_ok=True)
    for slot in parse_slots(args.slots):
        dst = out_dir / f"libdrv_basic_stub_slot{slot}.so"
        dst.write_bytes(orig if slot == 7 else patch_stub_bytes(orig, slot))
        os.chmod(dst, 0o755)
        print(f"[ne8000] generated {dst} (GE0/{slot}/0..9)")


if __name__ == "__main__":
    main()
