#!/usr/bin/env python3
"""Export the active HCIE-Datacom sandbox as a MobaXterm .mxtsessions file."""
import argparse
import json
import os
import urllib.request
from pathlib import Path

BASE = os.getenv("NETSIM_URL", "http://127.0.0.1:18080")
STATE = Path(__file__).with_name("lab.json")
OPENER = urllib.request.build_opener(urllib.request.ProxyHandler({}))

GROUPS = [
    ("01-Campus-Core-FW", ["X_T1_Core1", "X_T1_FW1"]),
    ("02-Campus-NAC-S6700", ["X_T1_AGG1", "X_T1_ACC1", "X_T1_ACC2", "X_T2_AGG1", "X_T2_ACC1", "X_T2_ACC2"]),
    ("03-WLAN-AC-AP-STA", ["X_T1_AC1", "X_T1_AP1", "X_T2_AP1", "Terminal05"]),
    ("04-MPLS-WAN-PE", ["X_PE1", "X_PE2", "Y_PE1", "Y_PE2", "Z_PE1", "Z_PE2"]),
    ("05-Exports-ISP", ["X_T1_Export1", "X_T1_Export2", "Y_Export1", "Z_Export1", "ISP1", "ISP2"]),
    ("06-Containers-SSH", ["RAD", "terminal01", "Terminal02", "Srv_60_99", "Srv_60_100", "Client1", "Server_switch"]),
]


def load_sandbox(sandbox_id=None):
    if not sandbox_id and STATE.exists():
        sandbox_id = json.loads(STATE.read_text()).get("sandbox_id")
    if sandbox_id:
        with OPENER.open(f"{BASE}/api/v1/sandboxes/{sandbox_id}", timeout=10) as r:
            return json.loads(r.read().decode())
    with OPENER.open(f"{BASE}/api/v1/sandboxes", timeout=10) as r:
        sandboxes = json.loads(r.read().decode()).get("sandboxes", [])
    if not sandboxes:
        raise SystemExit("No active sandbox found on netsimd.")
    return sandboxes[0]


SYNTAX_MAP = {
    "none": 0,
    "standard": 1,
    "unix": 2,
    "cisco": 3,
    "perl": 4,
    "sql": 5,
}


def term_tail(font="Consolas", font_size=10, syntax_id=3, backspace_del=1):
    # MobaXterm Terminal Settings block:
    # idx 0=Font, 1=Size, 6=FG(236,236,236), 7=BG(30,30,30), 16=ColorScheme(_Std_Colors_0_), 20=Syntax(3=Cisco)
    return (
        f"#{font}%{font_size}%0%0%-1%15%236,236,236%30,30,30%180,180,192%"
        f"0%-1%0%%xterm%-1%-1%_Std_Colors_0_%80%24%0%{syntax_id}%-1%<none>%%0%{backspace_del}%-1#0# #-1"
    )


def telnet_line(name, host, port, font="Consolas", font_size=10, syntax_id=3):
    return (
        f"{name}= #98#1%{host}%{port}%%%2%%%%%0%0%%1080%"
        + term_tail(font=font, font_size=font_size, syntax_id=syntax_id, backspace_del=1)
    )


def ssh_docker_line(name, host, ssh_user, ssh_port, container_name, font="Consolas", font_size=10, syntax_id=3):
    cmd = f"docker exec -it {container_name} sh"
    return (
        f"{name}= #109#0%{host}%{ssh_port}%{ssh_user}%%-1%-1%{cmd}%%0%0%0%%%-1%0%0%0%%1080%%0%0%1"
        + term_tail(font=font, font_size=font_size, syntax_id=syntax_id, backspace_del=0)
    )


def build_mxtsessions(sbx, host, ssh_user=None, ssh_port=22, root_folder="HCIE-Datacom",
                      font="Consolas", font_size=10, syntax_id=3):
    if not ssh_user:
        ssh_user = os.environ.get("NETSIM_SSH_USER", os.environ.get("USER", "root"))
    sbx_id = sbx["sandbox_id"]
    by_id = {n["id"]: n for n in sbx["nodes"]}
    lines = [
        "[Bookmarks]",
        f"SubRep={root_folder}",
        "ImgNum=41",
    ]
    seen = set()
    sec_idx = 1

    for folder, node_ids in GROUPS:
        entries = []
        for nid in node_ids:
            n = by_id.get(nid)
            if not n:
                continue
            seen.add(nid)
            acc = n.get("access", {})
            if "telnet" in acc:
                port = acc["telnet"].split(":")[-1]
                entries.append(telnet_line(nid, host, port, font, font_size, syntax_id))
            elif acc.get("exec_mode") == "docker_exec":
                entries.append(ssh_docker_line(nid, host, ssh_user, ssh_port, f"netsim-{sbx_id}-{nid}", font, font_size, syntax_id))
        if entries:
            lines.append("")
            lines.append(f"[Bookmarks_{sec_idx}]")
            lines.append(f"SubRep={root_folder}\\{folder}")
            lines.append("ImgNum=42")
            lines.extend(entries)
            sec_idx += 1

    # Catch any extra nodes not in GROUPS
    extras = []
    for nid, n in sorted(by_id.items()):
        if nid in seen:
            continue
        acc = n.get("access", {})
        if "telnet" in acc:
            extras.append(telnet_line(nid, host, acc["telnet"].split(":")[-1], font, font_size, syntax_id))
        elif acc.get("exec_mode") == "docker_exec":
            extras.append(ssh_docker_line(nid, host, ssh_user, ssh_port, f"netsim-{sbx_id}-{nid}", font, font_size, syntax_id))
    if extras:
        lines.append("")
        lines.append(f"[Bookmarks_{sec_idx}]")
        lines.append(f"SubRep={root_folder}\\99-Other")
        lines.append("ImgNum=42")
        lines.extend(extras)

    return "\r\n".join(lines) + "\r\n"


def main():
    p = argparse.ArgumentParser(description="Export active HCIE sandbox to MobaXterm .mxtsessions")
    p.add_argument("--host", default=os.environ.get("NETSIM_HOST", "127.0.0.1"), help="Target host IP for Telnet/SSH")
    p.add_argument("--ssh-user", default=os.environ.get("NETSIM_SSH_USER", os.environ.get("USER", "root")), help="SSH username for Docker container exec sessions")
    p.add_argument("--ssh-port", type=int, default=22, help="SSH port for Docker container exec sessions")
    p.add_argument("--font", default="Consolas", help="Terminal font (default: Consolas)")
    p.add_argument("--font-size", type=int, default=10, help="Terminal font size (default: 10)")
    p.add_argument("--syntax", default="cisco", choices=sorted(SYNTAX_MAP.keys()), help="Syntax highlighting scheme (default: cisco)")
    p.add_argument("--sandbox", default=None, help="Sandbox ID (defaults to lab.json or first running)")
    p.add_argument("--out", default=None, help="Output .mxtsessions path")
    args = p.parse_args()

    sbx = load_sandbox(args.sandbox)
    out_path = Path(args.out) if args.out else Path(f"HCIE-Datacom-{args.host}.mxtsessions")
    out_path.write_text(
        build_mxtsessions(sbx, args.host, args.ssh_user, args.ssh_port,
                          font=args.font, font_size=args.font_size, syntax_id=SYNTAX_MAP[args.syntax]),
        encoding="utf-8",
    )
    print(f"Exported {len(sbx['nodes'])} nodes ({sbx['sandbox_id']}, font={args.font} {args.font_size}, syntax={args.syntax}) -> {out_path}")


if __name__ == "__main__":
    main()
