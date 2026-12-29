# NE8000 (eNSP Pro `ensp-pod`) Internals: PIC Slot Relocation & FastIO Low-Latency Driver

Source files (decoupled offline image builders vs. thin runtime):
- `netsim/scripts/images/ne8000/ne8k_fastio.c` & `build.sh` — FastIO shim C source and offline build script
- `netsim/scripts/images/ne8000/patch_pic_slot.py` — Offline ELF PIC slot patcher (generates `libdrv_basic_stub_slot{1..9}.so`)
- `netsim/scripts/images/ensppod/build_pod_base.py` — Offline rootless Pod base builder (bakes `libne8k_fastio.so` into `/etc/ld.so.preload` + pre-generates `/opt/ensp-appliance/pic-slots/` inside `huaweine8000-base.qcow2`)
- `netsim/internal/runtime/ensppod/agent.go` — Runtime `pod_agent.py` (`find_ne8000_slot_stub()` simply bind-mounts the offline-baked stub read-only; zero `.so` embedding or ELF patching in `netsimd`)
- `netsim/internal/runtime/ensppod/pod.go` / `snapshot.go` — Pure Pod VM lifecycle and QMP golden snapshot management

---

## 1. Choosing the NE8000 PIC slot for a lab

**Background.** The eNSP Pro NE8000 image is a stock Huawei VRPv8 container that hard-codes its only simulated line card as **subcard 7** (`GE0/7/0..9`). A real HCIE exam rack uses `GE0/5/0..`, so we relocate the card without touching any VRP code, only by binary-patching one tiny driver stub and the container's environment.

Request field: `pic_slot` (NodeSpec / `--pic-slot`, valid `1..9`, **default 5** for `huaweine8000`; `7` = stock behaviour, no patching).

`create_node()` in `agent.go` does four things when `1 <= pic_slot <= 9 and pic_slot != 7`:

1. **Interface labels.** `data_labels = [f"GE0/{pic_slot}/{i}" ...]`, plus `Eth0/0/0` as management. This list is also written into `vpnf_device_interfaces_map.json` (`ne8000.interfaces`), which is what netsimd uses to translate `GE0/5/3` ↔ veth index.
2. **Mount offline-baked `/opt/ensp-appliance/pic-slots/libdrv_basic_stub_slot<N>.so`** (`find_ne8000_slot_stub()`): pre-generated offline by `netsim/scripts/images/ne8000/patch_pic_slot.py` during `build_pod_base.py huaweine8000`, which rewrites every hard-coded `7` to `pic_slot` (verified by comparing the old bytes first — it aborts with `stub mismatch` if the image version changed):
   | Patch | Old → New |
   |---|---|
   | strings `phymbusnode7`, `extchnode7` | `…node<pic_slot>` |
   | `drv_board_get_type_boardtype` — `cmp edi,7` | `cmp edi,<pic_slot>` |
   | `DRV_CmdGet_LinkStatus` — `cmp esi,7` | `cmp esi,<pic_slot>` |
   | `DRV_ThisPIC_Set_PortShut` — `cmp r12d,7` | `cmp r12d,<pic_slot>` |
   | 10× Mbus register calls `mov r8d,7` | `mov r8d,<pic_slot>` |
   At runtime, `agent.go` simply **bind-mounts the pre-built file read-only over `/lib/libdrv_basic_stub.so`** of that container only (via the vpnf container config `volumes`), so containers with different `pic_slot` can coexist in one Pod with zero runtime binary patching.
3. **Card presence bitmap.** `env_cfg` key `present_boards_bitmap = 0x8000 | (1 << (pic_slot-1))` (bit 15 = MPU/chassis, bit `pic_slot-1` = the PIC) so VRP's device manager registers the card at the new slot.
4. **Port plumbing.** One veth pair per data port (`p_<alias>_<i>` stays in the Pod root netns, `c_<alias>_<i>` moves into the container as `eth<i + data_offset>`), plus the management veth as container `eth0`. Host-side veths start `DOWN`, so the NIC carrier is genuinely down until a link is wired.

Gotchas:
- Different `pic_slot` ⇒ different Golden Pod Snapshot: names are `huaweine8000-n<count>-slot<pic_slot>` (e.g. `huaweine8000-n4-slot5`). `pod-bake --pic-slot 7` creates the stock-layout one.
- `waitENSPNodeReady()` (`sandbox/manager.go`) only treats a node as ready once `0/<pic_slot>/0` appears in `display interface brief`.
- Only `huaweine8000` supports relocation; `huaweis6700` / `huaweiac` use their native labels.

---

## 2. How the FastIO low-latency driver works

### 2.1 Where the latency came from (measured)
Microsecond AF_PACKET timestamps across `H1 → NE1 → NE2 → H2` (13.2 ms RTT) showed:

| Segment | Share |
|---|---|
| External trunk (QEMU virtio-net → UDP → Go PatchPanel → Alpine) | 0.25 ms (1.9 %) |
| Pod VM `tc mirred` + veth bridge (4 crossings) | 0.05 ms (0.4 %) |
| **Inside the NE8000 container** | **12.9 ms (97.7 %)** |

Inside the container, the data plane is the SFE soft-forwarder `libsfe.so` (loaded by process `LM`, `./location -n LM`). It reads/writes ports through **libpcap**, one RX thread per port (`if:0:4 … if:0:13`):

- `DrvOpenRaw` calls `pcap_open_live(dev, 65535, promisc, to_ms = -1, errbuf)` — a *non-blocking* capture handle.
- The RX loop (`0x3fa2c0`, inside `libsfe.so`) calls `pcap_next_ex()`; every time it returns `0` (no packet), after a burst of retries it executes `usleep(0x1388)` = **5000 µs**. So every port wakes at ~200 Hz and a packet waits on average 2.5 ms, up to 5 ms, **per hop** (and the same again for each reply).
- The downstream forwarder `sfe_fwd_0` is already event-driven (`VOS_EventWrite`), so it is not the problem.

So hardware acceleration (SR-IOV, vhost-net, VFIO, DPDK, AVIC, hugepages…) cannot help: the packet reaches the container in microseconds and then sits in a blind 5 ms sleep.

### 2.2 The fix: an `LD_PRELOAD`-style interposer (`ne8k_fastio.c`, 16 KB)
`libne8k_fastio.so` exports its own `pcap_open_live`, `pcap_next_ex` and `pcap_close`, resolved *before* libpcap through `/etc/ld.so.preload`:

1. **`pcap_open_live(dev, snap, promisc, to_ms < 0, …)`** — only for the `to_ms == -1` handles that SFE opens — is replaced by
   `pcap_create → set_snaplen → set_promisc → pcap_set_immediate_mode(1) → set_timeout(1) → pcap_activate → pcap_setnonblock(1)` and the handle's `pcap_get_selectable_fd()` is remembered in a small table. *Immediate mode* disables TPACKET_V3 block batching, so the kernel hands a packet to userspace the instant it arrives. Other callers (`to_ms >= 0`) fall through to the real function untouched.
2. **`pcap_next_ex()`** calls the real function first; if it returns a packet (or an error) it returns immediately. If it returns `0` (idle), instead of letting SFE reach its `usleep(5000)`, it **blocks in `poll(fd, POLLIN, 50 ms)`** and retries once. Packet arrival wakes the thread via the kernel `sk_data_ready` in ~15 µs; idle ports sleep in the kernel at 0 % CPU. The 50 ms timeout keeps SFE's own housekeeping/exit checks alive.
3. **`pcap_close()`** drops the table entry, then calls the real function.

Implementation details that matter:
- libsfe is `dlopen`ed `RTLD_LOCAL`, so `dlsym(RTLD_NEXT, …)` returns NULL; the shim explicitly `dlopen("/usr/lib64/libpcap.so.1.10.4")` (fallback `libpcap.so.1`) and resolves the real symbols from that handle.
- The container userland is glibc 2.34 while the build host is newer, so `dlsym` / `dlopen` / `poll` are pinned with `.symver … @GLIBC_2.2.5`; the only versioned dependency of the `.so` is `GLIBC_2.2.5` (check with `readelf -V`).
- Handle table is a fixed 256-slot array guarded by a trivial spin lock (init and open/close only; the hot path `lookup_fd` is lock-free read).
- The process keeps `Uid 1001`; no extra capabilities are needed (pcap already worked).

### 2.3 How netsimd ships it
- `fastio.go` `//go:embed`s the prebuilt `libne8k_fastio.so`; `renderedPodAgentScript()` base64-substitutes it into the `FASTIO_SO_B64` constant of `pod_agent.py` (so it is part of the agent SHA256 used to validate snapshots).
- At Pod bootstrap `bootstrap_pod()` → `inject_fastio_into_image(P['image'])`: `docker create` the NE8000 image → `docker cp` the `.so` into `/usr/lib64/` → append `/usr/lib64/libne8k_fastio.so` to the container's `/etc/ld.so.preload` (it keeps the vendor's existing `libdrv_basic_stub.so`/`libnb_bsp_stub.so` entries) → `docker commit` over the same image tag. It is idempotent (skips if already present) and skipped for images without `/usr/lib64/libpcap.so.1`. All containers in the Pod (and the golden snapshot) then use the patched image.
- Rebuild the shim only if you change the C file: `gcc -O2 -shared -fPIC -fno-stack-protector -o libne8k_fastio.so ne8k_fastio.c -ldl`, rebuild `netsimd`, then **re-bake** the pod snapshots (`pod-bake`), because the old snapshot embeds the old image.

### 2.4 Measured result (same Pod VM, no CPU pinning / frequency changes)
| Metric | Stock | FastIO |
|---|---|---|
| RX thread `if:0:4` state / idle wakeups | `hrtimer_nanosleep`, 198/s | `do_poll`, 22/s |
| In-Pod VRP ping NE→NE (100 pkts) | 4 / 7 / 11 ms | 1 / 1 / 1 ms (VRP display floor) |
| Host → NE (1 hop, 200 pkts) | 0.75 / 4.3 / 7.8 ms | 0.33 / 0.52 / 1.07 ms |
| Host → NE → NE → Host (2 hops) | 9.0 / 16.5 / 22.4 ms | 0.36 / 0.53 / 1.33 ms |
| Per-hop forwarding inside NE8000 | 2.6 – 4.0 ms | 51 – 178 µs |
Verified again from a freshly baked `huaweine8000-n4-slot5` snapshot (4 NE8000 + 2 hosts restored in 5.4 s).

### 2.5 Verifying / debugging
```bash
# inside the Pod VM (serial console / pod agent): is the shim loaded and are RX threads in poll?
LM=$(pgrep -f '\-n LM ' | head -1)
grep libne8k_fastio /proc/$LM/maps
for t in /proc/$LM/task/*; do [ "$(cat $t/comm)" = if:0:4 ] && cat $t/wchan; done   # expect do_poll*
# container side
docker exec d0_VPNF_TOR cat /etc/ld.so.preload
```
If a node still shows `hrtimer_nanosleep` for `if:0:*`, it was started from an old image/snapshot: delete the snapshot and `pod-bake` again.

### 2.6 Remaining latency & what hardware could still help
After FastIO the budget per direction is ≈ 0.25 ms in the trunk path (QEMU `-netdev dgram` + Go PatchPanel) and ≈ 50–180 µs per NE8000 hop. Only now would `vhost-net` or SR-IOV/VFIO on the trunk NICs (needs host permission/root once) bring any further gain, and only for traffic that leaves the Pod; traffic between NE8000s in the same Pod is pure in-kernel veth.
