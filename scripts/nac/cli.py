import json, socket, time, sys
from concurrent.futures import ThreadPoolExecutor
from pathlib import Path

nodes = {n["id"]:n for n in json.loads(Path("lab.json").read_text())["nodes"]}

def run(name, commands):
    host,port=nodes[name]["access"]["telnet"].split(":")
    with socket.create_connection((host,int(port)),5) as s:
        s.settimeout(.18)
        out=bytearray()
        for cmd in commands:
            s.sendall(cmd.encode()+b"\r")
            time.sleep(.08)
            while True:
                try:
                    b=s.recv(65536)
                except socket.timeout:
                    break
                if not b:
                    raise EOFError(name)
                out.extend(b)
        return out.decode(errors="replace")

if __name__=="__main__":
    def show(n):
        print(n,run(n,sys.argv[2:] or [""]))
    with ThreadPoolExecutor(6) as pool:
        list(pool.map(show,[n for n in nodes if "telnet" in nodes[n]["access"] and n.startswith(sys.argv[1])]))
