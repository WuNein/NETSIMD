"""Check the two NETCONF transports on the isolated S5700."""
import socket
from automation import Switch, HOST

try:
    with socket.create_connection((HOST, 830), timeout=5):
        print("TCP 830 connected")
except OSError as exc:
    print("TCP 830:", exc)
switch = Switch()
switch.connect()
try:
    print("SSH 22 authenticated")
    channel = switch.client.get_transport().open_session(timeout=6)
    channel.settimeout(6)
    channel.invoke_subsystem("netconf")
    print(channel.recv(100))
except Exception as exc:
    print("SSH 22 NETCONF subsystem:", exc)
finally:
    switch.client.close()
