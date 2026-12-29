"""Terminal01: monitor VRP, configure syslog and archive the saved configuration."""
import argparse
from datetime import datetime
import os
from pathlib import Path
import re
import time
import zipfile
from xml.etree import ElementTree as ET

import paramiko
from ncclient import manager

ROOT = Path(__file__).resolve().parent
S5700 = os.getenv("NETCONF_PROFILE") == "s5700"
if S5700:
    ROOT = ROOT / "s5700"
HOST = "10.1.0.6"
KEYS = ROOT / "known_hosts"
NS = "{urn:huawei:yang:huawei-syslog}"


def password(name):
    return os.environ[name]


def configure():
    pinned = paramiko.HostKeys(str(KEYS))[f"[{HOST}]:830"]
    with manager.connect(host=HOST, port=830, username="netconf",
                         password=password("NETCONF_PASSWORD"), allow_agent=False,
                         look_for_keys=False, hostkey_verify=True,
                         hostkey_b64=next(iter(pinned.values())).get_base64(),
                         timeout=30, device_params={"name": "huawei"}) as m:
        caps = list(m.server_capabilities)
        print([cap for cap in caps if 'syslog' in cap])
        xml = (ROOT / "syslog.xml").read_text()
        result = m.edit_config(target="running", config=xml)
        if not result.ok:
            raise RuntimeError(result.xml)
        state = m.get_config(source="running", filter=("subtree", '<syslog xmlns="urn:huawei:yang:huawei-syslog"><servers/></syslog>'))
        for server in ET.fromstring(state.data_xml).iter(NS+"server"):
            if (server.findtext(NS+"ipaddress") == "10.1.60.2"
                    and server.findtext(NS+"transport-mode") == "udp"
                    and server.findtext(NS+"port", "514") == "514"):
                print(ET.tostring(server, encoding="unicode"))
                return
        raise RuntimeError("Missing syslog server after edit-config")


class Switch:
    def connect(self):
        self.client = paramiko.SSHClient()
        self.client.load_host_keys(str(KEYS))
        self.client.connect(HOST, username="python", password=password("SSH_PASSWORD"),
                            look_for_keys=False, allow_agent=False, timeout=15)

    def __enter__(self):
        self.connect()
        self.shell = self.client.invoke_shell(width=180, height=100)
        self.shell.settimeout(90)
        self.read()
        return self

    def __exit__(self, *args):
        self.client.close()

    def read(self, saving=False):
        data = ""
        deadline = time.monotonic()+100
        while time.monotonic() < deadline:
            chunk = self.shell.recv(65535)
            if not chunk:
                raise EOFError(data)
            data += chunk.decode(errors="replace").replace("\r","")
            if re.search(r"(?m)^<X_T1_AGG1>\s*\Z",data):
                return data
            if re.search(r"\[Y/N\]\s*:?\s*\Z",data,re.I):
                if not saving:
                    raise RuntimeError(data)
                self.shell.sendall("y\n")
                data += "y\n"
        raise TimeoutError(data)

    def command(self, cmd, saving=False):
        self.shell.sendall(cmd+"\n")
        return self.read(saving)

    def monitor(self):
        for cmd in (ROOT/"display.txt").read_text().splitlines():
            cmd = cmd.strip()
            if not cmd or cmd.startswith("#"):
                continue
            if not re.match(r"(?i)^(?:dis(?:play)? |screen-length )",cmd):
                raise ValueError(cmd)
            output = self.command(cmd)
            print(output,flush=True)
            if "Error:" in output:
                raise RuntimeError(f"VRP rejected {cmd}")
            if cmd.lower().endswith(" fan"):
                if faulty(output):
                    print("all fans are faulty",flush=True)
                elif not re.search(r"(?i)\b(normal|abnormal)\b", output):
                    print("No fan status reported",flush=True)

    def backup(self):
        response = self.command("save vrpcfg.zip", saving=True)
        print(response)
        if "success" not in response.lower():
            raise RuntimeError("Save not confirmed")
        dest = ROOT / "backup" / datetime.now().strftime("%Y_%m_%d_X_T1_AGG1.zip")
        dest.parent.mkdir(exist_ok=True, mode=0o700)
        temp = dest.with_suffix(".part")
        self.client.close()
        self.connect()
        try:
            with self.client.open_sftp() as sftp:
                sftp.get("/vrpcfg.zip" if S5700 else "vrpcfg.zip", str(temp))
            with zipfile.ZipFile(temp) as archive:
                if not archive.namelist() or archive.testzip():
                    raise RuntimeError("Invalid backup")
            temp.replace(dest)
        finally:
            temp.unlink(missing_ok=True)
        print(dest)


def faulty(output):
    statuses = re.findall(r"(?i)\b(normal|abnormal)\b",output)
    return [s.lower() for s in statuses] == ["abnormal","abnormal"]


def run_task(name):
    with Switch() as switch:
        getattr(switch, name)()


def schedule():
    periods = {"monitor": 300, "backup": 86400}
    due = dict.fromkeys(periods, time.monotonic())
    while True:
        name = min(due, key=due.get)
        time.sleep(max(0, due[name]-time.monotonic()))
        try:
            print(datetime.now().isoformat(), name, flush=True)
            run_task(name)
        except Exception as exc:
            print(f"{name} failed: {exc}", flush=True)
            due[name] = time.monotonic()+60
        else:
            while due[name] <= time.monotonic():
                due[name] += periods[name]


if __name__ == "__main__":
    parser = argparse.ArgumentParser()
    parser.add_argument("mode", choices=("once","run","monitor","backup","configure"), default="once", nargs="?")
    mode = parser.parse_args().mode
    if S5700 and mode == "configure":
        parser.error("S5700 V200R001C00 does not expose NETCONF")
    if S5700:
        print("S5700: SSH/SFTP only, skipping NETCONF")
    if not S5700 and mode in ("configure","once","run"):
        configure()
    if mode == "run":
        schedule()
    elif mode == "once":
        run_task("monitor")
        run_task("backup")
    elif mode != "configure":
        run_task(mode)
