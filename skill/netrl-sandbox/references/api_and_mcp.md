# NetRL-Sandbox API, MCP & Vendor Reference

## 1. Endpoints Overview (`http://127.0.0.1:18080`)

| Method & Path | Description |
| :--- | :--- |
| `GET /health` | Health check |
| `GET /api/v1/host` | Local host CPU, RAM, ready templates |
| `GET /api/v1/workers` / `POST /api/v1/workers` | List or register remote compute workers |
| `GET /api/v1/templates` | List EVE-NG QEMU & container templates |
| `GET /api/v1/pool` | Golden Snapshots & Frozen Warm Pool status |
| `POST /api/v1/pool/bake` | Bake Golden Booted Snapshots (`{template, slots, start_slot, timeout_sec}`) |
| `POST /api/v1/pool/warm` | Set 0%-CPU Frozen Warm Pool count (`{template, count}`) |
| `GET /api/v1/pods/snapshots` | List baked `ensp-pod` Golden Pod Snapshots across local + remote workers |
| `POST /api/v1/pods/bake` | Bake multi-node `ensp-pod` Golden Pod Snapshot (`{template, count, pic_slot, worker, force}`) |
| `DELETE /api/v1/pods/snapshots/{name}` | Delete a baked `ensp-pod` Golden Pod Snapshot (`?worker=local\|worker1`) |
| `GET / POST /api/v1/sandboxes` | List or create sandboxes (supports inline `nodes`, `externals`, `links`) |
| `POST /api/v1/sandboxes/import?format=unl\|json` | Create sandbox from EVE-NG `.unl` XML or JSON |
| `GET / DELETE /api/v1/sandboxes/{id}` | Inspect live topology JSON or destroy sandbox |
| `GET /api/v1/sandboxes/{id}/topology?format=json\|lab\|xml\|unl\|dot\|mermaid\|svg\|ascii\|mobaxterm` | Real-time structured or visual topology export (`lab` emits portable `*.lab.json`; `svg` uses `0..1000` canvas + annotations when `ui` coords present; `unl` exports `left`/`top`/`icon`; `mobaxterm` emits `.mxtsessions`) |
| `GET /api/v1/sandboxes/{id}/mobaxterm` | Download MobaXterm `.mxtsessions` directly (`?host=&remote_host=&font=Consolas&font_size=10&syntax=cisco&ssh_user=&folder=`; auto-detects LAN IP from HTTP `Host` header) |
| `PATCH /api/v1/sandboxes/{id}/layout` | Update normalized `0..1000` node coordinates (`nodes[id]={x,y,icon?,group?}`), `description`, and `annotations[]` live and persist immediately to `state.json` |
| `POST /api/v1/sandboxes/{id}/pause` / `resume` | Freeze (0% CPU) or resume (<5ms) all nodes |
| `POST /api/v1/sandboxes/{id}/stop` / `start` | Gracefully stop (0% CPU, 0 RAM, preserving qcow2 overlays & `state.json` across `netsimd` restarts) or start a saved lab |
| `GET /api/v1/sandboxes/{id}/configs[?format=tar.gz]` | Parallel export of all active device running-configs as JSON or a complete `.tar.gz` bundle (`lab.json` + `configs/<node>.cfg`) |
| `POST /api/v1/sandboxes/{id}/checkpoints` | Save named Episode checkpoint (`{label}`) |
| `POST /api/v1/sandboxes/{id}/reset` | Fast-reset entire sandbox to checkpoint (`{label}`) |
| `POST /api/v1/sandboxes/{id}/nodes` | Add node (`{id, name, template, worker, vnc, vnc_port, port_forwards[], nic_model, vhost_taps, startup_config, ui}`) |
| `POST /api/v1/sandboxes/{id}/nodes/{node}/stop` / `start` / `wipe` | Stop single node (preserves overlay disk & keeps links in `down` state), start single node (auto-rewires peer links), or factory-wipe overlay (`{restart: true\|false}`) |
| `POST /api/v1/sandboxes/{id}/externals` | Add rootless Internet gateway (`nat_cloud`: DHCP/DNS/NAT + live forwards), `remote_udp` cross-host tunnel, or `tap_bridge` physical bridge endpoint |
| `GET / POST / DELETE /api/v1/sandboxes/{id}/nodes/{node}/forwards[/{fwd}]` | List, add, or remove live host->guest TCP/UDP port forwards (e.g. WebUI 443/8443/80) on `nat_cloud` or inspect QEMU OOB forwards |
| `POST / DELETE /api/v1/sandboxes/{id}/links` | Hot-wire or unplug P2P / L2 Bridge links (zero VM restart, QMP carrier sync) |
| `PATCH /api/v1/sandboxes/{id}/links/{link}/impair` | Inject `delay_ms`, `jitter_ms`, `loss_pct`, `drop_all`, `flap_ms` |
| `GET /api/v1/sandboxes/{id}/links/{link}/capture` | Capture JSON packet summaries or `?format=pcap` |
| `GET /api/v1/sandboxes/{id}/links/{link}/capture/stream` | Live streaming `libpcap` for `wireshark -k -i -` |
| `POST /api/v1/sandboxes/{id}/nodes/{node}/exec` | Execute CLI commands (`{commands[], transport: "auto"\|"ssh"\|"telnet"}`) |
| `POST / GET /api/v1/sandboxes/{id}/nodes/{node}/config` | Push config lines (auto-commit on VRPv8) or fetch running config |
| `POST /api/v1/sandboxes/{id}/nodes/{node}/raw` | Low-level send/expect (`{input, expect_regex, timeout_ms}`) |
| `GET /api/v1/sandboxes/{id}/nodes/{node}/console/log` | Trailing 256KB serial console buffer |
| `GET /api/v1/sandboxes/{id}/nodes/{node}/console/ws` | Live WebSocket serial console |

## 2. Native MCP Server Integration

- **Streamable HTTP**: `POST http://127.0.0.1:18080/mcp`
- **stdio**: `./bin/netsimd --mcp-stdio --workers worker1=http://10.0.0.20:18080`

Exposed **35 MCP Tools**:
`worker_list`, `template_list`, `pool_status`, `pool_bake`, `pool_warm`, `sandbox_list`, `sandbox_create`, `sandbox_destroy`, `sandbox_pause`, `sandbox_resume`, `sandbox_stop`, `sandbox_start`, `sandbox_update_layout`, `sandbox_export_configs`, `sandbox_checkpoint_save`, `sandbox_reset`, `node_add`, `node_remove`, `node_stop`, `node_start`, `node_wipe`, `external_add`, `forward_list`, `forward_add`, `forward_remove`, `link_connect`, `link_disconnect`, `link_impair`, `link_capture`, `topology_export`, `topology_import`, `device_exec`, `device_push_config`, `device_get_config`, `device_console_raw`.

Exposed **MCP Resources**:
- `netsim://templates`
- `netsim://sandboxes`
- `netsim://sandboxes/{id}/topology.json`
- `netsim://sandboxes/{id}/topology.xml`
- `netsim://sandboxes/{id}/topology.mermaid`
- `netsim://sandboxes/{id}/topology.svg`

## 3. Common Ready Templates & Interface Naming

| Template ID | Location | RAM | Vendor FSM | Interface Naming | Notes |
| :--- | :--- | :--- | :--- | :--- | :--- |
| `alpine-host` | local | 64MB | `linux` (`docker exec`) | `eth0..eth3` | 200ms boot; `ping`/`ip`/`socat`/VLAN |
| `huaweiar2200` | local | 512MB | `huawei_vrp5` | `GE0/0/0..2`, `GE1/0/0..3` | 4 baked slots locally (~0.4s boot); MPLS/OSPF/BGP/15ms BFD |
| `huaweis5700` | local | 512MB | `huawei_vrp5` | `GE0/0/1..24` | 1 baked slot locally; push `undo stp enable` for instant L2 |
| `huaweine8000` | local & remote | ~1.7GB/node (`ensp-pod`) | `huawei_vrp8` | `GE0/5/0..9` (`pic_slot=5`), `Eth0/0/0` | Elastic Shared Pod; local 4-node Pod snapshot restores in ~7–10s; SRv6/EVPN/15ms SBFD; pwd `Huawei@123` |
| `huaweiac` | local & remote | 4096MB | `huawei_vrp8` (immediate) | `GE0/0/1..10` | Huawei AirEngine9700-S WLAN AC (CAPWAP + DHCP + WPA2/WPA3 VAP); pwd `Huawei@123` |
| `huaweiap` | local | 4096MB (`qemu`) | `huawei_ap` | `MultiGE0/0/0`, `Wlan0/0/1` | Huawei AirEngine5773-21 Wi-Fi 7 AP (ARM QEMU; deterministic UUID guarantees `ap_id` 1..127) |
| `wifi-sta` | local | 512MB (`qemu`) | `linux` | `wlan0` | Lightweight 29MB `5.10.0-ensp` `simwifi.ko` virtual 802.11 STA (`iw`, `wpa_supplicant`, `udhcpc`, `simwifinl`) |
| `vios` | remote / community | 1024MB | `cisco_ios` | `0..3` (`Gi0/0..3`) | Cisco IOSv 15.9 |
| `viosl2` | remote / community | 1024MB | `cisco_ios` | `0..7` | Cisco L2/L3 Switch |
| `csr1000vng` | remote / community | 4096MB | `cisco_ios` | `0..3` (`Gi1..4`) | Cisco IOS-XE 17.3 |
| `h3cvsr1k` | remote / community | 2048MB | `h3c_comware` | `0..7` | H3C Comware v7 |
| `huaweice6800` | remote / community | 2048MB | `huawei_vrp8` | 22 ports | Huawei CloudEngine VRPv8 |
| `veos` | remote / community | 4096MB | `arista_eos` | `0..8` | Arista vEOS 4.32 |
| `vyos` | remote / community | 512MB | `vyos` | `0..3` (`eth0..3`) | Lightweight Linux router |
