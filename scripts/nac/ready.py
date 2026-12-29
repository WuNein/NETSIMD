"""Check live NAC state on each trunk before starting lab clients."""
import re
import time

from check_native import query
from config import push


def missing(device):
    dot = query(device, "display dot1x")
    mac = query(device, "display mac-authen")
    return [port for port in (2, 3)
            if not re.search(rf"Eth-Trunk{port} status: UP\s+802\.1x protocol is Enabled", dot)
            or not re.search(rf"Eth-Trunk{port} state: UP\.\s+MAC address authentication is enabled", mac)]


def ready(device, fresh=False):
    for attempt in range(6):
        ports = missing(device)
        if not ports:
            print(device, "Eth-Trunk2/3 ready for 802.1X and MAC authentication")
            return
        if fresh and attempt == 2:
            # Only in the freshly created, empty lab. Never disturb live users.
            table = query(device, "display access-user")
            if re.search(r"(?i)\b[0-9a-f]{4}(?:-[0-9a-f]{4}){2}\b", table):
                raise RuntimeError(f"{device} already has client sessions")
            for port in ports:
                interface = f"interface Eth-Trunk {port}"
                cfg = query(device, "display current-configuration " + interface)
                if "authentication-profile Employee" not in cfg:
                    raise RuntimeError(cfg)
                if not push(device, ["system-view", interface, "undo authentication-profile",
                                     "authentication-profile Employee", "return"]):
                    raise RuntimeError(f"{device} {interface} could not activate Employee")
        time.sleep(3)
    raise RuntimeError(f"{device} missing active NAC on trunks {ports}")


if __name__ == "__main__":
    for device in ("AGG1", "AGG2"):
        ready(device)
