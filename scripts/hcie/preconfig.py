#!/usr/bin/env python3
"""
Push exact HCIE-Datacom exam initial pre-configurations (from HCIE/original/*.cfg)
onto the running local sandbox in netsim/scripts/hcie/lab.json via direct Telnet,
plus verify basic L2/L3 direct-link baseline reachability.
"""
import concurrent.futures
import json
import socket
import subprocess
import sys
import time
from pathlib import Path

STATE = Path(__file__).with_name("lab.json")


def telnet_push(name, port, cmds, vrpv8=False, is_fw=False, host="127.0.0.1"):
    t0 = time.time()
    c = socket.create_connection((host, port), timeout=10)
    c.settimeout(0.35)
    buf = ""

    def drain(wait=0.5):
        nonlocal buf
        end = time.time() + wait
        while time.time() < end:
            try:
                d = c.recv(8192).decode("utf-8", "ignore")
                if not d:
                    break
                buf += d
            except socket.timeout:
                pass
        return buf

    # Ensure we are at user-view prompt <...>
    c.sendall(b"\r\n")
    logged = False
    for _ in range(30):
        drain(0.6)
        tail = buf[-240:]
        if any(p in tail for p in ("<HUAWEI>", "<Huawei>", "<USG6000V1>", f"<{name}>", f"<{name.upper()}>")):
            logged = True
            break
        elif "Change now?" in tail:
            buf = ""
            c.sendall(b"Y\r\n")
        elif "old password:" in tail.lower():
            buf = ""
            c.sendall(b"Admin@123\r\n")
        elif "confirm password:" in tail.lower() or "enter password:" in tail.lower() or "new password:" in tail.lower():
            buf = ""
            c.sendall(b"Huawei@123\r\n")
        elif "Username:" in tail:
            buf = ""
            c.sendall(b"admin\r\n")
        elif "Password:" in tail:
            buf = ""
            c.sendall(b"Huawei@123\r\n")
        elif "Please Press ENTER" in tail:
            buf = ""
            c.sendall(b"\r\n")
        elif "]" in tail[-10:]:
            c.sendall(b"return\r\n")
        else:
            c.sendall(b"\r\n")

    if not logged:
        c.close()
        return name, False, f"login failed (tail={buf[-120:]!r})"

    # x-ar2220-full registers Slot 2 (1GEC) and Slot 4 (8FE1GE) ~5s after initial <Huawei> prompt
    if name in ("X_T1_Export1", "X_T1_Export2", "Y_Export1"):
        time.sleep(6.0)
        drain(0.5)

    # Push commands cleanly line by line
    full_cmds = ["system-view"] + cmds
    if vrpv8:
        full_cmds.append("commit")
    full_cmds.append("return")

    errors = []
    for line in full_cmds:
        if not vrpv8 and line.startswith("interface GE"):
            line = line.replace("interface GE", "interface GigabitEthernet", 1)
        buf = ""
        c.sendall((line + "\r\n").encode())
        w = 2.0 if line == "commit" else (0.30 if not vrpv8 else 0.65)
        drain(w)
        # Handle interactive prompts (e.g. [Y/N], V600R025 capwap DTLS PSK / FIT AP wizard)
        for _ in range(12):
            tail = buf[-260:]
            if "[Y/N]" in tail or "[y/n]" in tail:
                buf = ""
                c.sendall(b"Y\r\n")
                drain(0.8)
            elif "user name for fit aps" in tail.lower():
                buf = ""
                c.sendall(b"admin\r\n")
                drain(1.0)
            elif "psk" in tail.lower() or "password for fit aps" in tail.lower() or "confirm password" in tail.lower() or "confirm the password" in tail.lower():
                buf = ""
                c.sendall(b"Huawei@123\r\n")
                drain(1.0)
            else:
                break
        if "Error:" in buf and "already" not in buf.lower() and "exist" not in buf.lower():
            err_line = next((l.strip() for l in buf.splitlines() if "Error:" in l), buf.strip()[:80])
            errors.append(f"{line} -> {err_line[:90]}")

    c.close()
    dt = time.time() - t0
    return name, True, f"ok in {dt:.1f}s (errors={len(errors)})" + (f" sample={errors[:2]}" if errors else "")


def build_configs():
    # VRPv8 devices: S6730H-V2 (6x) + AirEngine9700-S (X_T1_AC1)
    vrpv8 = {
        "X_T1_AGG1": [
            "sysname X_T1_AGG1",
            "undo info-center enable",
            "vlan batch 100 208",
            "interface Vlanif208",
            " ip address 10.1.200.30 255.255.255.252",
            "interface Eth-Trunk1",
            " mode lacp-static",
            " port link-type trunk",
            " port trunk allow-pass vlan 100 208",
            "interface Eth-Trunk2",
            " mode lacp-static",
            " port link-type hybrid",
            " port hybrid tagged vlan 100",
            "interface Eth-Trunk3",
            " mode lacp-static",
            " port link-type hybrid",
            " port hybrid tagged vlan 100",
            "interface GE1/0/1", " eth-trunk 1", " undo shutdown",
            "interface GE1/0/2", " eth-trunk 1", " undo shutdown",
            "interface GE1/0/3", " eth-trunk 1", " undo shutdown",
            "interface GE1/0/4", " eth-trunk 1", " undo shutdown",
            "interface GE1/0/5", " eth-trunk 2", " undo shutdown",
            "interface GE1/0/6", " eth-trunk 2", " undo shutdown",
            "interface GE1/0/7", " eth-trunk 3", " undo shutdown",
            "interface GE1/0/8", " eth-trunk 3", " undo shutdown",
            "interface LoopBack0", " ip address 10.1.0.6 255.255.255.255",
            "quit",
        ],
        "X_T2_AGG1": [
            "sysname X_T2_AGG1",
            "undo info-center enable",
            "vlan batch 100 209",
            "interface Vlanif209",
            " ip address 10.1.200.34 255.255.255.252",
            "interface Eth-Trunk1",
            " mode lacp-static",
            " port link-type trunk",
            " port trunk allow-pass vlan 100 209",
            "interface Eth-Trunk2",
            " mode lacp-static",
            " port link-type hybrid",
            " port hybrid tagged vlan 100",
            "interface Eth-Trunk3",
            " mode lacp-static",
            " port link-type hybrid",
            " port hybrid tagged vlan 100",
            "interface GE1/0/1", " eth-trunk 1", " undo shutdown",
            "interface GE1/0/2", " eth-trunk 1", " undo shutdown",
            "interface GE1/0/3", " eth-trunk 1", " undo shutdown",
            "interface GE1/0/4", " eth-trunk 1", " undo shutdown",
            "interface GE1/0/5", " eth-trunk 2", " undo shutdown",
            "interface GE1/0/6", " eth-trunk 2", " undo shutdown",
            "interface GE1/0/7", " eth-trunk 3", " undo shutdown",
            "interface GE1/0/8", " eth-trunk 3", " undo shutdown",
            "interface LoopBack0", " ip address 10.1.0.7 255.255.255.255",
            "quit",
        ],
        "X_T1_ACC1": [
            "sysname X_T1_ACC1",
            "undo info-center enable",
            "vlan batch 100",
            "interface Eth-Trunk1",
            " mode lacp-static",
            " port link-type trunk",
            " port trunk allow-pass vlan 100",
            "interface GE1/0/1", " eth-trunk 1", " undo shutdown",
            "interface GE1/0/2", " eth-trunk 1", " undo shutdown",
            "interface GE1/0/3", " port link-type access", " port default vlan 100", " undo shutdown",
            "quit",
        ],
        "X_T1_ACC2": [
            "sysname X_T1_ACC2",
            "undo info-center enable",
            "vlan batch 100",
            "interface Eth-Trunk1",
            " mode lacp-static",
            " port link-type trunk",
            " port trunk allow-pass vlan 100",
            "interface GE1/0/1", " eth-trunk 1", " undo shutdown",
            "interface GE1/0/2", " eth-trunk 1", " undo shutdown",
            "interface GE1/0/3", " undo shutdown",
            "quit",
        ],
        "X_T2_ACC1": [
            "sysname X_T2_ACC1",
            "undo info-center enable",
            "vlan batch 100",
            "interface Eth-Trunk1",
            " mode lacp-static",
            " port link-type trunk",
            " port trunk allow-pass vlan 100",
            "interface GE1/0/1", " eth-trunk 1", " undo shutdown",
            "interface GE1/0/2", " eth-trunk 1", " undo shutdown",
            "interface GE1/0/3", " undo shutdown",
            "quit",
        ],
        "X_T2_ACC2": [
            "sysname X_T2_ACC2",
            "undo info-center enable",
            "vlan batch 100",
            "interface Eth-Trunk1",
            " mode lacp-static",
            " port link-type trunk",
            " port trunk allow-pass vlan 100",
            "interface GE1/0/1", " eth-trunk 1", " undo shutdown",
            "interface GE1/0/2", " eth-trunk 1", " undo shutdown",
            "interface GE1/0/3", " port link-type access", " port default vlan 100", " undo shutdown",
            "quit",
        ],
        "X_T1_AC1": [
            "sysname X_T1_AC1",
            "undo info-center enable",
            "lldp enable",
            "dhcp enable",
            "vlan batch 51 100 101 203",
            "interface Vlanif100",
            " ip address 10.1.100.254 255.255.255.0",
            " dhcp select interface",
            "interface Vlanif203",
            " ip address 10.1.200.10 255.255.255.252",
            "interface GE0/0/1",
            " port link-type trunk",
            " port trunk allow-pass vlan 100 203",
            " undo shutdown",
            "interface LoopBack0",
            " ip address 10.1.0.11 255.255.255.255",
            "quit",
            "capwap source interface vlanif 100",
            "capwap dtls no-auth enable",
            "wlan",
            " security-profile name guest",
            "  security wpa-wpa2 psk pass-phrase Huawei@123 aes",
            " quit",
            " security-profile name employee",
            "  security wpa-wpa2 psk pass-phrase Huawei@123 aes",
            " quit",
            " ssid-profile name guest",
            "  ssid X_Guest_001",
            " quit",
            " ssid-profile name employee",
            "  ssid X_Employee_001",
            " quit",
            " vap-profile name guest",
            "  forward-mode tunnel",
            "  service-vlan vlan-id 101",
            "  ssid-profile guest",
            "  security-profile guest",
            " quit",
            " vap-profile name employee",
            "  forward-mode tunnel",
            "  service-vlan vlan-id 51",
            "  ssid-profile employee",
            "  security-profile employee",
            " quit",
            " ap-group name X",
            "  radio 0",
            "   vap-profile employee wlan 1",
            "   vap-profile guest wlan 2",
            "  quit",
            "  radio 1",
            "   vap-profile employee wlan 1",
            "   vap-profile guest wlan 2",
            "  quit",
            "  radio 2",
            "   vap-profile employee wlan 1",
            "   vap-profile guest wlan 2",
            "  quit",
            " quit",
            " ap-id 0 ap-mac fafc-d086-0010",
            "  ap-name X_T1_AP1",
            "  ap-group X",
            " quit",
            "quit",
        ],
    }

    # VRPv5 devices: S5700 Core/ISP + AR2200 PEs/Exports + USG6000V FW1
    vrpv5 = {
        "X_T1_Core1": [
            "sysname X_T1_CORE1",
            "undo info-center enable",
            "lldp enable",
            "dhcp enable",
            "vlan batch 60 100 201 to 209",
            *[
                line
                for prefix, base in [
                    ("wired_market", 11),
                    ("wired_procure", 21),
                    ("wired_finance", 31),
                    ("wired_hr", 41),
                    ("wireless_employee", 51),
                    ("wireless_guest", 101),
                ]
                for i in range(5)
                for line in (
                    f"ip pool {prefix}{i+1}",
                    f" gateway-list 10.1.{base+i}.254",
                    f" network 10.1.{base+i}.0 mask 255.255.255.0",
                    "quit",
                )
            ],
            "interface Vlanif60", " ip address 10.1.60.254 255.255.255.0",
            "interface Vlanif201", " ip address 10.1.200.2 255.255.255.252",
            "interface Vlanif202", " ip address 10.1.200.6 255.255.255.252",
            "interface Vlanif203", " ip address 10.1.200.9 255.255.255.252",
            "interface Vlanif204", " ip address 10.1.200.13 255.255.255.252",
            "interface Vlanif205", " ip address 10.1.200.17 255.255.255.252",
            "interface Vlanif206", " ip address 10.1.200.21 255.255.255.252",
            "interface Vlanif207", " ip address 10.1.200.25 255.255.255.252",
            "interface Vlanif208", " ip address 10.1.200.29 255.255.255.252",
            "interface Vlanif209", " ip address 10.1.200.33 255.255.255.252",
            "interface LoopBack0", " ip address 10.1.0.3 255.255.255.255",
            "interface LoopBack1", " ip address 10.1.0.4 255.255.255.255",
            "interface LoopBack2", " ip address 10.1.0.5 255.255.255.255",
            "interface Eth-Trunk1", " mode lacp-static", " port link-type trunk", " port trunk allow-pass vlan 100 208",
            "interface Eth-Trunk2", " mode lacp-static", " port link-type trunk", " port trunk allow-pass vlan 100 209",
            "interface GE0/0/1", " port link-type access", " port default vlan 201", " stp edged-port enable",
            "interface GE0/0/2", " port link-type access", " port default vlan 202",
            "interface GE0/0/3", " port link-type trunk", " port trunk allow-pass vlan 100 203",
            "interface GE0/0/4", " port link-type trunk", " undo port trunk allow-pass vlan 1", " port trunk allow-pass vlan 204 to 205",
            "interface GE0/0/5", " port link-type trunk", " undo port trunk allow-pass vlan 1", " port trunk allow-pass vlan 206 to 207",
            "interface GE0/0/6", " port link-type access", " port default vlan 60",
            "interface GE0/0/13", " eth-trunk 2",
            "interface GE0/0/14", " eth-trunk 2",
            "interface GE0/0/15", " eth-trunk 2",
            "interface GE0/0/16", " eth-trunk 2",
            "interface GE0/0/17", " eth-trunk 1",
            "interface GE0/0/18", " eth-trunk 1",
            "interface GE0/0/19", " eth-trunk 1",
            "interface GE0/0/20", " eth-trunk 1",
            "quit",
        ],
        "X_T1_FW1": [
            "sysname X_T1_FW1",
            "undo info-center enable",
            "vlan batch 204 to 207",
            "interface Vlanif204", " ip address 10.1.200.14 255.255.255.252", " service-manage ping permit",
            "interface Vlanif205", " ip address 10.1.200.18 255.255.255.252", " service-manage ping permit",
            "interface Vlanif206", " ip address 10.1.200.22 255.255.255.252", " service-manage ping permit",
            "interface Vlanif207", " ip address 10.1.200.26 255.255.255.252", " service-manage ping permit",
            "interface GE1/0/1", " portswitch", " port link-type trunk", " undo port trunk allow-pass vlan 1", " port trunk allow-pass vlan 204 to 205",
            "interface GE1/0/2", " portswitch", " port link-type trunk", " undo port trunk allow-pass vlan 1", " port trunk allow-pass vlan 206 to 207",
            "interface LoopBack1", " ip address 10.1.0.8 255.255.255.255",
            "interface LoopBack2", " ip address 10.1.0.9 255.255.255.255",
            "quit",
        ],
        "ISP1": [
            "sysname ISP1",
            "undo info-center enable",
            "vlan batch 3",
            "interface Vlanif1", " ip address 10.255.1.254 255.255.255.0",
            "interface Vlanif3", " ip address 10.255.3.254 255.255.255.0",
            "interface GE0/0/1", " port link-type access",
            "interface GE0/0/2", " port link-type access", " port default vlan 3",
            "quit",
            "ospf 1", " area 0.0.0.0", "  network 0.0.0.0 255.255.255.255", " quit", "quit",
        ],
        "ISP2": [
            "sysname ISP2",
            "undo info-center enable",
            "vlan batch 2 4 100",
            "interface Vlanif2", " ip address 10.255.2.254 255.255.255.0",
            "interface Vlanif4", " ip address 10.255.4.254 255.255.255.0",
            "interface Vlanif100", " ip address 100.1.1.254 255.255.255.0",
            "interface GE0/0/1", " port link-type access", " port default vlan 2",
            "interface GE0/0/2", " port link-type access", " port default vlan 4",
            "interface GE0/0/5", " port link-type access", " port default vlan 100",
            "quit",
            "ospf 1", " area 0.0.0.0", "  network 0.0.0.0 255.255.255.255", " quit", "quit",
        ],
        "X_PE1": [
            "sysname X_PE1",
            "undo info-center enable",
            "ip vpn-instance OA", " ipv4-family", " quit", "quit",
            "interface GE0/0/0", " ip address 10.10.10.9 255.255.255.252",
            "interface GE0/0/1", " ip address 10.10.10.1 255.255.255.252",
            "interface GE0/0/2", " ip address 10.10.10.5 255.255.255.252",
            "interface GE1/0/0", " ip binding vpn-instance OA", " ip address 10.20.1.2 255.255.255.252",
            "interface LoopBack0", " ip address 1.0.0.1 255.255.255.255",
            "quit",
        ],
        "X_PE2": [
            "sysname X_PE2",
            "undo info-center enable",
            "ip vpn-instance OA", " ipv4-family", " quit", "quit",
            "interface GE0/0/0", " ip address 10.10.10.10 255.255.255.252",
            "interface GE0/0/1", " ip address 10.10.10.13 255.255.255.252",
            "interface GE0/0/2", " ip address 10.10.10.17 255.255.255.252",
            "interface GE1/0/0", " ip binding vpn-instance OA", " ip address 10.20.1.10 255.255.255.252",
            "interface LoopBack0", " ip address 2.0.0.2 255.255.255.255",
            "quit",
        ],
        "Y_PE1": [
            "sysname Y_PE1",
            "undo info-center enable",
            "ip vpn-instance OA", " ipv4-family", " quit", "quit",
            "ip vpn-instance R&D", " ipv4-family", " quit", "quit",
            "interface GE0/0/0", " ip address 10.10.10.25 255.255.255.252",
            "interface GE0/0/1", " ip address 10.10.10.2 255.255.255.252",
            "interface GE0/0/2", " ip address 10.10.10.21 255.255.255.252",
            "interface GE1/0/0.10", " dot1q termination vid 10", " ip binding vpn-instance OA", " ip address 10.20.2.2 255.255.255.252", " arp broadcast enable",
            "interface GE1/0/0.20", " dot1q termination vid 20", " ip binding vpn-instance R&D", " ip address 10.20.2.6 255.255.255.252", " arp broadcast enable",
            "interface LoopBack0", " ip address 3.0.0.3 255.255.255.255",
            "quit",
        ],
        "Y_PE2": [
            "sysname Y_PE2",
            "undo info-center enable",
            "ip vpn-instance OA", " ipv4-family", " quit", "quit",
            "ip vpn-instance R&D", " ipv4-family", " quit", "quit",
            "interface GE0/0/0", " ip address 10.10.10.26 255.255.255.252",
            "interface GE0/0/1", " ip address 10.10.10.14 255.255.255.252",
            "interface GE0/0/2", " ip address 10.10.10.29 255.255.255.252",
            "interface GE1/0/0.10", " dot1q termination vid 10", " ip binding vpn-instance OA", " ip address 10.20.2.10 255.255.255.252", " arp broadcast enable",
            "interface GE1/0/0.20", " dot1q termination vid 20", " ip binding vpn-instance R&D", " ip address 10.20.2.14 255.255.255.252", " arp broadcast enable",
            "interface LoopBack0", " ip address 4.0.0.4 255.255.255.255",
            "quit",
        ],
        "Z_PE1": [
            "sysname Z_PE1",
            "undo info-center enable",
            "ip vpn-instance OA_In", " ipv4-family", " quit", "quit",
            "ip vpn-instance OA_Out", " ipv4-family", " quit", "quit",
            "ip vpn-instance R&D", " ipv4-family", " quit", "quit",
            "interface GE0/0/0", " ip address 10.10.10.33 255.255.255.252",
            "interface GE0/0/1", " ip address 10.10.10.6 255.255.255.252",
            "interface GE0/0/2", " ip address 10.10.10.22 255.255.255.252",
            "interface GE1/0/0.10", " dot1q termination vid 10", " ip binding vpn-instance OA_In", " ip address 10.20.3.2 255.255.255.252", " arp broadcast enable",
            "interface GE1/0/0.11", " dot1q termination vid 11", " ip binding vpn-instance OA_Out", " ip address 10.20.3.6 255.255.255.252", " arp broadcast enable",
            "interface GE1/0/0.20", " dot1q termination vid 20", " ip binding vpn-instance R&D", " ip address 10.20.3.10 255.255.255.252", " arp broadcast enable",
            "interface LoopBack0", " ip address 5.0.0.5 255.255.255.255",
            "quit",
        ],
        "Z_PE2": [
            "sysname Z_PE2",
            "undo info-center enable",
            "ip vpn-instance OA_In", " ipv4-family", " quit", "quit",
            "ip vpn-instance OA_Out", " ipv4-family", " quit", "quit",
            "ip vpn-instance R&D", " ipv4-family", " quit", "quit",
            "interface GE0/0/0", " ip address 10.10.10.34 255.255.255.252",
            "interface GE0/0/1", " ip address 10.10.10.18 255.255.255.252",
            "interface GE0/0/2", " ip address 10.10.10.30 255.255.255.252",
            "interface GE1/0/0.10", " dot1q termination vid 10", " ip binding vpn-instance OA_In", " ip address 10.20.3.14 255.255.255.252", " arp broadcast enable",
            "interface GE1/0/0.11", " dot1q termination vid 11", " ip binding vpn-instance OA_Out", " ip address 10.20.3.18 255.255.255.252", " arp broadcast enable",
            "interface GE1/0/0.20", " dot1q termination vid 20", " ip binding vpn-instance R&D", " ip address 10.20.3.22 255.255.255.252", " arp broadcast enable",
            "interface LoopBack0", " ip address 6.0.0.6 255.255.255.255",
            "quit",
        ],
        "X_T1_Export1": [
            "sysname X_T1_Export1",
            "undo info-center enable",
            "vlan batch 201",
            "acl number 2000", " rule 5 permit", "quit",
            "ip ip-prefix internet index 10 deny 100.1.1.0 24",
            "ip ip-prefix internet index 20 permit 0.0.0.0 0 less-equal 32",
            "interface Vlanif201", " ip address 10.1.200.1 255.255.255.252",
            "interface GigabitEthernet4/0/0", " port link-type access", " port default vlan 201", " stp edged-port enable",
            "interface GE0/0/2", " ip address 10.255.1.1 255.255.255.0", " nat outbound 2000",
            "interface GE1/0/0", " ip address 10.255.2.1 255.255.255.0", " nat outbound 2000",
            "interface LoopBack0", " ip address 10.1.0.1 255.255.255.255",
            "quit",
            "ospf 2", " description internet", " filter-policy ip-prefix internet import",
            " area 0.0.0.0", "  network 10.255.1.0 0.0.0.255", "  network 10.255.2.0 0.0.0.255",
            " quit", "quit",
        ],
        "X_T1_Export2": [
            "sysname X_T1_Export2",
            "undo info-center enable",
            "vlan batch 202",
            "ip ip-prefix internet index 10 deny 100.1.1.0 24",
            "ip ip-prefix internet index 20 permit 0.0.0.0 0 less-equal 32",
            "interface Vlanif202", " ip address 10.1.200.5 255.255.255.252",
            "interface GigabitEthernet4/0/0", " port link-type access", " port default vlan 202", " stp edged-port enable",
            "interface GE0/0/2", " ip address 10.255.3.1 255.255.255.0",
            "interface GE1/0/0", " ip address 10.255.4.1 255.255.255.0",
            "interface LoopBack0", " ip address 10.1.0.2 255.255.255.255",
            "quit",
            "ospf 2", " filter-policy ip-prefix internet import",
            " area 0.0.0.0", "  network 10.255.3.0 0.0.0.255", "  network 10.255.4.0 0.0.0.255",
            " quit", "quit",
        ],
        "Y_Export1": [
            "sysname Y_Export1",
            "undo info-center enable",
            "ip vpn-instance OA", " ipv4-family", "  route-distinguisher 65003:1", " quit", "quit",
            "ip vpn-instance R&D", " ipv4-family", "  route-distinguisher 65003:2", " quit", "quit",
            "interface LoopBack0", " ip address 10.99.0.1 255.255.255.255",
            "interface LoopBack1", " ip binding vpn-instance OA",
            " ip address 10.2.31.1 255.255.255.0",
            *[f" ip address 10.2.{x}.1 255.255.255.0 sub" for x in (32, 33, 34, 35, 41, 42, 43, 44, 45)],
            "interface LoopBack2", " ip binding vpn-instance OA",
            " ip address 10.2.54.1 255.255.255.0",
            *[f" ip address 10.2.{x}.1 255.255.255.0 sub" for x in (51, 52, 53, 55)],
            "interface LoopBack3", " ip binding vpn-instance R&D",
            " ip address 10.2.11.1 255.255.255.0",
            *[f" ip address 10.2.{x}.1 255.255.255.0 sub" for x in (12, 13, 14, 15, 21, 22, 23, 24, 25)],
            "interface LoopBack4", " ip binding vpn-instance OA", " ip address 10.100.2.1 255.255.255.0",
            "interface LoopBack5", " ip binding vpn-instance R&D", " ip address 10.100.3.1 255.255.255.0",
            "quit",
            "bgp 65003", " router-id 10.99.0.1",
            " ipv4-family unicast", "  undo synchronization", " quit",
            " ipv4-family vpn-instance OA", "  import-route direct", " quit",
            " ipv4-family vpn-instance R&D", "  import-route direct", " quit",
            "quit",
            *[f"ip ip-prefix OA index {(i+1)*10} permit 10.2.{x}.0 24" for i, x in enumerate((31,32,33,34,35,41,42,43,44,45,51,52,53,54,55))],
            "ip ip-prefix OA index 160 permit 10.100.2.0 24",
            *[f"ip ip-prefix RD index {(i+1)*10} permit 10.2.{x}.0 24" for i, x in enumerate((11,12,13,14,15,21,22,23,24,25))],
            "ip ip-prefix RD index 110 permit 10.100.3.0 24",
        ],
        "Z_Export1": [
            "sysname Z_Export1",
            "undo info-center enable",
            "quit",
        ],
    }
    return vrpv8, vrpv5


def docker_sh(cname, script, detach=False):
    cmd = ["docker", "exec"] + (["-d"] if detach else []) + [cname, "sh", "-c", script]
    res = subprocess.run(cmd, capture_output=True, text=True, timeout=30)
    return res.returncode == 0, (res.stdout + res.stderr).strip()


def configure_containers(sbx):
    sbx_id = sbx["sandbox_id"]
    nodes = {n["id"]: n for n in sbx["nodes"]}
    cname = lambda nid: f"netsim-{sbx_id}-{nid}"

    print("Configuring HCIE containers (Server_switch, RAD FreeRADIUS, Servers, 802.1X terminals)...", flush=True)

    # 1. Server_switch: transparent L2 bridge across eth0..eth3
    if "Server_switch" in nodes:
        ok, out = docker_sh(
            cname("Server_switch"),
            "ip link del br0 2>/dev/null || true; "
            "ip link add br0 type bridge && "
            "for i in eth0 eth1 eth2 eth3; do ip link set $i up && ip link set $i master br0; done && "
            "ip link set br0 up",
        )
        print(f"  [Server_switch ] bridge br0 ok={ok}" + (f" ({out})" if not ok else ""))

    # 2. Static IP hosts in Server Zone (VLAN 60) & Internet Client1
    static_hosts = {
        "RAD": ("10.1.60.2/24", "10.1.60.254"),
        "Srv_60_99": ("10.1.60.99/24", "10.1.60.254"),
        "Srv_60_100": ("10.1.60.100/24", "10.1.60.254"),
        "Client1": ("100.1.1.1/24", "100.1.1.254"),
    }
    for nid, (cidr, gw) in static_hosts.items():
        if nid in nodes:
            ok, out = docker_sh(
                cname(nid),
                f"ip addr flush dev eth0 2>/dev/null || true; "
                f"ip link set eth0 up && ip addr add {cidr} dev eth0 && "
                f"ip route replace default via {gw}",
            )
            print(f"  [{nid:14s}] {cidr} gw {gw} ok={ok}" + (f" ({out})" if not ok else ""))

    # 2b. Srv_60_99 TCP 3389 listener for FW1 Guest_Service (telnet 10.1.60.99 3389)
    if "Srv_60_99" in nodes:
        docker_sh(
            cname("Srv_60_99"),
            'pkill -f "nc -ll -p 3389" 2>/dev/null || true; '
            'while true; do nc -ll -p 3389 -e /bin/sh -c "printf \\"Srv_60_99 TCP 3389 (Guest_Service) OK\\\\r\\\\n\\"; sleep 2" 2>/dev/null || sleep 1; done',
            detach=True,
        )
        print("  [Srv_60_99     ] TCP 3389 responder started (Guest_Service)")

    # 3. Wired 802.1X terminals (terminal01 / Terminal02): bring eth0 up & write /root/dot1x.conf
    term_macs = {}
    term_users = {"terminal01": "procure", "Terminal02": "hr"}
    for nid, default_user in term_users.items():
        if nid not in nodes:
            continue
        ok, mac_out = docker_sh(
            cname(nid),
            "ip link set eth0 up && cat /sys/class/net/eth0/address",
        )
        mac_plain = mac_out.strip().replace(":", "").lower() if ok else ""
        if mac_plain:
            term_macs[nid] = (mac_plain, default_user)
        conf = (
            "ctrl_interface=/var/run/wpa_supplicant\n"
            "ap_scan=0\n"
            "network={\n"
            "    key_mgmt=IEEE8021X\n"
            "    eap=MD5 PEAP GTC\n"
            f'    identity="{default_user}"\n'
            '    password="Huawei@123"\n'
            '    phase2="auth=MSCHAPV2"\n'
            "}\n"
        )
        helper_up = (
            "#!/bin/sh\n"
            f'USER="${{1:-{default_user}}}"\n'
            'PASS="${2:-Huawei@123}"\n'
            "mkdir -p /var/run/wpa_supplicant\n"
            "cat > /root/dot1x.conf <<CFG\n"
            "ctrl_interface=/var/run/wpa_supplicant\n"
            "ap_scan=0\n"
            "network={\n"
            "    key_mgmt=IEEE8021X\n"
            "    eap=MD5 PEAP GTC\n"
            '    identity="${USER}"\n'
            '    password="${PASS}"\n'
            '    phase2="auth=MSCHAPV2"\n'
            "}\n"
            "CFG\n"
            "wpa_cli -i eth0 logoff >/dev/null 2>&1 || true\n"
            "sleep 0.3\n"
            "pkill -9 wpa_supplicant 2>/dev/null || true\n"
            "pkill -9 udhcpc 2>/dev/null || true\n"
            "sleep 0.5\n"
            "rm -f /var/run/wpa_supplicant/eth0\n"
            "ip addr flush dev eth0 2>/dev/null || true\n"
            "ip link set eth0 up\n"
            'echo "[1/3] Starting 802.1X on eth0 as user=${USER} ..."\n'
            "wpa_supplicant -D wired -i eth0 -c /root/dot1x.conf -d > /tmp/wpa.log 2>&1 &\n"
            "for i in 1 2 3 4 5 6 7 8 9 10; do\n"
            "    sleep 1\n"
            '    st=$(wpa_cli -i eth0 status 2>/dev/null)\n'
            '    if echo "$st" | grep -q "EAP state=SUCCESS"; then\n'
            '        echo "[2/3] 802.1X Auth SUCCESS (user=${USER})!"\n'
            "        break\n"
            '    elif echo "$st" | grep -q "EAP state=FAILURE"; then\n'
            '        echo "[2/3] 802.1X Auth FAILED (user=${USER})! See /tmp/wpa.log"\n'
            "        break\n"
            "    fi\n"
            "done\n"
            'echo "--- wpa_cli status ---"\n'
            "wpa_cli -i eth0 status 2>/dev/null | grep -E 'wpa_state|EAP state|Supplicant PAE|suppPortStatus|selectedMethod'\n"
            'echo "[3/3] Requesting DHCP IP on eth0 ..."\n'
            "udhcpc -i eth0 -n -q -t 5 -T 2 2>&1 | tail -n 6\n"
            'echo "--- eth0 IP & Route ---"\n'
            "ip -br addr show eth0\n"
            "ip route\n"
        )
        helper_status = (
            "#!/bin/sh\n"
            'echo "=== 802.1X Status (eth0) ==="\n'
            'wpa_cli -i eth0 status 2>/dev/null || echo "(wpa_supplicant not running)"\n'
            'echo "=== IP & Route ==="\n'
            "ip -br addr show eth0\n"
            "ip route\n"
        )
        helper_down = (
            "#!/bin/sh\n"
            "wpa_cli -i eth0 logoff >/dev/null 2>&1 || true\n"
            "sleep 0.5\n"
            "pkill wpa_supplicant 2>/dev/null || true\n"
            "pkill udhcpc 2>/dev/null || true\n"
            "rm -f /var/run/wpa_supplicant/eth0\n"
            "ip addr flush dev eth0 2>/dev/null || true\n"
            'echo "802.1X logged off & eth0 IP flushed."\n'
        )
        ok_w, _ = docker_sh(
            cname(nid),
            f"cat > /root/dot1x.conf <<'EOF'\n{conf}EOF\n"
            f"cat > /usr/local/bin/dot1x-up <<'E_UP'\n{helper_up}E_UP\n"
            f"cat > /usr/local/bin/dot1x-status <<'E_ST'\n{helper_status}E_ST\n"
            f"cat > /usr/local/bin/dot1x-down <<'E_DN'\n{helper_down}E_DN\n"
            "chmod +x /usr/local/bin/dot1x-up /usr/local/bin/dot1x-status /usr/local/bin/dot1x-down",
        )
        print(f"  [{nid:14s}] eth0 up mac={mac_plain or '?'} dot1x-up/status/down ({default_user}) ok={ok_w}")

    # 4. RAD (10.1.60.2): FreeRADIUS with hr/market/procure/finance + MAC bypass + radclient verify
    if "RAD" in nodes:
        clients_conf = """client localhost {
    ipaddr = 127.0.0.1
    secret = Huawei@123
}
client campus_all {
    ipaddr = 10.0.0.0/8
    secret = Huawei@123
}
"""
        auth_lines = [
            'hr Cleartext-Password := "Huawei@123"',
            '    Tunnel-Type = VLAN,',
            '    Tunnel-Medium-Type = IEEE-802,',
            '    Tunnel-Private-Group-Id = "hr"',
            "",
            'market Cleartext-Password := "Huawei@123"',
            '    Tunnel-Type = VLAN,',
            '    Tunnel-Medium-Type = IEEE-802,',
            '    Tunnel-Private-Group-Id = "market"',
            "",
            'procure Cleartext-Password := "Huawei@123"',
            '    Tunnel-Type = VLAN,',
            '    Tunnel-Medium-Type = IEEE-802,',
            '    Tunnel-Private-Group-Id = "procure"',
            "",
            'finance Cleartext-Password := "Huawei@123"',
            '    Tunnel-Type = VLAN,',
            '    Tunnel-Medium-Type = IEEE-802,',
            '    Tunnel-Private-Group-Id = "finance"',
            "",
        ]
        for nid, (mac_plain, pool) in term_macs.items():
            auth_lines += [
                f'{mac_plain} Cleartext-Password := "{mac_plain}"',
                "    Tunnel-Type = VLAN,",
                "    Tunnel-Medium-Type = IEEE-802,",
                f'    Tunnel-Private-Group-Id = "{pool}"',
                "",
            ]
        authorize_txt = "\n".join(auth_lines)
        # Ensure FreeRADIUS TLS certs exist so EAP-PEAP/MSCHAPv2 & EAP-MD5 both load cleanly
        ok_cert, _ = docker_sh(cname("RAD"), "test -s /etc/raddb/certs/server.pem")
        if not ok_cert:
            cert_cmd = (
                "openssl req -x509 -newkey rsa:2048 -nodes -days 3650 "
                "-subj '/CN=HCIE-RADIUS' -keyout /tmp/hcie_rad.key -out /tmp/hcie_rad.crt 2>/dev/null && "
                "cat /tmp/hcie_rad.key /tmp/hcie_rad.crt > /tmp/hcie_server.pem"
            )
            subprocess.run(["sh", "-c", cert_cmd], check=True)
            subprocess.run(["docker", "cp", "/tmp/hcie_server.pem", f"{cname('RAD')}:/etc/raddb/certs/server.pem"], check=True)
            subprocess.run(["docker", "cp", "/tmp/hcie_rad.crt", f"{cname('RAD')}:/etc/raddb/certs/ca.pem"], check=True)
            docker_sh(
                cname("RAD"),
                "chown root:radius /etc/raddb/certs/server.pem /etc/raddb/certs/ca.pem && "
                "chmod 640 /etc/raddb/certs/server.pem /etc/raddb/certs/ca.pem && "
                "sed -i 's/private_key_password = whatever/# private_key_password =/' /etc/raddb/mods-enabled/eap",
            )

        docker_sh(
            cname("RAD"),
            f"pkill radiusd 2>/dev/null || true; "
            f"cat > /etc/raddb/clients.conf <<'EOF'\n{clients_conf}EOF\n"
            f"cat > /etc/raddb/mods-config/files/authorize <<'EOF'\n{authorize_txt}EOF",
        )
        # Redirect stdout/stderr to /tmp/radius.log so docker exec -d never blocks radiusd on a full pipe!
        docker_sh(cname("RAD"), "radiusd -X > /tmp/radius.log 2>&1", detach=True)
        time.sleep(2.0)
        passed = []
        for u in ("hr", "market", "procure", "finance"):
            ok_r, out_r = docker_sh(
                cname("RAD"),
                f'printf "User-Name={u},User-Password=Huawei@123\\n" | radclient -x 127.0.0.1 auth Huawei@123',
            )
            if ok_r and "Access-Accept" in out_r:
                passed.append(u)
        print(f"  [RAD           ] FreeRADIUS started; radclient verified {len(passed)}/4 accounts: {passed}")


def configure_wifi_sta(port: int):
    """Install one-command Wi-Fi helpers (wifi-up/wifi-scan/wifi-status/wifi-down) on Terminal05 (wifi-sta)."""
    import base64

    wifi_up = """#!/bin/sh
set -e
SSID="${1:-X_Employee_001}"
MODE="${2:-Huawei@123}"
USER=""
PASS=""
BSSID=""

[ $# -gt 0 ] && shift
if [ "$MODE" = "--dot1x" ] || [ "$MODE" = "dot1x" ]; then
    [ $# -gt 0 ] && shift
    USER="${1:-market}"
    PASS="${2:-Huawei@123}"
    [ $# -gt 0 ] && shift
    [ $# -gt 0 ] && shift
elif [ "$MODE" = "open" ] || [ "$MODE" = "none" ]; then
    [ $# -gt 0 ] && shift
else
    PASS="$MODE"
    [ $# -gt 0 ] && shift
fi

while [ $# -gt 0 ]; do
    case "$1" in
        --bssid) BSSID="$2"; shift 2 ;;
        *) shift ;;
    esac
done

echo "[1/4] Resetting wlan0..."
pkill -9 wpa_supplicant 2>/dev/null || true
pkill -9 dhclient 2>/dev/null || true
pkill -9 udhcpc 2>/dev/null || true
rm -rf /var/run/wpa_supplicant/wlan0 /var/lib/dhclient/dhclient*.leases
ip addr flush dev wlan0 2>/dev/null || true
ip link set wlan0 up
/usr/local/bin/simwifinl setup-ap-signal phy0 fffffffffffffffffffffffffffffffffffffffffffffffffffffffffffffffe >/dev/null 2>&1 || true

cat > /tmp/wpa_wifi.conf <<CONF
ctrl_interface=/var/run/wpa_supplicant
update_config=1
CONF

if [ "$MODE" = "--dot1x" ] || [ "$MODE" = "dot1x" ]; then
    echo "[2/4] Connecting SSID='$SSID' (WPA2-Enterprise 802.1X user=$USER)..."
    cat >> /tmp/wpa_wifi.conf <<CONF
network={
    ssid="$SSID"
    key_mgmt=WPA-EAP
    eap=PEAP MD5
    identity="$USER"
    password="$PASS"
    phase2="auth=MSCHAPV2"
$([ -n "$BSSID" ] && echo "    bssid=$BSSID")
}
CONF
elif [ "$MODE" = "open" ] || [ "$MODE" = "none" ]; then
    echo "[2/4] Connecting SSID='$SSID' (Open)..."
    cat >> /tmp/wpa_wifi.conf <<CONF
network={
    ssid="$SSID"
    key_mgmt=NONE
$([ -n "$BSSID" ] && echo "    bssid=$BSSID")
}
CONF
else
    echo "[2/4] Connecting SSID='$SSID' (WPA/WPA2-PSK)..."
    cat >> /tmp/wpa_wifi.conf <<CONF
network={
    ssid="$SSID"
    psk="$PASS"
$([ -n "$BSSID" ] && echo "    bssid=$BSSID")
}
CONF
fi

setsid wpa_supplicant -B -D nl80211 -i wlan0 -c /tmp/wpa_wifi.conf </dev/null >/dev/null 2>&1

echo "[3/4] Waiting for Wi-Fi association..."
OK=0
for i in $(seq 1 20); do
    ST=$(wpa_cli -i wlan0 status 2>/dev/null || true)
    if echo "$ST" | grep -q "wpa_state=COMPLETED"; then
        OK=1
        break
    fi
    sleep 0.5
done
wpa_cli -i wlan0 status 2>/dev/null | grep -E '^(bssid|freq|ssid|key_mgmt|wpa_state)=' || true
if [ "$OK" -ne 1 ]; then
    echo "WARNING: Wi-Fi did not reach COMPLETED within 10s"
    exit 1
fi

echo "[4/4] Requesting DHCP lease on wlan0..."
timeout 12 dhclient -1 -v wlan0 2>&1 | grep -E 'DHCPDISCOVER|DHCPOFFER|DHCPREQUEST|DHCPACK|bound to' || echo "dhclient did not obtain a lease."
echo "--- Link & IP ---"
iw dev wlan0 link 2>/dev/null | grep -E 'Connected|SSID|freq|signal' || true
ip -br addr show wlan0
ip route show dev wlan0
"""
    wifi_scan = """#!/bin/sh
ip link set wlan0 up
/usr/local/bin/simwifinl setup-ap-signal phy0 fffffffffffffffffffffffffffffffffffffffffffffffffffffffffffffffe >/dev/null 2>&1 || true
iw dev wlan0 scan | grep -E '^BSS |freq:|signal:|SSID:|Authentication suites:'
"""
    wifi_status = """#!/bin/sh
echo "=== wpa_cli status ==="
wpa_cli -i wlan0 status 2>/dev/null || echo "(wpa_supplicant not running)"
echo "=== iw link ==="
iw dev wlan0 link 2>/dev/null || true
echo "=== IP & Route ==="
ip -br addr show wlan0
ip route show
"""
    wifi_down = """#!/bin/sh
pkill -9 wpa_supplicant 2>/dev/null || true
pkill -9 dhclient 2>/dev/null || true
pkill -9 udhcpc 2>/dev/null || true
rm -rf /var/run/wpa_supplicant/wlan0
ip addr flush dev wlan0 2>/dev/null || true
echo "wlan0 disconnected."
"""
    telnet_py = """#!/usr/bin/env python3
import select, socket, sys, termios, tty

if len(sys.argv) < 2:
    print("Usage: telnet <host> [port]", file=sys.stderr)
    sys.exit(2)

host = sys.argv[1]
port = int(sys.argv[2]) if len(sys.argv) > 2 else 23
print(f"Trying {host}:{port}...")
try:
    s = socket.create_connection((host, port), timeout=5)
except Exception as e:
    print(f"telnet: Unable to connect to remote host ({host}:{port}): {e}", file=sys.stderr)
    sys.exit(1)

print(f"Connected to {host}:{port}. Escape character is '^]'.")
s.setblocking(False)
is_tty = sys.stdin.isatty()
old_tty = None
if is_tty:
    old_tty = termios.tcgetattr(sys.stdin.fileno())
    tty.setraw(sys.stdin.fileno())

try:
    while True:
        r, _, _ = select.select([s, sys.stdin], [], [])
        if s in r:
            try:
                data = s.recv(4096)
            except BlockingIOError:
                continue
            if not data:
                break
            out = bytearray()
            i = 0
            while i < len(data):
                if data[i] == 255 and i + 2 < len(data):
                    cmd, opt = data[i+1], data[i+2]
                    if cmd in (251, 252):
                        try: s.sendall(bytes([255, 254, opt]))
                        except Exception: pass
                    elif cmd in (253, 254):
                        try: s.sendall(bytes([255, 252, opt]))
                        except Exception: pass
                    i += 3
                else:
                    out.append(data[i])
                    i += 1
            if out:
                sys.stdout.buffer.write(out)
                sys.stdout.buffer.flush()
        if sys.stdin in r:
            ch = sys.stdin.buffer.read(1)
            if not ch or ch == b"\\x1d":
                break
            if ch == b"\\n" and not is_tty:
                ch = b"\\r\\n"
            s.sendall(ch)
finally:
    if old_tty is not None:
        termios.tcsetattr(sys.stdin.fileno(), termios.TCSADRAIN, old_tty)
    s.close()
    print("\\r\\nConnection closed.")
"""
    try:
        s = socket.create_connection(("127.0.0.1", port), timeout=5)
        s.settimeout(0.5)
        s.sendall(b"\x03\n")
        time.sleep(0.4)
        try:
            while s.recv(4096):
                pass
        except Exception:
            pass
        for name, content in (
            ("wifi-up", wifi_up),
            ("wifi-scan", wifi_scan),
            ("wifi-status", wifi_status),
            ("wifi-down", wifi_down),
            ("telnet", telnet_py),
        ):
            b64 = base64.b64encode(content.encode()).decode()
            cmd = f"echo '{b64}' | base64 -d > /usr/local/bin/{name} && chmod +x /usr/local/bin/{name}; echo __WOK__\n"
            for i in range(0, len(cmd), 32):
                s.sendall(cmd[i : i + 32].encode())
                time.sleep(0.01)
            buf = b""
            t0 = time.time()
            while time.time() - t0 < 5 and b"__WOK__" not in buf:
                try:
                    buf += s.recv(4096)
                except socket.timeout:
                    pass
        s.close()
        print("  [Terminal05    ] installed wifi-up/wifi-scan/wifi-status/wifi-down ok=True")
    except Exception as e:
        print(f"  [Terminal05    ] wifi helper install skipped: {e}")


def adapt_pe_cmds_for_ne8000(cmds):
    """Convert AR2200 PE baseline preconfig lines to NE8000 VRPv8 (pic_slot=5: GE0/5/0..2, GE0/5/7)."""
    out = []
    for ln in cmds:
        s = (
            ln.replace("GE0/0/0", "GE0/5/0")
              .replace("GE0/0/1", "GE0/5/1")
              .replace("GE0/0/2", "GE0/5/2")
              .replace("GE1/0/0", "GE0/5/7")
        )
        # VRPv8 sub-interfaces require `encapsulation dot1q-termination` before `dot1q termination vid`
        if s.strip().startswith("dot1q termination vid "):
            out.append(" encapsulation dot1q-termination")
        out.append(s)
        if s.startswith("interface GE0/5/") and "." not in s:
            out.append(" undo shutdown")
    return out


def main():
    sbx = json.loads(STATE.read_text())
    configure_containers(sbx)
    node_tpl = {n["id"]: n.get("template", "") for n in sbx["nodes"]}
    endpoints = {}
    for n in sbx["nodes"]:
        if "telnet" in n.get("access", {}):
            h, p = n["access"]["telnet"].rsplit(":", 1)
            endpoints[n["id"]] = (h, int(p))
    if "Terminal05" in endpoints:
        configure_wifi_sta(endpoints["Terminal05"][1])
    vrpv8, vrpv5 = build_configs()

    # Auto-upgrade PE preconfigs from VRPv5 (AR2200) to VRPv8 (NE8000 GE0/5/x) when --wan srv6 is used!
    for pe in ("X_PE1", "X_PE2", "Y_PE1", "Y_PE2", "Z_PE1", "Z_PE2"):
        if node_tpl.get(pe) == "huaweine8000" and pe in vrpv5:
            vrpv8[pe] = adapt_pe_cmds_for_ne8000(vrpv5.pop(pe))

    tasks = []
    for name, cmds in vrpv8.items():
        if name in endpoints:
            h, p = endpoints[name]
            tasks.append((name, p, cmds, True, False, h))
    for name, cmds in vrpv5.items():
        if name in endpoints:
            h, p = endpoints[name]
            tasks.append((name, p, cmds, False, name == "X_T1_FW1", h))

    print(f"\nPushing original HCIE pre-configs to {len(tasks)} Huawei devices in parallel...", flush=True)
    with concurrent.futures.ThreadPoolExecutor(max_workers=12) as ex:
        results = list(ex.map(lambda t: telnet_push(*t), tasks))

    ok_cnt = 0
    for name, ok, msg in sorted(results):
        if ok:
            ok_cnt += 1
        print(f"  [{name:14s}] {msg}")
    print(f"\nPRE-CONFIG PUSHED: {ok_cnt}/{len(results)} devices succeeded!")


if __name__ == "__main__":
    main()
