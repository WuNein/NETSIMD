"""Bootstrap only a fresh isolated lab through its netsimd serial console."""
from pathlib import Path
import re
import socket
import sys
import time

sys.path.insert(0, str(Path(__file__).resolve().parent.parent / "nac"))
from cli import nodes


def receive(sock):
    output = ""
    deadline = time.monotonic() + 90
    while time.monotonic() < deadline:
        buf = sock.recv(65536)
        if not buf:
            raise EOFError(output)
        output += buf.decode(errors="replace")
        if output.rstrip().endswith("modulus[default = 512]:"):
            return output
        if re.search(r"(?m)(?:^<[^\r\n]+>|^\[[^\r\n]+\]|\[Y/N\]:?)\s*\Z", output):
            return output
    raise TimeoutError(output)


def configure():
    host, port = nodes["AGG1"]["access"]["telnet"].split(":")
    with socket.create_connection((host, int(port)), 5) as sock:
        sock.settimeout(.5)
        try:
            while sock.recv(65536):
                pass
        except socket.timeout:
            pass
        sock.settimeout(60)
        for cmd in Path("switch.txt").read_text().splitlines():
            for _ in range(60):
                sock.sendall(cmd.encode()+b"\r")
                out = receive(sock)
                if cmd == "interface GigabitEthernet0/0/1" and "Wrong parameter" in out:
                    time.sleep(2)  # VRP5 console can open before the card registers.
                    continue
                if "system is busy" in out or "being recovering" in out:
                    time.sleep(4)
                    continue
                if "[Y/N]" in out and cmd.startswith(("local-user ", "ssh server-source ")):
                    sock.sendall(b"y\r")
                    out = receive(sock)
                if "Error:" in out or "[Y/N]" in out:
                    raise RuntimeError(out.replace("Huawei@123", "***"))
                break
            else:
                raise TimeoutError("VRP configuration not ready")
    print("X_T1_AGG1 bootstrap complete")


if __name__ == "__main__":
    configure()
