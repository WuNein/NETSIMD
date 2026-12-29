from cli import nodes, run, ThreadPoolExecutor

def config(name):
    t=int(name[3])
    lines=["screen-length 0 temporary","system-view","sysname "+name]
    if name.startswith("ACC"):
        lines.append("l2protocol-tunnel user-defined-protocol dot1x protocol-mac 0180-c200-0003 group-mac 0100-0000-0002")
        for port in (1,2,3):
            if port==1:
                lines.extend(["interface Eth-Trunk 1","quit","interface GE1/0/1","eth-trunk 1","quit"])
            lines.extend(["interface Eth-Trunk 1" if port==1 else f"interface GE1/0/{port}",
                          "l2protocol-tunnel user-defined-protocol dot1x enable","quit"])
    else:
        pools=[("market",11),("procure",21)] if t==1 else [("finance",31),("hr",41)]
        lines.extend(["vlan batch 60","interface GE1/0/4","port link-type access","port default vlan 60","quit"])
        if t==1:
            lines.extend(["interface GE1/0/1","port link-type access","port default vlan 60","quit"])
        lines.extend([ "interface Vlanif60",f"ip address 10.1.60.{2*t-1} 24","quit"])
        for pool,start in pools:
            lines.extend([f"vlan batch {start} to {start+4}",f"vlan pool {pool}",f"vlan {start} to {start+4}","quit"])
        mac=nodes[f"AP{t}"]["interfaces"][0]["mac"].replace(":","")
        ap="-".join(mac[i:i+4] for i in (0,4,8))
        lines.extend(f"""radius-server template Employee
radius-server shared-key cipher Huawei@123
radius-server authentication 10.1.60.2 1812
radius-server accounting 10.1.60.2 1813
undo radius-server user-name domain-included
quit
radius local-ip 10.1.60.{2*t-1}
radius-server authorization 10.1.60.2 shared-key cipher Huawei@123
aaa
authentication-scheme Employee
authentication-mode radius
quit
accounting-scheme Employee
accounting-mode radius
quit
authorization-scheme Employee
authorization-mode none
quit
domain Employee
authentication-scheme Employee
accounting-scheme Employee
authorization-scheme Employee
radius-server Employee
quit
authentication-scheme ap_noauthen
authentication-mode none
quit
domain ap_noauthen
authentication-scheme ap_noauthen
quit
quit
domain ap_noauthen mac-authen force mac-address {ap} mask ffff-ffff-ffff
mac-access-profile name Employee
quit
dot1x-access-profile name Employee
dot1x authentication-method eap
quit
authentication-profile name Employee
mac-access-profile Employee
dot1x-access-profile Employee
authentication dot1x-mac-bypass
access-domain Employee force
quit""".splitlines())
        for p in (2,3):
            lines.extend([f"interface Eth-Trunk {p}","quit",f"interface GE1/0/{p}",f"eth-trunk {p}","quit",f"interface Eth-Trunk {p}",
                          "port link-type hybrid","authentication-profile Employee","quit"])
    return lines+["return"]

def push(n, commands=None):
    import socket, time, re
    host,port=nodes[n]["access"]["telnet"].split(":")
    with socket.create_connection((host,int(port)),5) as s:
        s.settimeout(.4)
        while True:
            try:
                if not s.recv(65536):
                    raise EOFError(n)
            except socket.timeout:
                break
        def send(cmd):
            s.sendall(cmd.encode()+b"\r")
            out=""
            deadline=time.monotonic()+60
            while time.monotonic()<deadline:
                try:
                    b=s.recv(65536)
                except socket.timeout:
                    continue
                if not b:
                    raise EOFError(n)
                out+=b.decode(errors="replace")
                if re.search(r"(?m)^(?:<[^<>\r\n]+>|\[[^\r\n]+\])\s*\Z",out):
                    return out
                # A local AGG may idle out during remote ACC cold boot.
                if cmd == "" and out.rstrip().endswith("Password:"):
                    return send("Huawei@123")
                if "[Y/N]" in out.upper():
                    if cmd.startswith("test-aaa ") or ("shared-key" in cmd and "complexity" in out) or cmd=="authentication-mode none":
                        return out+send("y")
                    raise RuntimeError(n+out)
            raise TimeoutError(n+out)
        send("")
        for cmd in (commands or config(n)):
            for attempt in range(60):
                out=send(cmd)
                if cmd.startswith("sysname ") and f"[{n}]" not in out and "Error:" not in out:
                    continue
                if "system is busy" not in out and "being recovering" not in out:
                    break
                time.sleep(4)
            if cmd.startswith("sysname ") and f"[{n}]" not in out:
                raise RuntimeError(n + out)
            print(n,out.strip(),flush=True)
            if (cmd.startswith("test-aaa ") and "Account test succeed" not in out) or re.search(r"(?m)^Error:", out) or "being recovering" in out:
                send("return")
                return False
    return True

if __name__=="__main__":
    import sys
    with ThreadPoolExecutor(6) as pool:
        results=list(pool.map(push,sys.argv[1:] or [n for n in nodes if "telnet" in nodes[n]["access"]]))
    sys.exit(0 if all(results) else 1)
