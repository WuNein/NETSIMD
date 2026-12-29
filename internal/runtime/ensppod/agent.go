package ensppod

// podAgentScript is delivered to the shared 5.10.0-ensp Pod VM via a read-only
// raw virtio block device (/dev/vdb) and runs as an HTTP + raw TCP Console
// multiplexer on 0.0.0.0:19090 (exposed to host via QEMU SLIRP hostfwd).
const podAgentScript = `#!/usr/bin/env python3
import base64
import fcntl
import hashlib
import json
import os
import pty
import re
import select
import shutil
import socket
import socketserver
import struct
import subprocess as sp
import sys
import termios
import threading
import time
import tty
from argparse import Namespace
from pathlib import Path

APP = Path('/opt/ensp-appliance')
WORK = Path('/root/workspace')
# S6730H-V2 appliance SW 1.3 ships a model generator instead of device.json.
SW = (APP / 'sw-image.tar').is_file() and (APP / 'model_ports.py').is_file()
if SW:
    # TOR always expects twelve data veths (eth4..15), including unused ports.
    ports = ['GE1/0/%d' % i for i in range(1, 13)]
    P = dict(type='lsw', board='TOR', image='vpnf_tor_s6730hi:a25905bb4fdbd016',
             package='ensp-lsw.cc', data_interfaces=ports, data_offset=4,
             management_interface='MEth0/0/0', external_interfaces=['MEth0/0/0'] + ports[:10],
             private_planes=['Net_Base_Plane1', 'Net_Base_Plane2', 'Net_Fabric_Plane1'])
else:
    P = json.loads((APP / 'device.json').read_text())

os.environ['VPNF_WORKSPACE_PATH'] = str(WORK)
os.environ['PYTHONPATH'] = '/opt/vpnf/scripts'
sys.path.insert(0, '/opt/vpnf/scripts')

VPNF_LOCK = threading.Lock()
STATE_LOCK = threading.Lock()

# alias -> {container, board, full_id, slot_idx, iface_map: {lower_name: host_veth}, idx_map: {idx: host_veth}}
NODES = {}
# link_id -> {br: str, peers: [(alias, veth)], capture_if: str}
LINKS = {}
# trunk_idx -> {br: str, veth: str, ext_if: str, alias: str}
EXT_BRIDGES = {}
LINK_SEQ = 0
BOOT_READY = False
BOOT_ERROR = ""


def run(args, check=True, capture=False):
    if capture:
        return sp.run(args, check=check, stdout=sp.PIPE, stderr=sp.PIPE, text=True)
    return sp.run(args, check=check, stdout=sp.DEVNULL, stderr=sp.DEVNULL)


def drop_caches():
    try:
        Path('/proc/sys/vm/drop_caches').write_text('3\n')
    except Exception:
        pass


def setup_bridge(br_name):
    run(['ip', 'link', 'del', br_name], check=False)
    run(['ip', 'link', 'add', br_name, 'type', 'bridge', 'stp_state', '0'])
    try:
        Path(f'/sys/class/net/{br_name}/bridge/multicast_snooping').write_text('0\n')
    except Exception:
        pass
    try:
        Path(f'/sys/class/net/{br_name}/bridge/group_fwd_mask').write_text('0xfff8\n')
    except Exception:
        pass
    run(['ip', 'link', 'set', br_name, 'mtu', '9000', 'up'])


def configure_veth_offload(ifname):
    run(['ethtool', '-K', ifname, 'tx', 'off', 'rx', 'off'], check=False)
    run(['ip', 'link', 'set', ifname, 'mtu', '9000'], check=False)


def setup_switch(create):
    sys.path.insert(0, str(APP))
    import model_ports
    model_ports.generate(APP, len(P['external_interfaces']) - 1)
    files = {
        'board-ports.xml': '/ensp-board-model.xml',
        'apply-model.sh': '/ensp-apply-model.sh',
        'sfe-board-12.xml': '/ensp-sfe-board-12.xml',
        'vpnf-ports-12.json': '/ensp-vpnf-ports-12.json',
        'base_config-current.dat': '/ensp-base_config.dat',
        'apply-db.sh': '/ensp-apply-db.sh',
    }
    for kind, unit in [('unit', 'vrpv8_startup'), ('sfe', 'sfed'), ('hpp', 'hpp_hsd'),
                       ('schema', 'schema_loader'), ('db', 'pnf_pre_v8')]:
        files['model-' + kind + '.conf'] = '/etc/systemd/system/' + unit + '.service.d/90-model.conf'
    if (APP / 'libsvc_sfe_nac.so').exists():
        files['libsvc_sfe_nac.so'] = '/usr/local/lib/libsvc_sfe_nac.so'
        files['adapter.so'] = '/ensp-nac.so'
    for name in files:
        if not (APP / name).is_file():
            raise RuntimeError('missing switch model file: ' + name)
    original = create.get_container_vol_mounting_config
    def with_model(docker_create_opt, board_name, alias):
        mounts = original(docker_create_opt, board_name, alias)
        for src, dst in files.items():
            mounts[str(APP / src)] = {'bind': dst, 'mode': 'ro'}
        return mounts
    create.get_container_vol_mounting_config = with_model


def setup_zram(size_gb=16):
    """Enable in-RAM zstd compressed swap inside the Pod VM so cold VRPv8 daemon
    pages (~8.6:1 compressible on S6730H-V2) compress at RAM speed with zero disk I/O."""
    try:
        if '/dev/zram0' in Path('/proc/swaps').read_text(errors='ignore'):
            return
        run(['modprobe', 'zram'], check=False)
        zdir = Path('/sys/block/zram0')
        if not zdir.exists():
            return
        run(['swapoff', '/dev/zram0'], check=False)
        (zdir / 'reset').write_text('1\n')
        algos = (zdir / 'comp_algorithm').read_text(errors='ignore')
        chosen = None
        for cand in ('zstd', 'lz4', 'lzo-rle', 'lzo'):
            if cand in algos.split() or f'[{cand}]' in algos.split():
                chosen = cand
                break
        if chosen:
            (zdir / 'comp_algorithm').write_text(chosen + '\n')
        (zdir / 'disksize').write_text(f'{size_gb * 1024 * 1024 * 1024}\n')
        run(['mkswap', '/dev/zram0'])
        run(['swapon', '-p', '100', '/dev/zram0'])
        for k, v in [('vm/swappiness', '100'), ('vm/vfs_cache_pressure', '200'),
                     ('vm/page-cluster', '0'), ('vm/watermark_scale_factor', '200')]:
            p = Path('/proc/sys') / k
            if p.exists():
                p.write_text(v + '\n')
        print(f'ZRAM_READY algo={chosen or "default"} size={size_gb}GiB', flush=True)
    except Exception as exc:
        print('ZRAM_SKIPPED', exc, flush=True)


def setup_ksm():
    """Enable Linux KSM inside the Pod VM so identical pages across co-located
    ARM64 Fit AP QEMU processes and VRPv8 containers are deduplicated in RAM."""
    ksm = Path('/sys/kernel/mm/ksm')
    if not ksm.exists():
        return
    try:
        for name, val in [('pages_to_scan', '200'), ('sleep_millisecs', '100'), ('run', '1')]:
            p = ksm / name
            if p.exists():
                p.write_text(val + '\n')
        print('KSM_READY', flush=True)
    except Exception as exc:
        print('KSM_SKIPPED', exc, flush=True)


def node_mem_cgroup(n):
    cdir = n.get('cgroup_dir', '')
    if cdir and Path(cdir).exists():
        return Path(cdir)
    fid = n.get('full_id', '')
    if not fid:
        return None
    for cand in [
        Path(f'/sys/fs/cgroup/memory/docker/{fid}'),
        Path(f'/sys/fs/cgroup/memory/system.slice/docker-{fid}.scope'),
    ]:
        if cand.exists():
            return cand
    return None


def attach_ap_cgroup(alias, cname):
    """Return (docker_full_id, custom_cgroup_dir) for an ARM64 Fit AP node so
    stats and zstd zram cold-page reclaim work whether AP runs in Docker or bare QEMU."""
    r = sp.run(['docker', 'inspect', '--format', '{{.Id}}', cname],
               stdout=sp.PIPE, stderr=sp.DEVNULL, text=True)
    fid = r.stdout.strip() if r.returncode == 0 else ''
    if fid:
        return fid, ''
    cg_root = Path('/sys/fs/cgroup/memory')
    if not cg_root.exists():
        return '', ''
    pids = []
    marker_tap = f'qt_{alias}_0'
    marker_dir = f'/{alias}/'
    for proc in Path('/proc').iterdir():
        if not proc.name.isdigit():
            continue
        try:
            cmd = (proc / 'cmdline').read_bytes().replace(b'\x00', b' ').decode('utf-8', 'ignore')
            if 'qemu-system' in cmd and (marker_tap in cmd or marker_dir in cmd):
                pids.append(proc.name)
        except Exception:
            pass
    if not pids:
        return '', ''
    cdir = cg_root / f'netsim-ap-{alias}'
    try:
        cdir.mkdir(exist_ok=True)
        for pid in pids:
            (cdir / 'cgroup.procs').write_text(pid + '\n')
        return '', str(cdir)
    except Exception:
        return '', ''


def reclaim_switch_memory(nodes_snap, target_mb=448, ap_target_mb=320):
    """Gently compress cold VRPv8 / Fit AP boot pages into zram0 (zstd) and compact
    guest RAM so virtio-balloon free-page-reporting returns freed pages to the host."""
    if '/dev/zram0' not in Path('/proc/swaps').read_text(errors='ignore'):
        return
    for n in nodes_snap.values():
        cdir = node_mem_cgroup(n)
        if not cdir:
            continue
        lim = cdir / 'memory.limit_in_bytes'
        if not lim.exists():
            continue
        t_mb = ap_target_mb if n.get('kind') == 'ap' else target_mb
        try:
            orig = lim.read_text().strip()
            lim.write_text(f'{t_mb}M\n')
            time.sleep(0.3)
            lim.write_text(orig + '\n')
        except Exception:
            pass
    try:
        os.sync()
    except Exception:
        pass
    drop_caches()
    try:
        Path('/proc/sys/vm/compact_memory').write_text('1\n')
    except Exception:
        pass
    try:
        mm = Path('/sys/block/zram0/mm_stat').read_text().split()
        orig_mb = int(mm[0]) // (1024 * 1024)
        used_mb = int(mm[2]) // (1024 * 1024)
        print(f'SW_ZRAM_RECLAIM orig={orig_mb}MiB compressed={used_mb}MiB', flush=True)
    except Exception:
        pass


def bootstrap_pod():
    global BOOT_READY, BOOT_ERROR
    try:
        setup_zram(16)
        setup_ksm()
        # Configure management NIC eth0 with QEMU SLIRP static IP (instant, zero DHCP wait)
        run(['ip', 'addr', 'flush', 'dev', 'eth0'], check=False)
        run(['ip', 'addr', 'add', '10.0.2.15/24', 'dev', 'eth0'], check=False)
        run(['ip', 'link', 'set', 'eth0', 'up'], check=False)
        run(['ip', 'route', 'replace', 'default', 'via', '10.0.2.2'], check=False)

        # Prepare external trunk NICs eth1..eth16 (down until attached)
        for p in sorted(Path('/sys/class/net').iterdir()):
            if re.fullmatch(r'eth([1-9][0-9]*)', p.name):
                configure_veth_offload(p.name)
                run(['ip', 'link', 'set', p.name, 'down'], check=False)

        # Ensure Docker image is loaded ONCE (shared by all containers via OverlayFS!)
        if sp.run(['docker', 'image', 'inspect', P['image']], stdout=sp.DEVNULL, stderr=sp.DEVNULL).returncode != 0:
            run(['docker', 'load', '-i', str(APP / ('sw-image.tar' if SW else 'device-image.tar.gz'))])
        drop_caches()

        import workspace_management
        workspace_management.prep_files_for_workspace(str(WORK))
        workspace_management.copy_init_files_to_cwd()
        workspace_management.create_init_directories()

        import host_pre_setup, device_operation
        host_pre_setup.get_loop_device = lambda: None
        host_pre_setup.clean_kmsg = lambda: None
        create = device_operation.create_container
        if SW:
            setup_switch(create)
        # Allocate 2 MiB HugePages strictly on-demand via nr_overcommit_hugepages across
        # ALL Pod types (S6700, WLAN AC, and NE8000) instead of pre-locking static nr_hugepages.
        import utils as vpnf_utils
        def on_demand_hugepages(n):
            cap = max(int(n), 2400)
            Path('/proc/sys/vm/nr_hugepages').write_text('0\n')
            Path('/sys/kernel/mm/hugepages/hugepages-2048kB/nr_overcommit_hugepages').write_text(f'{cap}\n')
        vpnf_utils.setup_huge_page = on_demand_hugepages
        on_demand_hugepages(2400)
        create.utils.get_network_mode = lambda alias: 'bridge'

        # Patch map_container_network so management interface (c_<alias>_m) becomes container eth0
        original_map = create.map_container_network

        def map_management(container_config, m_prefix, board_name=None):
            original_map(container_config, m_prefix, board_name=board_name)
            board = board_name or P['board']
            cname = f'{m_prefix}_{board}'
            alias = m_prefix[:-5] if m_prefix.endswith('_VPNF') else m_prefix
            run(['docker', 'network', 'disconnect', 'bridge', cname], check=False)
            mgmt_c = f'c_{alias}_m'
            if Path(f'/sys/class/net/{mgmt_c}').exists():
                pid = sp.check_output(['docker', 'inspect', '-f', '{{.State.Pid}}', cname], text=True).strip()
                run(['ip', 'link', 'set', mgmt_c, 'netns', pid])
                run(['nsenter', '-t', pid, '-n', 'ip', 'link', 'set', mgmt_c, 'name', 'eth0'])
                run(['nsenter', '-t', pid, '-n', 'ip', 'link', 'set', 'eth0', 'mtu', '9000', 'up'])

        create.map_container_network = map_management

        devlist = WORK / 'device_list.json'
        if not devlist.exists():
            devlist.write_text('{}')

        BOOT_READY = True
        print('POD_AGENT_READY', flush=True)
    except Exception as e:
        BOOT_ERROR = str(e)
        print(f'POD_AGENT_BOOT_ERR: {e}', flush=True)


def find_ne8000_slot_stub(pic_slot):
    """Locate offline-baked PIC slot stub library under /opt/ensp-appliance/pic-slots/."""
    cand = APP / 'pic-slots' / f'libdrv_basic_stub_slot{pic_slot}.so'
    if cand.is_file():
        return str(cand)
    return ''


def create_ap_node(alias, slot_idx):
    """Launch an AirEngine 5773-21 Fit AP (ARM QEMU via vpnf -t ap) inside the shared
    huaweiwlan Pod VM alongside the AirEngine 9700-S AC container."""
    ext_labels = ['MultiGE0/0/0', 'Wlan0/0/1']
    # Clean any stale links/taps/bridges for this alias
    for name in [f'p_{alias}_0', f'p_{alias}_1', f'br_{alias}_m', f'br_{alias}_w'] + [f'qt_{alias}_{i}' for i in range(4)]:
        run(['ip', 'link', 'del', name], check=False)

    # Create two veth pairs: p_<alias>_0 (MultiGE0/0/0) and p_<alias>_1 (Wlan0/0/1)
    # Keep p_<alias>_* DOWN until ConnectLink / AttachExternal wires them!
    iface_map = {}
    idx_map = {}
    for di, label in enumerate(ext_labels):
        pv, cv = f'p_{alias}_{di}', f'c_{alias}_{di}'
        run(['ip', 'link', 'add', pv, 'type', 'veth', 'peer', 'name', cv])
        configure_veth_offload(pv)
        configure_veth_offload(cv)
        run(['ip', 'link', 'set', pv, 'down'])
        run(['ip', 'link', 'set', cv, 'up'])
        iface_map[label.lower()] = pv
        idx_map[di] = pv

    # Create 4 TAPs for ARM AP QEMU (eth0=MultiGE0/0/0, eth1..3=wireless simulation transport)
    taps = [f'qt_{alias}_{i}' for i in range(4)]
    for t in taps:
        run(['ip', 'tuntap', 'add', t, 'mode', 'tap'])
        run(['ip', 'link', 'set', t, 'mtu', '9000', 'up'])

    # Bridge wired uplink c_<alias>_0 <-> qt_<alias>_0
    br_m = f'br_{alias}_m'
    setup_bridge(br_m)
    run(['ip', 'link', 'set', f'c_{alias}_0', 'master', br_m])
    run(['ip', 'link', 'set', taps[0], 'master', br_m])

    # Bridge wireless RF transport c_<alias>_1 <-> qt_<alias>_1..3
    br_w = f'br_{alias}_w'
    setup_bridge(br_w)
    run(['ip', 'link', 'set', f'c_{alias}_1', 'master', br_w])
    for t in taps[1:]:
        run(['ip', 'link', 'set', t, 'master', br_w])

    # Step ap_id by 4 so each Fit AP's multi-radio BSSID block (+0x10 per radio) never collides!
    ap_id = ((slot_idx % 50) + 1) * 4
    sys_mac = f'02:aa:bb:a0:{(slot_idx + 1) & 0xff:02x}:00'
    net = {'id': ap_id, 'port-mapping': {taps[i]: f'eth{i}' for i in range(4)}}

    with VPNF_LOCK:
        os.chdir(str(WORK))
        os.environ['VPNF_WORKSPACE_PATH'] = str(WORK)
        netpath = WORK / 'networking' / f'{alias}-ap-ports.json'
        netpath.parent.mkdir(parents=True, exist_ok=True)
        netpath.write_text(json.dumps(net))
        devlist = WORK / 'device_list.json'
        if not devlist.exists():
            devlist.write_text('{}')
        res = run(['/usr/local/bin/vpnf', 'build', '-d', alias, '-t', 'ap', '-p', 'AP_qemu.tar.gz', '--net', str(netpath)], check=False, capture=True)
        if res.returncode != 0:
            return 500, {'error': f'vpnf build ap failed: {res.stdout} {res.stderr}'}
        hook = WORK / 'containers' / alias / 'hooks' / 'pre_startup.sh'
        hook.parent.mkdir(parents=True, exist_ok=True)
        hook.write_text('#!/bin/bash\nset -e\nfor f in scripts/*.img; do out="${f%.img}.qcow2"; if [ ! -f "$out" ]; then qemu-img convert -f raw -O qcow2 "$f" "$out"; fi; done\n')
        os.chmod(str(hook), 0o755)
        res2 = run(['/usr/local/bin/vpnf', 'startup', '-d', alias, '--yes-to-all'], check=False, capture=True)
        if res2.returncode != 0:
            return 500, {'error': f'vpnf startup ap failed: {res2.stdout} {res2.stderr}'}

    ap_cname = f'{alias}_VPNF_QEMU'
    ap_fid, ap_cg = attach_ap_cgroup(alias, ap_cname)
    nobj = {
        'alias': alias,
        'kind': 'ap',
        'container': ap_cname,
        'board': 'QEMU',
        'full_id': ap_fid,
        'cgroup_dir': ap_cg,
        'slot_idx': slot_idx,
        'ap_id': ap_id,
        'sys_mac': sys_mac,
        'iface_map': iface_map,
        'idx_map': idx_map,
        'ap_bridges': [br_m, br_w],
        'ap_taps': taps,
        'paused': False,
    }
    with STATE_LOCK:
        NODES[alias] = nobj
    # Gently compress cold ARM64 Fit AP boot pages into zstd zram once CAPWAP init completes (~75s)
    if ap_fid or ap_cg:
        threading.Timer(
            75.0,
            lambda s={alias: nobj}: (reclaim_switch_memory(s, target_mb=640, ap_target_mb=320), drop_caches()),
        ).start()
    drop_caches()
    return 200, {
        'alias': alias,
        'container': ap_cname,
        'sys_mac': sys_mac,
        'interfaces': ext_labels,
    }


def create_node(body):
    alias = body['alias']
    slot_idx = int(body.get('slot_idx', 0))
    wait_console = bool(body.get('wait_console', True))
    pic_slot = int(body.get('pic_slot', 0))
    node_tpl = body.get('template', '')

    with STATE_LOCK:
        if alias in NODES:
            return 409, {'error': f'node {alias} already exists'}

    if node_tpl == 'huaweiap':
        return create_ap_node(alias, slot_idx)

    board = P['board']
    cname = f'{alias}_VPNF_{board}'

    use_custom_ne_slot = (P['type'] == 'ne8000' and 1 <= pic_slot <= 9 and pic_slot != 7)
    if use_custom_ne_slot:
        data_labels = [f'GE0/{pic_slot}/{i}' for i in range(len(P['data_interfaces']))]
        mgmt_label = P.get('management_interface', 'Eth0/0/0')
        ext_labels = list(data_labels) + ([mgmt_label] if mgmt_label else [])
    else:
        ext_labels = list(P['external_interfaces'])
        data_labels = list(P['data_interfaces'])
        mgmt_label = P.get('management_interface', '')

    cfg_path = Path(f"/opt/vpnf/configs/vpnf_container_{P['type']}_x86_64.json")
    cfg = json.loads(cfg_path.read_text())

    # Build veth pairs: p_<alias>_<i> stays in Pod root netns (initially DOWN = carrier down);
    # c_<alias>_<i> moves into the container!
    iface_map = {}
    idx_map = {}
    pmap = {}

    # Clean stale veths if any
    for i in range(len(ext_labels)):
        run(['ip', 'link', 'del', f'p_{alias}_{i}'], check=False)
    run(['ip', 'link', 'del', f'p_{alias}_m'], check=False)

    # Management veth pair (always create c_<alias>_m -> eth0 inside container,
    # matching eNSP guest_start.py even when management_interface is null on AirEngine9700-S!)
    pm, cm = f'p_{alias}_m', f'c_{alias}_m'
    run(['ip', 'link', 'add', pm, 'type', 'veth', 'peer', 'name', cm])
    configure_veth_offload(pm)
    configure_veth_offload(cm)
    run(['ip', 'link', 'set', pm, 'down'])
    run(['ip', 'link', 'set', cm, 'up'])
    if mgmt_label and mgmt_label in ext_labels:
        midx = ext_labels.index(mgmt_label)
        iface_map[mgmt_label.lower()] = pm
        idx_map[midx] = pm

    # Data veth pairs
    for di, label in enumerate(data_labels):
        pv, cv = f'p_{alias}_{di}', f'c_{alias}_{di}'
        run(['ip', 'link', 'add', pv, 'type', 'veth', 'peer', 'name', cv])
        configure_veth_offload(pv)
        configure_veth_offload(cv)
        # Keep host side DOWN initially until ConnectLink wires it (true carrier down!)
        run(['ip', 'link', 'set', pv, 'down'])
        run(['ip', 'link', 'set', cv, 'up'])
        pmap[cv] = f"eth{di + P['data_offset']}"
        iface_map[label.lower()] = pv
        if label in ext_labels:
            idx_map[ext_labels.index(label)] = pv

    net = {
        'port-mapping': pmap,
        'network-setting': 'network_setting.py',
        'network_config': {k: cfg[k] for k in ['present_boards', 'private_networks', 'private_subnets_prefix']},
    }
    net['network_config'].update(
        public_networks=[],
        public_subnets_prefix={},
        network_map={board: ' '.join(P['private_planes'])},
    )

    with VPNF_LOCK:
        os.chdir(str(WORK))
        # Configure optional NE8000 PIC subcard slot overlay (e.g. slot 5 -> native GE0/5/0..9!)
        if P['type'] == 'ne8000':
            cur_cfg = json.loads(cfg_path.read_text())
            vols = cur_cfg['docker_create_opt']['volumes'][board]
            for k in list(vols.keys()):
                if 'libdrv_basic_stub_slot' in k:
                    del vols[k]
            if use_custom_ne_slot:
                stub_path = find_ne8000_slot_stub(pic_slot)
                if not stub_path:
                    return 400, {'error': f'NE8000 PIC slot {pic_slot} stub missing in image; rebuild base via scripts/images/ensppod/build_pod_base.py huaweine8000 --force'}
                vols[stub_path] = {'bind': '/lib/libdrv_basic_stub.so', 'mode': 'ro'}
            cfg_path.write_text(json.dumps(cur_cfg, indent=2))
            ifm_path = Path('/opt/vpnf/configs/vpnf_device_interfaces_map.json')
            if ifm_path.exists():
                ifm = json.loads(ifm_path.read_text())
                if 'ne8000' in ifm:
                    ifm['ne8000']['interfaces'] = ext_labels
                    ifm_path.write_text(json.dumps(ifm, indent=2))

        netpath = WORK / 'networking' / f'{alias}-ports.json'
        netpath.write_text(json.dumps(net, indent=2))

        run(['docker', 'rm', '-f', cname], check=False)
        res = run(['/usr/local/bin/vpnf', 'build', '-d', alias, '-t', P['type'], '-p', P['package'], '--net', str(netpath)], check=False, capture=True)
        if res.returncode != 0:
            return 500, {'error': f'vpnf build failed: {res.stdout} {res.stderr}'}

        import utils, definition, device_operation
        # Namespace 4th octet by Pod type so S6700, AC, and NE8000 Pods never collide on sys_mac / STP Bridge ID!
        mac_ns = {'switch': 0x67, 'ac': 0xac, 'ne8000': 0x80}.get(P.get('type', ''), 0xcc)
        sys_mac = f'02:aa:bb:{mac_ns:02x}:{(slot_idx + 1) & 0xff:02x}:00'
        env = WORK / 'containers' / alias / board / 'home' / 'env_cfg'
        if env.exists():
            utils.update_env_cfg_item(str(env), 'sys_mac', sys_mac)
            if use_custom_ne_slot:
                bitmap = 32768 | (1 << (pic_slot - 1))
                utils.update_env_cfg_item(str(env), 'present_boards_bitmap', str(bitmap))

        macfile = Path(definition.MAC_LIST_PATH)
        mac_info = json.loads(macfile.read_text()) if macfile.exists() else {'mac_list': {}}
        if 'mac_list' not in mac_info:
            mac_info['mac_list'] = {}
        mac_info['mac_list'][alias] = {board: sys_mac}
        macfile.write_text(json.dumps(mac_info, indent=2))

        device_operation.startup_device_vpnf(
            Namespace(device=alias, subparser_name='startup', yes_to_all=True, remove_logs=False)
        )
        full_id = sp.check_output(['docker', 'inspect', '-f', '{{.Id}}', cname], text=True).strip()

    with STATE_LOCK:
        NODES[alias] = {
            'alias': alias,
            'container': cname,
            'board': board,
            'full_id': full_id,
            'slot_idx': slot_idx,
            'sys_mac': sys_mac,
            'iface_map': iface_map,
            'idx_map': idx_map,
            'paused': False,
        }

    # Wait for CONSOLE process inside container (OUTSIDE VPNF_LOCK so parallel nodes boot concurrently!)
    if wait_console:
        deadline = time.time() + 120
        while time.time() < deadline:
            top = sp.run(['docker', 'top', cname, '-eo', 'pid,args'], stdout=sp.PIPE, stderr=sp.DEVNULL, text=True).stdout
            if './location' in top and ' -n CONSOLE ' in top:
                break
            time.sleep(1.0)

    drop_caches()
    return 200, {
        'alias': alias,
        'container': cname,
        'sys_mac': sys_mac,
        'interfaces': ext_labels,
    }


def delete_node(alias):
    with STATE_LOCK:
        node = NODES.pop(alias, None)
    if not node:
        return 404, {'error': f'node {alias} not found'}

    with VPNF_LOCK:
        if node.get('kind') == 'ap':
            run(['/usr/local/bin/vpnf', 'stop', '-d', alias], check=False)
            cg = node.get('cgroup_dir', '')
            if cg:
                try:
                    Path(cg).rmdir()
                except Exception:
                    pass
            for b in node.get('ap_bridges', []):
                run(['ip', 'link', 'del', b], check=False)
            for t in node.get('ap_taps', []):
                run(['ip', 'link', 'del', t], check=False)
        else:
            run(['docker', 'rm', '-f', node['container']], check=False)
        for veth in set(node['iface_map'].values()):
            run(['ip', 'link', 'del', veth], check=False)
        cdir = WORK / 'containers' / alias
        if cdir.exists():
            # Clear immutable attributes before removing
            run(['chattr', '-iR', str(cdir)], check=False)
            shutil.rmtree(cdir, ignore_errors=True)
        # Clean from device_list.json
        devlist = WORK / 'device_list.json'
        if devlist.exists():
            try:
                dl = json.loads(devlist.read_text())
                if alias in dl:
                    del dl[alias]
                    devlist.write_text(json.dumps(dl, indent=2))
            except Exception:
                pass
        # Keep static nr_hugepages=0 (on-demand overcommit) so virtio_balloon can return RAM to host!
        try:
            with STATE_LOCK:
                remaining = len(NODES)
            cfg = json.loads(Path(f"/opt/vpnf/configs/vpnf_container_{P['type']}_x86_64.json").read_text())
            per_dev_hp = int(cfg.get('hugepage_utilization', 100))
            target_hp = max(remaining * per_dev_hp, 2400 if remaining > 0 else 0)
            Path('/proc/sys/vm/nr_hugepages').write_text('0\n')
            Path('/sys/kernel/mm/hugepages/hugepages-2048kB/nr_overcommit_hugepages').write_text(f'{target_hp}\n')
        except Exception:
            pass
    drop_caches()
    return 200, {'deleted': alias}


def resolve_veth(alias, if_name):
    node = NODES.get(alias)
    if not node:
        return None
    low = str(if_name).lower()
    if low in node['iface_map']:
        return node['iface_map'][low]
    try:
        idx = int(if_name)
        return node['idx_map'].get(idx)
    except Exception:
        return None


def apply_impairment_on_veth(veth, imp):
    run(['tc', 'qdisc', 'del', 'dev', veth, 'root'], check=False)
    if not imp:
        return
    if imp.get('drop_all'):
        run(['ip', 'link', 'set', veth, 'down'], check=False)
        return
    run(['ip', 'link', 'set', veth, 'up'], check=False)
    args = ['tc', 'qdisc', 'replace', 'dev', veth, 'root', 'netem']
    has_netem = False
    delay = int(imp.get('delay_ms', 0))
    jitter = int(imp.get('jitter_ms', 0))
    loss = float(imp.get('loss_pct', 0.0))
    if delay > 0:
        args += ['delay', f'{delay}ms']
        if jitter > 0:
            args += [f'{jitter}ms']
        has_netem = True
    if loss > 0:
        args += ['loss', f'{loss:.4f}%']
        has_netem = True
    if has_netem:
        run(args, check=False)


def connect_link(body):
    global LINK_SEQ
    lid = body['id']
    eps = body.get('endpoints', [])
    imp = body.get('impairment', {})
    if len(eps) < 2:
        return 400, {'error': 'need >= 2 endpoints'}

    with STATE_LOCK:
        if lid in LINKS:
            return 409, {'error': f'link {lid} already exists'}
        peers = []
        for ep in eps:
            v = resolve_veth(ep['alias'], ep['if_name'])
            if not v:
                return 404, {'error': f"interface {ep['alias']}:{ep['if_name']} not found"}
            peers.append((ep['alias'], v))
        LINK_SEQ += 1
        br_name = f'br_{LINK_SEQ}'
        setup_bridge(br_name)
        for _, v in peers:
            configure_veth_offload(v)
            run(['ip', 'link', 'set', v, 'master', br_name, 'mtu', '9000', 'up'])
            apply_impairment_on_veth(v, imp)
        LINKS[lid] = {'br': br_name, 'peers': peers, 'capture_if': peers[0][1]}
    return 200, {'id': lid, 'bridge': br_name}


def disconnect_link(lid):
    with STATE_LOCK:
        lnk = LINKS.pop(lid, None)
    if not lnk:
        return 404, {'error': f'link {lid} not found'}
    for _, v in lnk['peers']:
        run(['tc', 'qdisc', 'del', 'dev', v, 'root'], check=False)
        run(['ip', 'link', 'set', v, 'nomaster', 'down'], check=False)
    run(['ip', 'link', 'del', lnk['br']], check=False)
    return 200, {'deleted': lid}


def impair_link(lid, body):
    imp = body.get('impairment', {})
    flap_ms = int(body.get('flap_ms', 0))
    with STATE_LOCK:
        lnk = LINKS.get(lid)
        if not lnk:
            return 404, {'error': f'link {lid} not found'}
        peers = list(lnk['peers'])
    for _, v in peers:
        apply_impairment_on_veth(v, imp)
    if flap_ms > 0:
        for _, v in peers:
            run(['ip', 'link', 'set', v, 'down'], check=False)
        def restore():
            time.sleep(flap_ms / 1000.0)
            for _, v in peers:
                if not imp.get('drop_all'):
                    run(['ip', 'link', 'set', v, 'up'], check=False)
        threading.Thread(target=restore, daemon=True).start()
    return 200, {'status': 'ok'}


def capture_link(lid, body):
    duration_ms = int(body.get('duration_ms', 2000))
    max_pkts = int(body.get('max_packets', 100))
    with STATE_LOCK:
        lnk = LINKS.get(lid)
        if not lnk:
            return 404, {'error': f'link {lid} not found'}
        iface = lnk['capture_if']

    frames = []
    try:
        sock = socket.socket(socket.AF_PACKET, socket.SOCK_RAW, socket.ntohs(0x0003))
        sock.bind((iface, 0))
        sock.settimeout(0.1)
        deadline = time.time() + (duration_ms / 1000.0)
        while time.time() < deadline and len(frames) < max_pkts:
            try:
                raw = sock.recv(65535)
                frames.append({
                    'ts_ns': time.time_ns(),
                    'data_b64': base64.b64encode(raw).decode('ascii'),
                })
            except socket.timeout:
                continue
        sock.close()
    except Exception as e:
        return 500, {'error': f'capture failed: {e}'}
    return 200, {'frames': frames}


def attach_ext_bridge(body):
    trunk_idx = int(body['trunk_idx'])
    alias = body['alias']
    if_name = body['if_name']
    ext_if = f'eth{trunk_idx + 1}'
    if not Path(f'/sys/class/net/{ext_if}').exists():
        return 400, {'error': f'external trunk {ext_if} not found in pod'}
    with STATE_LOCK:
        v = resolve_veth(alias, if_name)
        if not v:
            return 404, {'error': f'interface {alias}:{if_name} not found'}
        # Use port_compat transparent tc clsact mirred + Huawei phy_sim_proto_d so
        # non-eNSP peers (Alpine CE, AR2200, Cisco, S5700, remote workers) bring GE0/7/x PHY UP!
        for iface in (ext_if, v):
            configure_veth_offload(iface)
            run(['ip', 'link', 'set', 'dev', iface, 'promisc', 'on'], check=False)
            run(['ip', 'link', 'set', 'dev', iface, 'up'])
            run(['tc', 'qdisc', 'del', 'dev', iface, 'clsact'], check=False)
            run(['tc', 'qdisc', 'add', 'dev', iface, 'clsact'])
        for src, dst in ((ext_if, v), (v, ext_if)):
            run(['tc', 'filter', 'replace', 'dev', src, 'ingress', 'pref', '1', 'protocol', '0x0707',
                 'handle', '1', 'matchall', 'action', 'drop' if src == ext_if else 'pass'])
            run(['tc', 'filter', 'replace', 'dev', src, 'ingress', 'pref', '10', 'protocol', 'all',
                 'handle', '1', 'matchall', 'action', 'mirred', 'egress', 'redirect', 'dev', dst])
        phy_dir = Path('/run/ensp-phy')
        phy_dir.mkdir(exist_ok=True)
        phy_proc = None
        if Path('/usr/bin/phy_sim_proto_d').exists():
            phy_proc = sp.Popen(['/usr/bin/phy_sim_proto_d', v, str(phy_dir / v), 'PC'],
                                stdout=sp.DEVNULL, stderr=sp.DEVNULL)
        EXT_BRIDGES[trunk_idx] = {'veth': v, 'ext_if': ext_if, 'alias': alias, 'phy_proc': phy_proc}
    return 200, {'trunk_idx': trunk_idx, 'ext_if': ext_if, 'veth': v}


def detach_ext_bridge(trunk_idx):
    with STATE_LOCK:
        eb = EXT_BRIDGES.pop(trunk_idx, None)
    if not eb:
        return 404, {'error': f'trunk {trunk_idx} not attached'}
    proc = eb.get('phy_proc')
    if proc is not None:
        try:
            proc.terminate()
            proc.wait(timeout=2)
        except Exception:
            try:
                proc.kill()
            except Exception:
                pass
    for iface in (eb['veth'], eb['ext_if']):
        run(['tc', 'qdisc', 'del', 'dev', iface, 'clsact'], check=False)
        run(['ip', 'link', 'set', iface, 'down'], check=False)
    return 200, {'detached': trunk_idx}


def get_stats():
    node_rss = {}
    link_stats = {}
    with STATE_LOCK:
        nodes_snap = dict(NODES)
        links_snap = dict(LINKS)

    for alias, n in nodes_snap.items():
        rss_mb = 0
        cdir = node_mem_cgroup(n)
        if cdir:
            p = cdir / 'memory.usage_in_bytes'
            if p.exists():
                try:
                    rss_mb = int(p.read_text().strip()) // (1024 * 1024)
                except Exception:
                    pass
        node_rss[alias] = rss_mb

    for lid, lnk in links_snap.items():
        v = lnk['capture_if']
        sdir = Path(f'/sys/class/net/{v}/statistics')
        try:
            rx_p = int((sdir / 'rx_packets').read_text().strip())
            tx_p = int((sdir / 'tx_packets').read_text().strip())
            rx_b = int((sdir / 'rx_bytes').read_text().strip())
            tx_b = int((sdir / 'tx_bytes').read_text().strip())
            link_stats[lid] = {'packets': rx_p + tx_p, 'bytes': rx_b + tx_b}
        except Exception:
            pass

    zram_orig_mb = 0
    zram_compr_mb = 0
    try:
        mm = Path('/sys/block/zram0/mm_stat').read_text().split()
        zram_orig_mb = int(mm[0]) // (1024 * 1024)
        zram_compr_mb = int(mm[2]) // (1024 * 1024)
    except Exception:
        pass
    hp_total = 0
    hp_free = 0
    mem_free_mb = 0
    mem_avail_mb = 0
    cached_mb = 0
    try:
        for line in Path('/proc/meminfo').read_text().splitlines():
            if line.startswith('HugePages_Total:'):
                hp_total = int(line.split()[1])
            elif line.startswith('HugePages_Free:'):
                hp_free = int(line.split()[1])
            elif line.startswith('MemFree:'):
                mem_free_mb = int(line.split()[1]) // 1024
            elif line.startswith('MemAvailable:'):
                mem_avail_mb = int(line.split()[1]) // 1024
            elif line.startswith('Cached:'):
                cached_mb = int(line.split()[1]) // 1024
    except Exception:
        pass
    balloon = Path('/sys/bus/virtio/drivers/virtio_balloon').exists()
    ksm_sharing_mb = 0
    try:
        ps = Path('/sys/kernel/mm/ksm/pages_sharing')
        if ps.exists():
            ksm_sharing_mb = (int(ps.read_text().strip()) * 4096) // (1024 * 1024)
    except Exception:
        pass

    return 200, {
        'nodes_rss_mb': node_rss,
        'link_stats': link_stats,
        'zram_orig_mb': zram_orig_mb,
        'zram_compr_mb': zram_compr_mb,
        'hugepages_total': hp_total,
        'hugepages_free': hp_free,
        'mem_free_mb': mem_free_mb,
        'mem_avail_mb': mem_avail_mb,
        'cached_mb': cached_mb,
        'balloon': balloon,
        'ksm_sharing_mb': ksm_sharing_mb,
    }


def switch_reserve(mem, count):
    # After VRP startup this TOR uses 62 x 2 MiB pages in the NAC lab.
    # Keep 96 per board or all used/reserved pages plus 32 spare per board.
    busy = mem['HugePages_Total'] - mem['HugePages_Free'] + mem['HugePages_Rsvd']
    return min(mem['HugePages_Total'], max(96 * count, busy + 32 * count))


def switch_ready(alias):
    # Run once for each new cohort, inside the disposable guest only. Leave
    # firmware overcommit intact so later allocations can still grow the pool.
    with VPNF_LOCK, STATE_LOCK:
        node = NODES.get(alias)
        if not node or node.get('console_seen'):
            return
        node['console_seen'] = True
        if not all(n.get('console_seen') for n in NODES.values()):
            return
        try:
            mem = {line.split(':')[0]: int(line.split()[1]) for line in
                   Path('/proc/meminfo').read_text().splitlines() if line.startswith('HugePages_')}
            target = switch_reserve(mem, len(NODES))
            if target < mem['HugePages_Total']:
                Path('/proc/sys/vm/nr_hugepages').write_text(str(target))
            print('SW_HUGEPAGES', len(NODES), mem['HugePages_Total'], target, flush=True)
        except (KeyError, ValueError, OSError) as exc:
            print('SW_RECLAIM_SKIPPED', exc, flush=True)
        nodes_snap = dict(NODES)
    reclaim_switch_memory(nodes_snap, target_mb=448)
    drop_caches()


def handle_console_stream(conn, alias):
    with STATE_LOCK:
        node = NODES.get(alias)
    if not node:
        try:
            conn.sendall(f'ERR node {alias} not found\r\n'.encode())
        except Exception:
            pass
        return

    cname = node['container']
    cdir = str(WORK / 'containers' / alias / node['board'])

    if node.get('kind') == 'ap':
        # ARM Fit AP console via vpnf console -d <alias>
        pid, fd = pty.fork()
        if pid == 0:
            try:
                os.chdir(str(WORK))
                os.environ['TERM'] = 'vt100'
                os.environ['PYTHONPATH'] = '/opt/vpnf/scripts'
                os.environ['VPNF_WORKSPACE_PATH'] = str(WORK)
                os.execv('/usr/local/bin/vpnf', ['/usr/local/bin/vpnf', 'console', '-d', alias])
            except Exception:
                os._exit(1)
    else:
        # Wait until VRP CONSOLE process is actually running inside the container before
        # exec'ing time_client (running time_client prematurely hangs with 0 bytes output!).
        wait_deadline = time.time() + 420.0
        while time.time() < wait_deadline:
            with STATE_LOCK:
                if alias not in NODES:
                    return
            # Abort early if client closed TCP socket
            try:
                r, _, _ = select.select([conn], [], [], 0.0)
                if r:
                    peek = conn.recv(1, socket.MSG_PEEK)
                    if not peek:
                        return
            except Exception:
                return
            top = sp.run(['docker', 'top', cname, '-eo', 'pid,args'], stdout=sp.PIPE, stderr=sp.DEVNULL, text=True).stdout
            if './location' in top and ' -n CONSOLE ' in top:
                if SW:
                    switch_ready(alias)
                else:
                    with STATE_LOCK:
                        nobj = NODES.get(alias)
                        first = bool(nobj and not nobj.get('console_seen'))
                        if first:
                            nobj['console_seen'] = True
                            snap = {alias: nobj}
                    if first:
                        # Gently compress cold VRPv8 boot pages into zstd zram & report free pages
                        # to Host once post-CONSOLE module / linecard init completes.
                        delay_s = 35.0 if P.get('type') == 'ac' else 45.0
                        target_mb = 640 if P.get('type') == 'ac' else 704
                        threading.Timer(
                            delay_s,
                            lambda s=snap, t=target_mb: (reclaim_switch_memory(s, target_mb=t), drop_caches()),
                        ).start()
                time.sleep(1.5)
                break
            time.sleep(1.0)

        pid, fd = pty.fork()
        if pid == 0:
            try:
                os.chdir(cdir)
                os.environ['TERM'] = 'vt100'
                os.execv('/usr/local/bin/time_client', ['/usr/local/bin/time_client'])
            except Exception:
                os._exit(1)

    try:
        tty.setraw(fd)
    except Exception:
        pass

    try:
        conn.settimeout(5.0)
        while True:
            r, _, _ = select.select([conn, fd], [], [], 1.0)
            if conn in r:
                try:
                    data = conn.recv(4096)
                    if not data:
                        break
                    os.write(fd, data)
                except OSError:
                    break
            if fd in r:
                try:
                    data = os.read(fd, 8192)
                    if not data:
                        break
                    conn.sendall(data)
                except OSError:
                    break
    finally:
        try:
            os.close(fd)
        except Exception:
            pass
        try:
            os.kill(pid, 9)
            os.waitpid(pid, 0)
        except Exception:
            pass


def send_http(conn, code, obj):
    body = json.dumps(obj).encode('utf-8')
    reason = {200: 'OK', 400: 'Bad Request', 404: 'Not Found', 409: 'Conflict', 500: 'Internal Server Error'}.get(code, 'OK')
    hdr = (
        f'HTTP/1.1 {code} {reason}\r\n'
        f'Content-Type: application/json\r\n'
        f'Content-Length: {len(body)}\r\n'
        f'Connection: close\r\n\r\n'
    ).encode('ascii')
    conn.sendall(hdr + body)


class AgentHandler(socketserver.BaseRequestHandler):
    def handle(self):
        conn = self.request
        conn.settimeout(30.0)
        buf = b''
        while b'\n' not in buf and len(buf) < 4096:
            chunk = conn.recv(4096)
            if not chunk:
                return
            buf += chunk
        first_line, rest = buf.split(b'\n', 1)
        line = first_line.decode('utf-8', errors='replace').strip()

        # Raw TCP Console Upgrade: "CONSOLE <alias>\n"
        if line.startswith('CONSOLE '):
            alias = line.split(' ', 1)[1].strip()
            handle_console_stream(conn, alias)
            return

        # Standard HTTP/1.1 request
        parts = line.split()
        if len(parts) < 2:
            return
        method, path = parts[0], parts[1]

        # Read headers until \r\n\r\n
        raw = rest
        while b'\r\n\r\n' not in raw and len(raw) < 65536:
            chunk = conn.recv(4096)
            if not chunk:
                break
            raw += chunk
        if b'\r\n\r\n' in raw:
            hdr_raw, body_bytes = raw.split(b'\r\n\r\n', 1)
        else:
            hdr_raw, body_bytes = raw, b''

        content_len = 0
        for hline in hdr_raw.decode('utf-8', errors='replace').split('\r\n'):
            if hline.lower().startswith('content-length:'):
                content_len = int(hline.split(':', 1)[1].strip())
        while len(body_bytes) < content_len:
            chunk = conn.recv(min(65536, content_len - len(body_bytes)))
            if not chunk:
                break
            body_bytes += chunk

        body = {}
        if body_bytes.strip():
            try:
                body = json.loads(body_bytes.decode('utf-8'))
            except Exception:
                pass

        try:
            if method == 'GET' and path == '/health':
                if BOOT_ERROR:
                    send_http(conn, 500, {'status': 'error', 'error': BOOT_ERROR})
                else:
                    send_http(conn, 200, {
                        'status': 'ok' if BOOT_READY else 'booting',
                        'type': P['type'],
                        'image': P['image'],
                        'interfaces': P['external_interfaces'],
                    })
            elif method == 'POST' and path == '/nodes':
                code, resp = create_node(body)
                send_http(conn, code, resp)
            elif method == 'DELETE' and path.startswith('/nodes/'):
                alias = path.split('/')[2]
                code, resp = delete_node(alias)
                send_http(conn, code, resp)
            elif method == 'POST' and path.startswith('/nodes/') and path.endswith('/pause'):
                alias = path.split('/')[2]
                with STATE_LOCK:
                    n = NODES.get(alias)
                if not n:
                    send_http(conn, 404, {'error': 'not found'})
                else:
                    run(['docker', 'pause', n['container']], check=False)
                    send_http(conn, 200, {'status': 'paused'})
            elif method == 'POST' and path.startswith('/nodes/') and path.endswith('/resume'):
                alias = path.split('/')[2]
                with STATE_LOCK:
                    n = NODES.get(alias)
                if not n:
                    send_http(conn, 404, {'error': 'not found'})
                else:
                    run(['docker', 'unpause', n['container']], check=False)
                    send_http(conn, 200, {'status': 'running'})
            elif method == 'POST' and path == '/links':
                code, resp = connect_link(body)
                send_http(conn, code, resp)
            elif method == 'DELETE' and path.startswith('/links/'):
                lid = path.split('/')[2]
                code, resp = disconnect_link(lid)
                send_http(conn, code, resp)
            elif method == 'POST' and path.startswith('/links/') and path.endswith('/impair'):
                lid = path.split('/')[2]
                code, resp = impair_link(lid, body)
                send_http(conn, code, resp)
            elif method == 'POST' and path.startswith('/links/') and path.endswith('/capture'):
                lid = path.split('/')[2]
                code, resp = capture_link(lid, body)
                send_http(conn, code, resp)
            elif method == 'POST' and path == '/ext-bridge':
                code, resp = attach_ext_bridge(body)
                send_http(conn, code, resp)
            elif method == 'DELETE' and path.startswith('/ext-bridge/'):
                idx = int(path.split('/')[2])
                code, resp = detach_ext_bridge(idx)
                send_http(conn, code, resp)
            elif method == 'GET' and path == '/stats':
                code, resp = get_stats()
                send_http(conn, code, resp)
            elif method == 'POST' and path == '/reclaim':
                with STATE_LOCK:
                    snap = dict(NODES)
                default_target = 448 if SW else (640 if P.get('type') == 'ac' else 704)
                t_mb = int(body.get('target_mb', default_target)) if isinstance(body, dict) else default_target
                ap_mb = int(body.get('ap_target_mb', 320)) if isinstance(body, dict) else 320
                reclaim_switch_memory(snap, target_mb=t_mb, ap_target_mb=ap_mb)
                drop_caches()
                send_http(conn, 200, {'status': 'ok', 'target_mb': t_mb, 'ap_target_mb': ap_mb})
            else:
                send_http(conn, 404, {'error': f'unknown route {method} {path}'})
        except Exception as e:
            send_http(conn, 500, {'error': str(e)})


class ReusableThreadingTCPServer(socketserver.ThreadingMixIn, socketserver.TCPServer):
    allow_reuse_address = True
    daemon_threads = True


if __name__ == '__main__':
    bootstrap_pod()
    srv = ReusableThreadingTCPServer(('0.0.0.0', 19090), AgentHandler)
    srv.serve_forever()
`
