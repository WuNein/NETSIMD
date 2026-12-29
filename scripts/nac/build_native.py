"""Build an isolated S6730H-V2 lab image from the two local V600R025C10SPC500 appliances."""
import hashlib
import os
from pathlib import Path
import shutil
import subprocess
import tarfile
import tempfile

ROOT = Path(__file__).resolve().parents[3]
VERSION = "V600R025C10SPC500"
SWITCH = f"huaweis6700-{VERSION}-EmulatedLab"
AC = ROOT / "images/qemu" / f"huaweiac-{VERSION}-EmulatedLab/virtioa.qcow2"
ARCHIVE = ROOT / "S6730H-V2" / (SWITCH + ".tgz")
OUTPUT = ROOT / "images/qemu" / f"huaweis6700-{VERSION}-NAC/virtioa.qcow2"
MODULE = "libsvc_sfe_nac.so"
APP = "/opt/ensp-appliance"


def check_hash(path, expected):
    with open(path,"rb") as f:
        if hashlib.file_digest(f, "sha256").hexdigest() != expected:
            raise ValueError(f"Unsupported appliance or file: {path}")


def build(work):
    def run(*args):
        subprocess.run(args, cwd=work, check=True)

    def partition(source, out):
        run("qemu-img","convert","-f","qcow2","-O","raw",source,out)
        run("fallocate","--collapse-range","-o","0","-l","1048576",out)

    check_hash(AC,"e626620719b9d0f474b08c61bd64274b0e56a55d84cd1367370bc45731221637")
    check_hash(ARCHIVE,"20786f8e27acaccde425ec872fbb0617413cf6022f7bb6d9e2564178fad5e9dd")
    partition(AC,"ac.raw")
    run("debugfs","-R","dump /root/workspace/cc_packages/ensp-ac.cc ac.cc","ac.raw")
    # Fixed filesystem offsets apply only to the hash-checked build.
    path = "x86_64/0x10293_0/usr/local/lib/" + MODULE
    run("unsquashfs","-no-xattrs","-o","472164","-no-progress","-d","ac","ac.cc",path)
    module = work/"ac"/path
    check_hash(module,"331d027de44d2211f1770abad952be362c04ea8a609baf7b13effb8d6e3c3889")
    shutil.copyfile(module,work/"nac.so")
    with tarfile.open(ARCHIVE) as tar:
        with tar.extractfile(SWITCH+"/virtioa.qcow2") as src, (work/"sw.qcow2").open("wb") as dst:
            shutil.copyfileobj(src,dst)
    partition("sw.qcow2","sw.raw")
    run("debugfs","-R",f"dump {APP}/guest_start.py guest.py","sw.raw")
    guest = work/"guest.py"
    check_hash(guest,"6b61b091a69732dc2465e5417bd59dbe76d9daebab3711b38d19c0631efbe8af")
    line = "        return mounts"
    mount = "        mounts[str(APP/'libsvc_sfe_nac.so')]={'bind':'/usr/local/lib/libsvc_sfe_nac.so','mode':'ro'}"
    mount += "\n        mounts[str(APP/'adapter.so')]={'bind':'/ensp-nac.so','mode':'ro'}"
    run("gcc","-O2","-Wall","-Werror","-shared","-fPIC",Path(__file__).resolve().with_name("native.c"),"-ldl","-o","adapter.so")
    run("debugfs","-R",f"dump {APP}/model-sfe.conf sfe.conf","sw.raw")
    service = work/"sfe.conf"
    if service.read_text().strip() != "[Service]\nExecStartPre=+/bin/bash /ensp-apply-model.sh":
        raise ValueError("Unexpected forwarding service configuration")
    service.write_text(service.read_text().rstrip()+"\nEnvironment=LD_PRELOAD=/ensp-nac.so\n")
    guest.write_text(guest.read_text().replace(line, mount+"\n"+line))
    (work/"changes").write_text(f"""rm {APP}/guest_start.py
write guest.py {APP}/guest_start.py
set_inode_field {APP}/guest_start.py mode 0100755
rm {APP}/model-sfe.conf
write sfe.conf {APP}/model-sfe.conf
write adapter.so {APP}/adapter.so
write nac.so {APP}/{MODULE}
set_inode_field {APP}/{MODULE} mode 0100755
""")
    run("debugfs","-w","-f","changes","sw.raw")
    for filename,src in [("guest_start.py",guest),(MODULE,module),("model-sfe.conf",service),("adapter.so",work/"adapter.so")]:
        run("debugfs","-R",f"dump {APP}/{filename} verify-{filename}","sw.raw")
        if (work/("verify-"+filename)).read_bytes()!=src.read_bytes():
            raise RuntimeError("Failed to verify "+filename)
    run("qemu-img","dd","-f","qcow2","-O","raw","if=sw.qcow2","of=header","bs=1048576","count=1")
    run("fallocate","--insert-range","-o","0","-l","1048576","sw.raw")
    with open(work/"sw.raw","r+b") as f:
        f.write((work/"header").read_bytes())
    run("qemu-img","convert","-f","raw","-O","qcow2","sw.raw","image.qcow2")
    run("qemu-img","check","image.qcow2")
    OUTPUT.parent.mkdir(exist_ok=True)
    os.link(work/"image.qcow2", OUTPUT)


if __name__=="__main__":
    if OUTPUT.exists():
        raise SystemExit(f"Image already exists: {OUTPUT}")
    with tempfile.TemporaryDirectory(dir=ROOT) as tmp:
        build(Path(tmp))
    print(OUTPUT)
