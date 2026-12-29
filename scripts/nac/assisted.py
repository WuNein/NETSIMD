"""Finite wired NAC acceptance test. Only run on this disposable lab."""
import json
import re
import subprocess
import sys
import time
from concurrent.futures import ThreadPoolExecutor
from pathlib import Path

from config import nodes, push

sid = json.loads(Path("lab.json").read_text())["sandbox_id"]
pools = {"market": 11, "procure": 21, "finance": 31, "hr": 41}
pcs = {"ACC12":"market", "ACC13":"procure", "ACC22":"finance", "ACC23":"hr"}
switches = ["AGG1", "AGG2", *pcs]


def call(*cmd):
    p = subprocess.run(cmd, stdout=subprocess.PIPE, stderr=subprocess.STDOUT, text=True, timeout=40)
    if p.returncode:
        raise RuntimeError(f"{cmd[0]} failed: {p.stdout[-600:]}")
    return p.stdout


def auth(t, *cmd):
    return call("docker","exec",f"{sid}-auth{t}",*cmd)


def host(name, *cmd):
    return call("docker","exec",f"netsim-{sid}-{name}",*cmd)


def configure(sw, lines):
    if not push(sw, ["system-view", *lines, "return"]):
        raise RuntimeError(f"{sw}: configuration failed")


def access(port, vlan):
    return [f"interface GE1/0/{port}", "port link-type access", f"port default vlan {vlan}",
            "stp edged-port enable", "quit"]


def setup(sw):
    t = int(sw[3])
    vlans = [11,21] if t==1 else [31,41]
    vlans.append(50)
    tagged = " ".join(map(str,vlans))
    lines = [f"vlan batch {tagged}"]
    if sw.startswith("AGG"):
        lines += access(6,60)
        for p in (2,3):
            lines += [f"interface Eth-Trunk {p}", "undo authentication-profile",
                      f"port hybrid tagged vlan {tagged}", "quit"]
        for v in vlans:
            lines += [f"interface Vlanif{v}", f"ip address 10.{t}.{v}.1 24", "quit"]
    else:
        lines += ["vlan batch 90 91", "interface Eth-Trunk 1",
                  "undo l2protocol-tunnel user-defined-protocol dot1x enable",
                  "port link-type hybrid", f"port hybrid tagged vlan {tagged}", "quit"]
        lines += access(2,90) + access(3,91) + access(4,90) + access(5,91)
        lines += ["interface GE1/0/4", "l2protocol-tunnel user-defined-protocol dot1x enable", "quit"]
    configure(sw,lines)


def parallel(fn, names):
    with ThreadPoolExecutor(6) as executor:
        return list(executor.map(fn,names))


def addr(name):
    return nodes[name]["interfaces"][0]["mac"].lower()


def port_info(sw):
    t, p = map(int,sw[-2:])
    return t, (p-2)*2+1, ("AP" if p==2 else "MAC")+str(t)


def ping(name,t,vlan,expect):
    ip = f"10.{t}.{vlan}"
    host(name,"ip","addr","replace",f"{ip}.{10 if name in pcs.values() else 20}/24","dev","eth0")
    result = host(name,"sh","-c",f"ping -c 3 -W 1 {ip}.1 || true")
    m = re.search(r"(\d+) packets received",result)
    if not m or (int(m[1])>0)!=expect:
        raise RuntimeError(name+" "+result)
    print(f"{name} vlan={vlan} gateway={ip}.1 replies={m[1]}/3",flush=True)


def eap_pool(sw):
    t,i,_=port_info(sw)
    user=pcs[sw]
    mac=addr(user)
    station=auth(t,"hostapd_cli","-i",f"eth{i}","sta",mac)
    if "[AUTHORIZED]" not in station or f"dot1xAuthSessionUserName={user}\n" not in station:
        raise RuntimeError(f"{user}: unauthorized")
    logs=call("docker","logs",f"{sid}-auth{t}")
    for record in reversed(logs.split("RADIUS message: code=2 (Access-Accept)")[1:]):
        reply=record.split("RADIUS packet matching")[0]
        if f"eth{i}: STA {mac} RADIUS: Received" in reply:
            attr=re.search(r"Attribute 81 .*?\n\s*Value: ([0-9a-f]+)",reply)
            if attr:
                return bytes.fromhex(attr[1]).decode()
    raise RuntimeError(f"{user}: missing RADIUS pool")


def observe(sw):
    t,i,name=port_info(sw)
    # Capture the actual ARP sender on the isolated terminal segment.
    args=["docker","exec",f"{sid}-auth{t}","timeout","12","tcpdump","-l","-enn",
          "-i",f"eth{i+1}","-c","1","arp"]
    with subprocess.Popen(args,stdout=subprocess.PIPE,text=True,stderr=subprocess.DEVNULL) as proc:
        time.sleep(.8)
        host(name,"sh","-c","ip addr replace 192.0.2.10/24 dev eth0; ping -c 1 -W 1 192.0.2.254 || true")
        frame=proc.communicate(timeout=15)[0]
    match=re.search(r"([0-9a-f:]{17}) >",frame)
    if not match or match[1]!=addr(name):
        raise RuntimeError(name+" missing or unexpected source "+frame)
    if match[1]==addr(f"AP{t}"):
        print(name,match[1],"ap_noauthen",flush=True)
        return 50
    mac=match[1].replace(":","")
    reply=auth(t,"radtest",mac,mac,"10.1.60.2","0","Huawei@123","0",f"10.1.60.1{t}")
    pool=re.search(r'Tunnel-Private-Group-Id:0 = "(\w+)"',reply)
    if "Received Access-Accept" not in reply or not pool:
        raise RuntimeError(name+" MAC rejected")
    print(name,match[1],"RADIUS PAP",pool[1],flush=True)
    return pools[pool[1]]


def assign(sw,pc_vlan,other_vlan):
    configure(sw,["interface GE1/0/2",f"port default vlan {pc_vlan}","quit",
                  "interface GE1/0/3",f"port default vlan {other_vlan}","quit"])


def admit(sw):
    t,i,other=port_info(sw)
    user=pcs[sw]
    pool=eap_pool(sw)
    if pool!=user:
        raise RuntimeError(f"{user}: unexpected pool {pool}")
    assigned=observe(sw)
    if assigned!=(50 if i==1 else pools[user]):
        raise RuntimeError(other+" unexpected VLAN")
    print(user,"EAP success",pool,flush=True)
    assign(sw,pools[pool],assigned)
    ping(user,t,pools[pool],True)
    # A second host in the same VLAN must use its own address.
    ping(other,t,assigned,True)


def revoke(sw):
    t,i,other=port_info(sw)
    assign(sw,90,91)
    auth(t,"hostapd_cli","-i",f"eth{i}","deauthenticate",addr(pcs[sw]))
    ping(pcs[sw],t,pools[pcs[sw]],False)
    ping(other,t,50 if i==1 else pools[pcs[sw]],False)


if __name__=="__main__":
    mode=sys.argv[1]
    if mode=="setup":
        parallel(setup,switches)
    elif mode=="admit":
        parallel(admit,pcs)
    elif mode=="revoke":
        parallel(revoke,pcs)
    elif mode=="deny":
        ping("market",1,11,False)
    else:
        raise SystemExit("setup | deny | admit | revoke")
