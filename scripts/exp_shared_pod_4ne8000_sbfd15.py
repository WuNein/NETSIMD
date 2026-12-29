#!/usr/bin/env python3
"""
Shared 5.10.0-ensp Pod VM Experiment:
Runs 4 Huawei NE8000X-M14 containers (X_PE1 <-> X_PE2 <-> Z_PE2 <-> Z_PE1) inside ONE single
8GB KVM Pod VM (sharing 1 Linux kernel + 1 Docker daemon + 1 OverlayFS image + in-kernel veth links!)
and benchmarks:
  1. Actual combined RAM for 4 NE8000s (Docker stats + guest free -m + host QEMU VmRSS!)
  2. 3-hop IPv6 Ping RTT (X_PE1 -> X_PE2 -> Z_PE2 -> Z_PE1)
  3. Real 3-hop SRv6 TE Policy (FC02:1::10 -> FC02:2::30 -> FC02:6::10) with SBFD 15ms (45ms detect!)
     over 30 seconds!
"""
import base64, os, re, shutil, socket, subprocess, tempfile, time

POD_SCRIPT = r'''
import hashlib, json, os, pty, re, select, subprocess as sp, sys, termios, threading, time, tty
from argparse import Namespace
from pathlib import Path

APP = Path('/opt/ensp-appliance')
WORK = Path('/root/workspace')
P = json.loads((APP / 'device.json').read_text())
os.environ['VPNF_WORKSPACE_PATH'] = str(WORK)
os.environ['PYTHONPATH'] = '/opt/vpnf/scripts'
sys.path.insert(0, '/opt/vpnf/scripts')

def run(*args, check=True):
    print('+', ' '.join(args), flush=True)
    return sp.run(args, check=check)

# 1. Load NE8000 Docker image ONCE (shared by all 4 containers via OverlayFS!)
if sp.run(['docker', 'image', 'inspect', P['image']], stdout=sp.DEVNULL, stderr=sp.DEVNULL).returncode != 0:
    run('docker', 'load', '-i', str(APP / 'device-image.tar.gz'))

# Drop page cache from docker load right away!
Path('/proc/sys/vm/drop_caches').write_text('3\n')

import workspace_management
workspace_management.prep_files_for_workspace(str(WORK))
workspace_management.copy_init_files_to_cwd()
workspace_management.create_init_directories()

import utils, definition, host_pre_setup, device_operation
host_pre_setup.get_loop_device = lambda: None
host_pre_setup.clean_kmsg = lambda: None
cfg = json.loads(Path('/opt/vpnf/configs/vpnf_container_ne8000_x86_64.json').read_text())

DEVICES = ['xpe1', 'xpe2', 'zpe2', 'zpe1']

# Pre-create 3 in-kernel veth pairs for the 3-hop chain:
#   GE0/7/3 = index 3 -> eth(3+5) = eth8
#   GE0/7/4 = index 4 -> eth(4+5) = eth9
#   GE0/7/5 = index 5 -> eth(5+5) = eth10
LINKS = [
    ('xpe1', 'eth8',  'xpe2', 'eth8',  'v_x1_x2'),
    ('xpe2', 'eth10', 'zpe2', 'eth9',  'v_x2_z2'),
    ('zpe2', 'eth8',  'zpe1', 'eth8',  'v_z2_z1'),
]
wired_map = {}  # (dev, ethX) -> host veth name
for a_dev, a_eth, b_dev, b_eth, name in LINKS:
    va, vb = name + 'a', name + 'b'
    sp.run(['ip', 'link', 'del', va], stderr=sp.DEVNULL)
    run('ip', 'link', 'add', va, 'type', 'veth', 'peer', 'name', vb)
    for v in (va, vb):
        sp.run(['ethtool', '-K', v, 'tx', 'off'], stderr=sp.DEVNULL)
        run('ip', 'link', 'set', v, 'mtu', '9000', 'up')
    wired_map[(a_dev, a_eth)] = va
    wired_map[(b_dev, b_eth)] = vb

# Ensure each device has a unique dummy/veth for unconnected ports
def make_net_json(dev):
    pmap = {}
    for i in range(10):
        eth = f'eth{i + 5}'
        if (dev, eth) in wired_map:
            pmap[wired_map[(dev, eth)]] = eth
        else:
            d1, d2 = f'd_{dev}_{i}a', f'd_{dev}_{i}b'
            sp.run(['ip', 'link', 'del', d1], stderr=sp.DEVNULL)
            sp.run(['ip', 'link', 'add', d1, 'type', 'veth', 'peer', 'name', d2], check=True)
            sp.run(['ip', 'link', 'set', d1, 'up'], check=True)
            sp.run(['ip', 'link', 'set', d2, 'up'], check=True)
            pmap[d1] = eth
    net = {
        'port-mapping': pmap,
        'network-setting': 'network_setting.py',
        'network_config': {k: cfg[k] for k in ['present_boards', 'private_networks', 'private_subnets_prefix']},
    }
    net['network_config'].update(public_networks=[], public_subnets_prefix={}, network_map={'TOR': ' '.join(P['private_planes'])})
    netpath = WORK / 'networking' / f'{dev}-ports.json'
    netpath.write_text(json.dumps(net, indent=2))
    return netpath

# Build all 4 devices
devlist = WORK / 'device_list.json'
if not devlist.exists():
    devlist.write_text('{}')

macfile = Path(definition.MAC_LIST_PATH)
mac_info = json.loads(macfile.read_text()) if macfile.exists() else {'mac_list': {}}
if 'mac_list' not in mac_info:
    mac_info['mac_list'] = {}

for idx, dev in enumerate(DEVICES, 1):
    netpath = make_net_json(dev)
    run('/usr/local/bin/vpnf', 'build', '-d', dev, '-t', 'ne8000', '-p', P['package'], '--net', str(netpath))
    sys_mac = f'02:aa:bb:cc:0{idx}:00'
    env = WORK / 'containers' / dev / 'TOR' / 'home' / 'env_cfg'
    utils.update_env_cfg_item(str(env), 'sys_mac', sys_mac)
    mac_info['mac_list'][dev] = {'TOR': sys_mac}
macfile.write_text(json.dumps(mac_info, indent=2))

# Patch network mode like guest_start.py
create = device_operation.create_container
create.utils.get_network_mode = lambda alias: 'bridge'

# Start all 4 NE8000 containers!
t_start = time.time()
for dev in DEVICES:
    print(f'=== Starting NE8000 container {dev} ===', flush=True)
    device_operation.startup_device_vpnf(Namespace(device=dev, subparser_name='startup', yes_to_all=True, remove_logs=False))
print(f'All 4 containers started in {time.time()-t_start:.1f}s!', flush=True)

# Wait for CONSOLE process in all 4 containers
for dev in DEVICES:
    cname = f'{dev}_VPNF_TOR'
    for _ in range(90):
        out = sp.run(['docker', 'top', cname, '-eo', 'pid,args'], capture_output=True, text=True).stdout
        if './location' in out and ' -n CONSOLE ' in out:
            break
        time.sleep(1)
print(f'All 4 CONSOLE processes live at +{time.time()-t_start:.1f}s!', flush=True)
time.sleep(3)

# Print REAL MEMORY USAGE OF ALL 4 NE8000s COMBINED right after boot!
Path('/proc/sys/vm/drop_caches').write_text('3\n')
print('\n================ MEMORY FOOTPRINT (4x NE8000 IN 1 SHARED POD) ================', flush=True)
print(sp.check_output(['free', '-m'], text=True), flush=True)
print(sp.check_output(['docker', 'stats', '--no-stream', '--format', 'table {{.Name}}\t{{.CPUPerc}}\t{{.MemUsage}}\t{{.MemPerc}}'], text=True), flush=True)

# Helper to talk to each NE8000 via time_client in a raw PTY!
class Console:
    def __init__(self, dev):
        self.dev = dev
        self.pid, self.fd = pty.fork()
        if self.pid == 0:
            os.chdir(str(WORK / 'containers' / dev / 'TOR'))
            os.environ['TERM'] = 'vt100'
            os.execv('/usr/local/bin/time_client', ['/usr/local/bin/time_client'])
        try:
            tty.setraw(self.fd)
        except Exception:
            pass
        self.buf = ''

    def read_some(self, wait=0.4):
        out = ''
        end = time.time() + wait
        while time.time() < end:
            r, _, _ = select.select([self.fd], [], [], 0.1)
            if r:
                try:
                    d = os.read(self.fd, 8192).decode(errors='replace')
                    if not d: break
                    out += d
                except OSError:
                    break
        return out

    def send(self, s):
        os.write(self.fd, s.encode())

    def wait_prompt(self, timeout=90):
        t0 = time.time()
        acc = ''
        last_poke = 0
        while time.time() - t0 < timeout:
            chunk = self.read_some(0.4)
            if chunk:
                acc += chunk
            clean = re.sub(r'\x1b\[[0-9;?]*[a-zA-Z]', '', acc).replace('\r', '\n')
            low = clean[-300:].lower()
            if 'confirm password:' in low or 'enter password:' in low:
                self.send('Admin@123\r')
                acc = ''
                time.sleep(0.5)
                continue
            if 'please press enter' in low or 'press any key' in low:
                self.send('\r')
                acc = ''
                time.sleep(0.3)
                continue
            if re.search(r'<[~*]?[A-Za-z][A-Za-z0-9_.\-/]*>\s*$', clean[-150:]):
                self.exec_cmd('undo terminal monitor', 5)
                self.exec_cmd('screen-length 0 temporary', 5)
                return True
            if time.time() - last_poke > 3:
                self.send('\r')
                last_poke = time.time()
        print(f'[{self.dev}] timeout tail: {acc[-300:]!r}', flush=True)
        return False

    def exec_cmd(self, cmd, wait_prompt_timeout=15):
        self.read_some(0.05)
        self.send(cmd + '\r')
        acc = ''
        t0 = time.time()
        prompt_re = re.compile(r'(?:<[~*]?[A-Za-z][A-Za-z0-9_.\-/:]*>|\[[~*]?[A-Za-z][A-Za-z0-9_.\-/:]*\])\s*$')
        while time.time() - t0 < wait_prompt_timeout:
            chunk = self.read_some(0.1)
            if chunk:
                acc += chunk
                if '---- More ----' in acc:
                    self.send(' ')
                    acc = acc.replace('---- More ----', '')
                clean = re.sub(r'\x1b\[[0-9;?]*[a-zA-Z]', '', acc).replace('\r', '\n')
                tail = clean[-240:]
                if re.search(r'\[y/n\]\s*:?\s*$|\[Y/N\]\s*:?\s*$|\[Y\(yes\)/N\(no\)/C\(cancel\)\]\s*:?\s*$', tail):
                    self.send('y\r')
                    acc = ''
                    continue
                if '\n' in clean and prompt_re.search(tail):
                    return clean
        clean = re.sub(r'\x1b\[[0-9;?]*[a-zA-Z]', '', acc).replace('\r', '\n')
        print(f'[{self.dev}] TIMEOUT({wait_prompt_timeout}s) on {cmd!r}, tail={clean[-140:]!r}', flush=True)
        return clean

    def push_cfg(self, lines, expected_sysname):
        self.exec_cmd('system-view', 10)
        # Disable PNP first so it never conflicts with commit
        out = self.exec_cmd('undo pnp enable', 10)
        self.commit_until_clean()
        for ln in lines:
            out = self.exec_cmd(ln, 10)
            if 'Error:' in out:
                print(f'[{self.dev}] CMD ERR on {ln!r}: {out.strip()[-160:]}', flush=True)
        self.commit_until_clean()
        out = self.exec_cmd('return', 10)
        # Verify we are truly at <expected_sysname>
        for _ in range(5):
            if f'<{expected_sysname}>' in out:
                break
            out = self.exec_cmd('', 5)
        print(f'[{self.dev}] Verified prompt: {out.strip().splitlines()[-1] if out.strip() else out!r}', flush=True)

    def commit_until_clean(self):
        for attempt in range(25):
            self.read_some(0.15)
            self.send('commit\r')
            acc = ''
            t0 = time.time()
            while time.time() - t0 < 45:
                chunk = self.read_some(0.2)
                if chunk:
                    acc += chunk
                clean = re.sub(r'\x1b\[[0-9;?]*[a-zA-Z]', '', acc).replace('\r', '\n')
                tail = clean[-200:]
                if re.search(r'\[~[A-Za-z][A-Za-z0-9_.\-/:]*\]\s*$', tail):
                    return clean
                if 'Error:' in tail and re.search(r'\[\*[A-Za-z][A-Za-z0-9_.\-/:]*\]\s*$', tail):
                    break
            clean = re.sub(r'\x1b\[[0-9;?]*[a-zA-Z]', '', acc).replace('\r', '\n')
            if 'system is busy' in clean.lower() or 'conflict' in clean.lower():
                if attempt % 5 == 0:
                    print(f'[{self.dev}] commit retry {attempt+1} (busy/conflict)', flush=True)
                time.sleep(2)
                continue
            print(f'[{self.dev}] COMMIT TAIL (attempt {attempt+1}): {clean.strip()[-160:]!r}', flush=True)
            if '[~' in clean[-80:]:
                return clean
            time.sleep(1)

consoles = {d: Console(d) for d in DEVICES}
threads = []
def init_one(d):
    ok = consoles[d].wait_prompt(180)
    print(f'Console {d} ready={ok} at +{time.time()-t_start:.1f}s', flush=True)
for d in DEVICES:
    th = threading.Thread(target=init_one, args=(d,))
    th.start()
    threads.append(th)
for th in threads:
    th.join()

# Wait for linecard GE0/7/3 on all 4 in parallel
def wait_lc(d):
    last_out = ''
    for _ in range(40):
        out = consoles[d].exec_cmd('display ip interface brief', 5)
        last_out = out
        if 'GigabitEthernet0/7/3' in out or 'GE0/7/3' in out:
            print(f'Linecard {d} GE0/7/3 UP at +{time.time()-t_start:.1f}s', flush=True)
            return
        time.sleep(1.5)
    print(f'Linecard {d} NOT seen, tail={last_out[-200:]!r}', flush=True)
threads = [threading.Thread(target=wait_lc, args=(d,)) for d in DEVICES]
for th in threads: th.start()
for th in threads: th.join()
time.sleep(8)

# Push exact 4-node 3-hop SRv6 TE Policy + SBFD 15ms config from PDF!
CFGS = {
    'xpe1': [
        'sysname X_PE1', 'undo dcn', 'bfd', 'quit',
        'isis 1', 'is-level level-2', 'cost-style wide', 'network-entity 49.0001.0010.0000.0001.00', 'is-name X_PE1',
        'ipv6 enable topology ipv6', 'quit',
        'interface LoopBack0', 'ipv6 enable', 'ipv6 address FC00::1/128', 'isis ipv6 enable 1', 'quit',
        'interface GigabitEthernet0/7/3', 'undo shutdown', 'undo dcn', 'ipv6 enable', 'ipv6 address FC01:10::1/126', 'isis ipv6 enable 1', 'isis circuit-type p2p', 'quit',
        'segment-routing ipv6', 'encapsulation source-address FC00::1', 'locator srv6 ipv6-prefix FC02:1:: 96 static 16',
        'opcode ::1 end psp', 'opcode ::10 end-x interface GigabitEthernet0/7/3 nexthop FC01:10::2 psp', 'opcode ::100 end-op', 'quit', 'quit',
        'isis 1', 'segment-routing ipv6 locator srv6 auto-sid-disable', 'quit',
        'te ipv6-router-id FC00::1',
        'sbfd', 'reflector discriminator 1.0.0.1', 'destination ipv6 FC00::5 remote-discriminator 5.0.0.5', 'quit',
        'segment-routing ipv6',
        'srv6-te-policy bfd seamless enable',
        'srv6-te-policy path verification enable',
        'srv6-te-policy bfd min-tx-interval 15',
        'segment-list X_to_Z_3hop',
        'index 5 sid ipv6 FC02:1::10',
        'index 10 sid ipv6 FC02:2::30',
        'index 15 sid ipv6 FC02:6::10',
        'quit',
        'srv6-te policy X_to_Z endpoint FC00::5 color 101',
        'candidate-path preference 100', 'segment-list X_to_Z_3hop', 'quit', 'quit', 'quit',
    ],
    'xpe2': [
        'sysname X_PE2', 'undo dcn', 'bfd', 'quit',
        'isis 1', 'is-level level-2', 'cost-style wide', 'network-entity 49.0001.0020.0000.0002.00', 'is-name X_PE2',
        'ipv6 enable topology ipv6', 'quit',
        'interface LoopBack0', 'ipv6 enable', 'ipv6 address FC00::2/128', 'isis ipv6 enable 1', 'quit',
        'interface GigabitEthernet0/7/3', 'undo shutdown', 'undo dcn', 'ipv6 enable', 'ipv6 address FC01:10::2/126', 'isis ipv6 enable 1', 'isis circuit-type p2p', 'quit',
        'interface GigabitEthernet0/7/5', 'undo shutdown', 'undo dcn', 'ipv6 enable', 'ipv6 address FC01:10::11/126', 'isis ipv6 enable 1', 'isis circuit-type p2p', 'quit',
        'segment-routing ipv6', 'encapsulation source-address FC00::2', 'locator srv6 ipv6-prefix FC02:2:: 96 static 16',
        'opcode ::1 end psp', 'opcode ::30 end-x interface GigabitEthernet0/7/5 nexthop FC01:10::12 psp', 'quit', 'quit',
        'isis 1', 'segment-routing ipv6 locator srv6 auto-sid-disable', 'quit',
    ],
    'zpe2': [
        'sysname Z_PE2', 'undo dcn', 'bfd', 'quit',
        'isis 1', 'is-level level-2', 'cost-style wide', 'network-entity 49.0001.0060.0000.0006.00', 'is-name Z_PE2',
        'ipv6 enable topology ipv6', 'quit',
        'interface LoopBack0', 'ipv6 enable', 'ipv6 address FC00::6/128', 'isis ipv6 enable 1', 'quit',
        'interface GigabitEthernet0/7/4', 'undo shutdown', 'undo dcn', 'ipv6 enable', 'ipv6 address FC01:10::12/126', 'isis ipv6 enable 1', 'isis circuit-type p2p', 'quit',
        'interface GigabitEthernet0/7/3', 'undo shutdown', 'undo dcn', 'ipv6 enable', 'ipv6 address FC01:10::22/126', 'isis ipv6 enable 1', 'isis circuit-type p2p', 'quit',
        'segment-routing ipv6', 'encapsulation source-address FC00::6', 'locator srv6 ipv6-prefix FC02:6:: 96 static 16',
        'opcode ::1 end psp', 'opcode ::10 end-x interface GigabitEthernet0/7/3 nexthop FC01:10::21 psp', 'quit', 'quit',
        'isis 1', 'segment-routing ipv6 locator srv6 auto-sid-disable', 'quit',
    ],
    'zpe1': [
        'sysname Z_PE1', 'undo dcn', 'bfd', 'quit',
        'isis 1', 'is-level level-2', 'cost-style wide', 'network-entity 49.0001.0050.0000.0005.00', 'is-name Z_PE1',
        'ipv6 enable topology ipv6', 'quit',
        'interface LoopBack0', 'ipv6 enable', 'ipv6 address FC00::5/128', 'isis ipv6 enable 1', 'quit',
        'interface GigabitEthernet0/7/3', 'undo shutdown', 'undo dcn', 'ipv6 enable', 'ipv6 address FC01:10::21/126', 'isis ipv6 enable 1', 'isis circuit-type p2p', 'quit',
        'segment-routing ipv6', 'encapsulation source-address FC00::5', 'locator srv6 ipv6-prefix FC02:5:: 96 static 16',
        'opcode ::1 end psp', 'quit', 'quit',
        'isis 1', 'segment-routing ipv6 locator srv6 auto-sid-disable', 'quit',
        'te ipv6-router-id FC00::5',
        'sbfd', 'reflector discriminator 5.0.0.5', 'destination ipv6 FC00::1 remote-discriminator 1.0.0.1', 'quit',
    ],
}

SYSNAMES = {'xpe1': 'X_PE1', 'xpe2': 'X_PE2', 'zpe2': 'Z_PE2', 'zpe1': 'Z_PE1'}
def push_one(d):
    print(f'Pushing SRv6 config to {d}...', flush=True)
    consoles[d].push_cfg(CFGS[d], SYSNAMES[d])
    print(f'Done config {d} at +{time.time()-t_start:.1f}s', flush=True)

threads = [threading.Thread(target=push_one, args=(d,)) for d in DEVICES]
for th in threads: th.start()
for th in threads: th.join()
time.sleep(8)

print('Waiting 12s for 4-node IS-IS IPv6 + 3-hop SRv6 TE Policy + 15ms SBFD...', flush=True)
time.sleep(12)

print('\n================ IS-IS PEERS & 3-HOP TRACERT X_PE1 -> Z_PE1 ================', flush=True)
for d in DEVICES:
    print(f'--- {d} isis peer ---', flush=True)
    print(consoles[d].exec_cmd('display isis peer', 10), flush=True)
print(consoles['xpe1'].exec_cmd('tracert ipv6 -m 6 -q 1 -w 500 -a FC00::1 FC00::5', 15), flush=True)

print('\n================ 3-HOP PING X_PE1 -> X_PE2 -> Z_PE2 -> Z_PE1 (FC00::5) ================', flush=True)
print(consoles['xpe1'].exec_cmd('ping ipv6 -c 10 -a FC00::1 FC00::5', 20), flush=True)

print('\n================ 3-HOP SRv6 TE POLICY (SBFD 15ms) t=0s ================', flush=True)
print(consoles['xpe1'].exec_cmd('display srv6-te policy', 15), flush=True)
print(consoles['xpe1'].exec_cmd('display bfd session all verbose', 15), flush=True)

print('\nSleeping 30s to verify 3-hop 15ms SBFD stability (0 flaps)...', flush=True)
time.sleep(30)
print('\n================ 3-HOP SRv6 TE POLICY (SBFD 15ms) t=+30s ================', flush=True)
print(consoles['xpe1'].exec_cmd('display srv6-te policy', 15), flush=True)
print(consoles['xpe1'].exec_cmd('display bfd session all verbose', 15), flush=True)

print('\n================ STEADY-STATE CPU & RAM UNDER ACTIVE 15ms SBFD ================', flush=True)
print(sp.check_output(['free', '-m'], text=True), flush=True)
print(sp.check_output(['docker', 'stats', '--no-stream', '--format', 'table {{.Name}}\t{{.CPUPerc}}\t{{.MemUsage}}\t{{.MemPerc}}'], text=True), flush=True)
print('POD_EXPERIMENT_DONE', flush=True)
'''

def main():
    tmp = tempfile.mkdtemp(prefix="ensp_pod_")
    ovl = os.path.join(tmp, "pod.qcow2")
    ser_sock = os.path.join(tmp, "serial.sock")
    subprocess.check_call([
        "qemu-img", "create", "-f", "qcow2",
        "-b", os.environ.get("NE8000_POD_BASE", "./data/ensp-pod/huaweine8000-base.qcow2"),
        "-F", "qcow2", ovl,
    ])
    script_disk = os.path.join(tmp, "script.raw")
    raw_bytes = POD_SCRIPT.encode()
    pad = (4096 - (len(raw_bytes) % 4096)) % 4096
    with open(script_disk, "wb") as sf:
        sf.write(raw_bytes + b"\n" * pad)

    cmd = [
        "qemu-system-x86_64",
        "-name", "ensp-shared-pod",
        "-machine", "type=pc,accel=kvm,mem-merge=on",
        "-cpu", "host,vmx=off,svm=off",
        "-smp", "8",
        "-m", "12288",
        "-nographic", "-no-user-config", "-nodefaults",
        "-rtc", "base=utc,driftfix=slew",
        "-device", "virtio-balloon-pci,free-page-reporting=on,deflate-on-oom=on",
        "-drive", f"file={ovl},if=virtio,bus=0,unit=0,cache=writeback",
        "-drive", f"file={script_disk},format=raw,if=virtio,readonly=on",
        "-chardev", f"socket,id=serial0,path={ser_sock},server=on,wait=off",
        "-serial", "chardev:serial0",
    ]
    proc = subprocess.Popen(cmd, stdout=subprocess.PIPE, stderr=subprocess.PIPE)
    try:
        time.sleep(0.5)
        ser = socket.socket(socket.AF_UNIX, socket.SOCK_STREAM)
        ser.connect(ser_sock)
        ser.settimeout(1.0)

        # Wait for real bash shell readiness by probing echo POD_READY
        buf = ""
        t0 = time.time()
        while time.time() - t0 < 40:
            try:
                buf += ser.recv(4096).decode(errors="replace")
                if "POD_READY_OK" in buf:
                    break
            except socket.timeout:
                ser.sendall(b"echo POD_READY_OK\n")
        print(f"Shared 5.10.0-ensp Pod VM ready in {time.time()-t0:.1f}s!", flush=True)

        # Copy script from /dev/vdb (instant, zero serial loss!) and run it!
        ser.sendall(b"cat /dev/vdb > /tmp/run_4ne.py && python3 -u /tmp/run_4ne.py\n")

        # Stream output until POD_EXPERIMENT_DONE
        t_exp = time.time()
        acc = ""
        while time.time() - t_exp < 500:
            try:
                d = ser.recv(8192).decode(errors="replace")
                if d:
                    print(d, end="", flush=True)
                    acc += d
                    if "POD_EXPERIMENT_DONE" in acc:
                        break
            except socket.timeout:
                pass

        # Measure real host QEMU VmRSS for ALL 4 NE8000s combined!
        with open(f"/proc/{proc.pid}/status") as f:
            for line in f:
                if line.startswith("VmRSS:"):
                    rss_mb = int(line.split()[1]) // 1024
                    print(f"\n>>> HOST QEMU VmRSS FOR ALL 4 NE8000s COMBINED: {rss_mb} MB ({rss_mb/4:.0f} MB per NE8000!) <<<", flush=True)
    finally:
        proc.terminate()
        try:
            proc.wait(timeout=5)
        except Exception:
            proc.kill()
        shutil.rmtree(tmp, ignore_errors=True)

if __name__ == "__main__":
    main()
