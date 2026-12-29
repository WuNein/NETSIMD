"""Configure the S5700 after both neighbor switches are ready."""
from configure import config
from cli import run

commands = ["", "system-view", "vlan batch 101 to 104"]
for i, ip in enumerate([1, 13, 17, 21], 1):
    commands.extend([
        f"interface g0/0/{i}", "port link-type access",
        f"port default vlan {100+i}", "stp edged-port enable", "quit",
        f"interface vlanif {100+i}", f"ip address 10.1.200.{ip} 30", "quit",
    ])
shared = config("S67")
first_route = next(i for i, cmd in enumerate(shared) if cmd.startswith("ip route-static"))
print(run("CORE", commands + shared[first_route:] + ["display ip interface brief"]))
