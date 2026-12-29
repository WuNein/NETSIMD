"""Trust on first use for the isolated lab only."""
import socket
import paramiko
from automation import KEYS, HOST, S5700

keys=paramiko.HostKeys()
for port in ([22] if S5700 else [22,830]):
    with socket.create_connection((HOST,port),10) as sock:
        with paramiko.Transport(sock) as t:
            t.start_client(timeout=10)
            key=t.get_remote_server_key()
            print(port,key.get_name(),key.fingerprint)
            keys.add(HOST if port==22 else f"[{HOST}]:830",key.get_name(),key)
with KEYS.open('x') as f:
    for host in keys:
        for key in keys[host].values():
            f.write(f"{host} {key.get_name()} {key.get_base64()}\n")
