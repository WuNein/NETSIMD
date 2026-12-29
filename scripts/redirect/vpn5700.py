"""CORE mixed VRFs. Apply redirect after public next-hop ARP is ready."""
from configure import config, push

cmds = ["system-view", "vlan batch 51 to 55 60 101 to 105 201 to 204 208 209"]
for rd, name, vlans in [
    (1, "Employee", [51,52,53,54,55,60,208,209]),
    (2, "Guest", [101,102,103,104,105]),
]:
    cmds += [f"ip vpn-instance {name}", "ipv4-family", f"route-distinguisher 65001:{rd}", "quit", "quit"]
    for intf in [f"Vlanif{i}" for i in vlans] + [f"LoopBack{rd}"]:
        cmds += ["interface "+intf, "ip binding vpn-instance "+name, "quit"]
for port, (vlan, ip) in enumerate([(201,1),(204,13),(203,17),(202,21)],1):
    cmds += [f"interface g0/0/{port}", "port link-type access", f"port default vlan {vlan}",
             "stp edged-port enable", "quit", f"interface Vlanif{vlan}", f"ip address 10.1.200.{ip} 30", "quit"]
shared = config("S67")
cmds += shared[next(i for i,c in enumerate(shared) if c.startswith("ip route-static")):]
if __name__ == "__main__":
    raise SystemExit(0 if push("CORE",cmds) else 1)
