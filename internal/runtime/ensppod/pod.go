package ensppod

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	"netsim/internal/dataplane"
	"netsim/internal/runtime/qemu"
)

const ExternalTrunkCount = 12

// ExternalTrunk represents one virtio-net-pci NIC on the Pod VM that bridges an
// in-Pod container interface out into the host Go PatchPanel (for Alpine/AR2200/remote workers).
type ExternalTrunk struct {
	Index     int
	PortID    string
	PanelAddr string
	QemuAddr  string
	InUse     bool
	NodeAlias string
	IfName    string
}

// Pod manages one elastic shared 5.10.0-ensp KVM Pod VM hosting N eNSP Pro
// containers (NE8000X-M14, S6730H-V2, AirEngine9700-S, etc.).
type Pod struct {
	mu          sync.Mutex
	ID          string
	TemplateID  string
	BaseOverlay string
	WorkDir     string
	OverlayDisk string
	AgentDisk   string
	SerialSock  string
	QMPSock     string
	AgentPort   int
	MaxRAMMB    int
	CPUs        int
	panel       *dataplane.PatchPanel
	trunks      []*ExternalTrunk
	httpClient  *http.Client

	cmd          *exec.Cmd
	qmp          *qemu.QMPClient
	running      bool
	paused       bool
	nodeSeq      int
	activeNodes  map[string]bool // alias -> true
	prebaked     []PrebakedNode  // unclaimed prebaked containers from Golden Pod Snapshot
	snapPICSlot  int
	fromSnapshot string
	statsCacheMu sync.RWMutex
	statsCache   *PodStats
	statsAt      time.Time
}

type PodStats struct {
	NodesRSSMB map[string]int64            `json:"nodes_rss_mb"`
	LinkStats  map[string]PodLinkStatEntry `json:"link_stats"`
}

type PodLinkStatEntry struct {
	Packets uint64 `json:"packets"`
	Bytes   uint64 `json:"bytes"`
}

type PodLinkEndpoint struct {
	Alias  string `json:"alias"`
	IfName string `json:"if_name"`
}

type CapturedFrame struct {
	TsNs    int64  `json:"ts_ns"`
	DataB64 string `json:"data_b64"`
}

// PodGroupID maps templates that share a single eNSP Pro Pod VM into a common
// group key. Notably, AirEngine AC (huaweiac) and AirEngine AP (huaweiap) share
// one unified "huaweiwlan" Pod VM (same 5.10.0-ensp kernel + docker + qemu-aarch64
// + 16 GiB zstd zram), cutting AC + 2 AP host RAM roughly in half.
func PodGroupID(tplID string) string {
	if tplID == "huaweiac" || tplID == "huaweiap" {
		return "huaweiwlan"
	}
	return tplID
}

func switchPod(tplID string) bool {
	return tplID == "huaweis6700" || tplID == "x-s6730-fast"
}

func wlanPod(tplID string) bool {
	return tplID == "huaweiwlan" || tplID == "huaweiac" || tplID == "huaweiap"
}

func ne8000Pod(tplID string) bool {
	return strings.Contains(strings.ToLower(tplID), "ne8000")
}

// EnsurePodBaseOverlay locates the offline-built CoW base overlay for an eNSP Pro Pod group.
// Base overlays are prepared offline via `python3 netsim/scripts/images/ensppod/build_pod_base.py <group>`
// so netsimd itself performs zero runtime disk patching or binary injection.
func EnsurePodBaseOverlay(ctx context.Context, dataDir, tplID, backingQcow2 string, extraAPDisk ...string) (string, error) {
	podBaseDir := filepath.Join(dataDir, "ensp-pod")
	basePath := filepath.Join(podBaseDir, tplID+"-base.qcow2")
	if st, err := os.Stat(basePath); err == nil && st.Size() > 0 {
		return basePath, nil
	}
	// Fallback to legacy pre-built overlay next to the backing image dir if present
	if tplID == "huaweine8000" && backingQcow2 != "" {
		legacy := filepath.Join(filepath.Dir(backingQcow2), "..", "..", "ensp-pod-overlay.qcow2")
		if st, err := os.Stat(legacy); err == nil && st.Size() > 0 {
			return legacy, nil
		}
	}
	return "", fmt.Errorf("pre-built ensp-pod base image not found at %s (run: python3 scripts/images/ensppod/build_pod_base.py %s)", basePath, tplID)
}

func qemuBinary() string {
	if qemu.DefaultQemuBinary != "" {
		return qemu.DefaultQemuBinary
	}
	return "qemu-system-x86_64"
}

func hostTotalRAMMB() int {
	raw, err := os.ReadFile("/proc/meminfo")
	if err != nil {
		return 16384
	}
	for _, line := range strings.Split(string(raw), "\n") {
		if strings.HasPrefix(line, "MemTotal:") {
			fields := strings.Fields(line)
			if len(fields) >= 2 {
				kb, err := strconv.Atoi(fields[1])
				if err == nil && kb > 0 {
					return kb / 1024
				}
			}
		}
	}
	return 16384
}

func reserveFreeTCPPort() (int, error) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return 0, err
	}
	port := ln.Addr().(*net.TCPAddr).Port
	_ = ln.Close()
	return port, nil
}

func reserveFreeUDPAddr() (string, error) {
	c, err := net.ListenPacket("udp4", "127.0.0.1:0")
	if err != nil {
		return "", err
	}
	addr := c.LocalAddr().String()
	_ = c.Close()
	return addr, nil
}

// NewPod allocates workspace, external trunk UDP ports, and configuration for one shared Pod VM.
func NewPod(id, tplID, baseOverlay, workDir string, panel *dataplane.PatchPanel) (*Pod, error) {
	if err := os.MkdirAll(workDir, 0755); err != nil {
		return nil, err
	}
	agentPort, err := reserveFreeTCPPort()
	if err != nil {
		return nil, fmt.Errorf("reserve pod agent tcp port: %w", err)
	}

	// Compute elastic ceiling: 72% of host RAM, clamped [6144, 32768] MB (holds 16+ NE8000s per Pod with fast page-table init).
	// KVM uses demand paging + virtio-balloon free-page-reporting, so idle RSS is only ~625-1100MB!
	maxRAM := hostTotalRAMMB() * 72 / 100
	if maxRAM < 6144 {
		maxRAM = 6144
	}
	if maxRAM > 32768 {
		maxRAM = 32768
	}
	if switchPod(tplID) {
		// S6730H-V2 Pods enable 16 GiB in-RAM zstd zram (~8.9:1 compression on VRPv8)
		// + on-demand HugePages (nr_hugepages=0). Keep virtual guest RAM at 6.5 GiB so
		// VRPv8 MemReli stays well under its 85% overload threshold during 6-switch boot
		// (preventing GE1/0/1..10 subcard rejection), while zram + virtio-balloon keeps
		// steady-state Host QEMU PSS around ~5.2-5.6 GiB!
		defaultSwMax := 6656
		if hostTotalRAMMB() > 32768 {
			defaultSwMax = 12288
		}
		if capMB := os.Getenv("NETSIM_S6700_POD_MAX_MB"); capMB != "" {
			limit, err := strconv.Atoi(capMB)
			if err != nil || limit < 3072 {
				return nil, fmt.Errorf("NETSIM_S6700_POD_MAX_MB must be an integer >= 3072")
			}
			if limit < maxRAM {
				maxRAM = limit
			}
		} else if defaultSwMax < maxRAM {
			maxRAM = defaultSwMax
		}
	} else if wlanPod(tplID) {
		// Unified AC + AP Pod (huaweiwlan) with 16 GiB zstd zram + on-demand HugePages.
		// Guest RAM must be >= 4.5 GiB so AirEngine9700-S VRPv8 MemReli stays well below
		// its 85% overload threshold (avoiding 0x801f2e CFG rejections) when co-located with
		// 2x ARM Fit APs; virtio-balloon free-page-reporting + zstd zram keeps actual Host PSS ~2.8-3.4 GiB!
		defaultWlanMax := 4608
		if hostTotalRAMMB() > 32768 {
			defaultWlanMax = 8192
		}
		if capMB := os.Getenv("NETSIM_WLAN_POD_MAX_MB"); capMB != "" {
			limit, err := strconv.Atoi(capMB)
			if err != nil || limit < 3584 {
				return nil, fmt.Errorf("NETSIM_WLAN_POD_MAX_MB must be an integer >= 3584")
			}
			if limit < maxRAM {
				maxRAM = limit
			}
		} else if defaultWlanMax < maxRAM {
			maxRAM = defaultWlanMax
		}
	} else if ne8000Pod(tplID) {
		// NE8000X-M14 Pods enable 16 GiB in-RAM zstd zram + on-demand HugePages +
		// gentle post-boot cold-page compression so 6x NE8000 fit comfortably on
		// 16-24 GiB hosts (~5.5-7 GiB Host PSS) without tripping VRPv8 MemReli 85%
		// during GE0/5/x linecard registration.
		defaultNE8kMax := 8192
		if hostTotalRAMMB() > 32768 {
			defaultNE8kMax = 16384
		}
		if capMB := os.Getenv("NETSIM_NE8000_POD_MAX_MB"); capMB != "" {
			limit, err := strconv.Atoi(capMB)
			if err != nil || limit < 4096 {
				return nil, fmt.Errorf("NETSIM_NE8000_POD_MAX_MB must be an integer >= 4096")
			}
			if limit < maxRAM {
				maxRAM = limit
			}
		} else if defaultNE8kMax < maxRAM {
			maxRAM = defaultNE8kMax
		}
	}
	cpus := runtime.NumCPU() * 2 / 3
	if cpus < 4 {
		cpus = 4
	}
	if cpus > 20 {
		cpus = 20
	}
	if wlanPod(tplID) && cpus > 6 {
		// 6 vCPUs is ideal for 1x AC + 2x AP and avoids VRPv8 spawning 20-core per-CPU pools!
		cpus = 6
	}

	// Register 12 external trunk virtio NICs into Go PatchPanel
	trunks := make([]*ExternalTrunk, 0, ExternalTrunkCount)
	for i := 0; i < ExternalTrunkCount; i++ {
		portID := fmt.Sprintf("pod-%s:ext%d", id, i)
		ep, panelPort, qemuPort, err := dataplane.NewQemuUDPPort(portID)
		if err != nil {
			for _, t := range trunks {
				panel.UnregisterPort(t.PortID)
			}
			return nil, err
		}
		if err := panel.RegisterPort(ep); err != nil {
			_ = ep.Close()
			for _, t := range trunks {
				panel.UnregisterPort(t.PortID)
			}
			return nil, err
		}
		trunks = append(trunks, &ExternalTrunk{
			Index:     i,
			PortID:    portID,
			PanelAddr: fmt.Sprintf("127.0.0.1:%d", panelPort),
			QemuAddr:  fmt.Sprintf("127.0.0.1:%d", qemuPort),
		})
	}

	return &Pod{
		ID:          id,
		TemplateID:  tplID,
		BaseOverlay: baseOverlay,
		WorkDir:     workDir,
		OverlayDisk: filepath.Join(workDir, "pod.qcow2"),
		AgentDisk:   filepath.Join(workDir, "agent.raw"),
		SerialSock:  filepath.Join(workDir, "serial.sock"),
		QMPSock:     filepath.Join(workDir, "qmp.sock"),
		AgentPort:   agentPort,
		MaxRAMMB:    maxRAM,
		CPUs:        cpus,
		panel:       panel,
		trunks:      trunks,
		httpClient: &http.Client{
			Timeout:   180 * time.Second,
			Transport: &http.Transport{Proxy: nil},
		},
		activeNodes: make(map[string]bool),
	}, nil
}

func (p *Pod) buildQemuArgs(incoming bool) []string {
	args := []string{
		"-name", "netsim-pod-" + p.ID,
		"-machine", "type=pc,accel=kvm,mem-merge=on",
		"-cpu", "host,vmx=off,svm=off",
		"-smp", strconv.Itoa(p.CPUs),
		"-m", strconv.Itoa(p.MaxRAMMB),
		"-nographic", "-no-user-config", "-nodefaults",
		"-rtc", "base=utc,driftfix=slew",
		"-device", "virtio-balloon-pci,free-page-reporting=on,deflate-on-oom=on",
		"-drive", fmt.Sprintf("file=%s,if=virtio,bus=0,unit=0,cache=writeback", p.OverlayDisk),
		"-drive", fmt.Sprintf("file=%s,format=raw,if=virtio,readonly=on", p.AgentDisk),
		"-chardev", fmt.Sprintf("socket,id=serial0,path=%s,server=on,wait=off", p.SerialSock),
		"-serial", "chardev:serial0",
		"-qmp", fmt.Sprintf("unix:%s,server=on,wait=off", p.QMPSock),
		// NIC 0 (eth0): QEMU SLIRP user-mode mgmt NIC forwarding host AgentPort -> guest 19090
		"-netdev", fmt.Sprintf("user,id=mgmt0,hostfwd=tcp:127.0.0.1:%d-:19090", p.AgentPort),
		"-device", "virtio-net-pci,netdev=mgmt0,mac=52:54:00:fe:00:00",
	}

	// NICs 1..12 (eth1..eth12): External trunk virtio-net-pci NICs wired to Go PatchPanel!
	for _, t := range p.trunks {
		qHost, qPort, _ := net.SplitHostPort(t.QemuAddr)
		pHost, pPort, _ := net.SplitHostPort(t.PanelAddr)
		ndID := fmt.Sprintf("ext%d", t.Index)
		mac := fmt.Sprintf("52:54:00:fe:01:%02x", t.Index)
		args = append(args,
			"-netdev", fmt.Sprintf("dgram,id=%s,local.type=inet,local.host=%s,local.port=%s,remote.type=inet,remote.host=%s,remote.port=%s",
				ndID, qHost, qPort, pHost, pPort),
			"-device", fmt.Sprintf("virtio-net-pci,netdev=%s,mac=%s,ioeventfd=on,tx=bh,gso=off,guest_tso4=off,guest_tso6=off,guest_ecn=off,guest_ufo=off",
				ndID, mac),
		)
	}
	if incoming {
		args = append(args, "-incoming", "defer")
	}
	return args
}

// Start boots the shared 5.10.0-ensp Pod VM, injects pod_agent.py via /dev/vdb, and waits until healthy (~8s).
func (p *Pod) Start(ctx context.Context) error {
	p.mu.Lock()
	if p.running {
		p.mu.Unlock()
		return nil
	}
	p.mu.Unlock()

	// Create ephemeral CoW disk backed by baseOverlay
	_ = os.Remove(p.OverlayDisk)
	if out, err := exec.CommandContext(ctx, "qemu-img", "create", "-f", "qcow2",
		"-b", p.BaseOverlay, "-F", "qcow2", p.OverlayDisk).CombinedOutput(); err != nil {
		return fmt.Errorf("create pod overlay disk: %v (%s)", err, string(out))
	}

	// Write pod_agent.py padded to 4096-byte boundary as read-only raw /dev/vdb
	rawBytes := []byte(podAgentScript)
	if pad := (4096 - (len(rawBytes) % 4096)) % 4096; pad > 0 {
		rawBytes = append(rawBytes, bytes.Repeat([]byte("\n"), pad)...)
	}
	if err := os.WriteFile(p.AgentDisk, rawBytes, 0644); err != nil {
		return fmt.Errorf("write pod agent disk: %w", err)
	}

	args := p.buildQemuArgs(false)

	cmd := exec.Command(qemuBinary(), args...)
	logFile, _ := os.Create(filepath.Join(p.WorkDir, "qemu.log"))
	if logFile != nil {
		cmd.Stdout = logFile
		cmd.Stderr = logFile
	}
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("start ensp-pod qemu: %w", err)
	}

	p.mu.Lock()
	p.cmd = cmd
	p.running = true
	p.mu.Unlock()

	// Connect QMP
	qmpClient, err := qemu.DialQMP(ctx, p.QMPSock)
	if err != nil {
		_ = p.Stop()
		return fmt.Errorf("connect pod QMP: %w", err)
	}
	p.mu.Lock()
	p.qmp = qmpClient
	p.mu.Unlock()

	// Bootstrap pod_agent.py via serial console
	log.Printf("[ensp-pod] %s: booting shared 5.10.0-ensp VM (maxRAM=%dMB, cpus=%d, agentPort=%d)...", p.ID, p.MaxRAMMB, p.CPUs, p.AgentPort)
	if err := p.launchAgentViaSerial(ctx); err != nil {
		_ = p.Stop()
		return fmt.Errorf("bootstrap pod agent: %w", err)
	}
	log.Printf("[ensp-pod] %s: serial shell ready, waiting for pod_agent /health...", p.ID)

	// Poll GET /health until BOOT_READY=True (image loaded & workspace ready)
	deadline := time.Now().Add(90 * time.Second)
	for time.Now().Before(deadline) {
		var resp struct {
			Status string `json:"status"`
			Error  string `json:"error"`
		}
		hctx, hcancel := context.WithTimeout(ctx, 2*time.Second)
		err := p.doJSON(hctx, "GET", "/health", nil, &resp)
		hcancel()
		if err == nil {
			if resp.Status == "ok" {
				log.Printf("[ensp-pod] %s: pod_agent healthy (hostRSS=%dMB)!", p.ID, p.HostRSSMB())
				return nil
			}
			if resp.Status == "error" {
				_ = p.Stop()
				return fmt.Errorf("pod agent boot error: %s", resp.Error)
			}
		}
		select {
		case <-ctx.Done():
			_ = p.Stop()
			return ctx.Err()
		case <-time.After(400 * time.Millisecond):
		}
	}
	_ = p.Stop()
	return fmt.Errorf("timeout waiting for ensp-pod agent /health on port %d", p.AgentPort)
}

func (p *Pod) launchAgentViaSerial(ctx context.Context) error {
	var conn net.Conn
	var err error
	for i := 0; i < 40; i++ {
		conn, err = net.DialTimeout("unix", p.SerialSock, 300*time.Millisecond)
		if err == nil {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	if err != nil {
		return fmt.Errorf("dial pod serial: %w", err)
	}
	defer conn.Close()

	buf := make([]byte, 4096)
	var acc strings.Builder
	deadline := time.Now().Add(90 * time.Second)
	shellReady := false
	lastPoke := time.Time{}
	for time.Now().Before(deadline) {
		select {
		case <-ctx.Done():
			return ctx.Err()
		default:
		}
		if time.Since(lastPoke) >= 1200*time.Millisecond {
			// Arithmetic expansion ONLY evaluates to __POD_23456__ inside a real running bash shell (never tty echo!)
			_, _ = conn.Write([]byte("echo __POD_$((20000+3456))__\n"))
			lastPoke = time.Now()
		}
		_ = conn.SetReadDeadline(time.Now().Add(300 * time.Millisecond))
		n, rerr := conn.Read(buf)
		if n > 0 {
			acc.Write(buf[:n])
			if strings.Contains(acc.String(), "__POD_23456__") {
				shellReady = true
				break
			}
		}
		_ = rerr
	}
	if !shellReady {
		return fmt.Errorf("pod linux shell not ready within 45s")
	}

	// Copy /dev/vdb -> /tmp/pod_agent.py and start it in background!
	launch := "cat /dev/vdb > /tmp/pod_agent.py && nohup python3 -u /tmp/pod_agent.py > /tmp/pod_agent.log 2>&1 </dev/null & echo __AGENT_$((10000+9090))__\n"
	if _, err := conn.Write([]byte(launch)); err != nil {
		return err
	}
	acc.Reset()
	ackDeadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(ackDeadline) {
		_ = conn.SetReadDeadline(time.Now().Add(300 * time.Millisecond))
		n, _ := conn.Read(buf)
		if n > 0 {
			acc.Write(buf[:n])
			if strings.Contains(acc.String(), "__AGENT_19090__") {
				break
			}
		}
	}
	return nil
}

func (p *Pod) doJSON(ctx context.Context, method, path string, reqBody any, respOut any) error {
	var bodyReader io.Reader
	if reqBody != nil {
		raw, err := json.Marshal(reqBody)
		if err != nil {
			return err
		}
		bodyReader = bytes.NewReader(raw)
	}
	url := fmt.Sprintf("http://127.0.0.1:%d%s", p.AgentPort, path)
	req, err := http.NewRequestWithContext(ctx, method, url, bodyReader)
	if err != nil {
		return err
	}
	if reqBody != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := p.httpClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	rawResp, err := io.ReadAll(resp.Body)
	if err != nil {
		return err
	}
	if resp.StatusCode >= 400 {
		return fmt.Errorf("pod agent %s %s (%d): %s", method, path, resp.StatusCode, strings.TrimSpace(string(rawResp)))
	}
	if respOut != nil && len(rawResp) > 0 {
		return json.Unmarshal(rawResp, respOut)
	}
	return nil
}

// AllocateAlias returns a short safe Linux-ifname-compatible alias ("d0", "d1", ...).
func (p *Pod) AllocateAlias() string {
	p.mu.Lock()
	defer p.mu.Unlock()
	alias := fmt.Sprintf("d%d", p.nodeSeq)
	p.nodeSeq++
	p.activeNodes[alias] = true
	return alias
}

func (p *Pod) CreateNode(ctx context.Context, alias string, slotIdx uint8, picSlot int, nodeTpl ...string) ([]string, string, error) {
	var resp struct {
		Alias      string   `json:"alias"`
		Container  string   `json:"container"`
		SysMAC     string   `json:"sys_mac"`
		Interfaces []string `json:"interfaces"`
	}
	tplName := ""
	if len(nodeTpl) > 0 {
		tplName = nodeTpl[0]
	}
	err := p.doJSON(ctx, "POST", "/nodes", map[string]any{
		"alias":        alias,
		"slot_idx":     slotIdx,
		"pic_slot":     picSlot,
		"template":     tplName,
		"wait_console": false,
	}, &resp)
	if err != nil {
		p.mu.Lock()
		delete(p.activeNodes, alias)
		p.mu.Unlock()
		return nil, "", err
	}
	return resp.Interfaces, resp.SysMAC, nil
}

func (p *Pod) DeleteNode(ctx context.Context, alias string) (int, error) {
	// Detach any external trunk used by this alias first
	p.mu.Lock()
	var usedTrunks []int
	for _, t := range p.trunks {
		if t.InUse && t.NodeAlias == alias {
			usedTrunks = append(usedTrunks, t.Index)
		}
	}
	p.mu.Unlock()
	for _, tidx := range usedTrunks {
		_ = p.ReleaseExternalTrunk(ctx, tidx)
	}

	err := p.doJSON(ctx, "DELETE", "/nodes/"+alias, nil, nil)
	p.mu.Lock()
	delete(p.activeNodes, alias)
	remaining := len(p.activeNodes)
	p.mu.Unlock()
	return remaining, err
}

func (p *Pod) PauseNode(ctx context.Context, alias string) error {
	return p.doJSON(ctx, "POST", "/nodes/"+alias+"/pause", nil, nil)
}

func (p *Pod) ResumeNode(ctx context.Context, alias string) error {
	return p.doJSON(ctx, "POST", "/nodes/"+alias+"/resume", nil, nil)
}

func (p *Pod) ConnectLink(ctx context.Context, linkID string, eps []PodLinkEndpoint, imp dataplane.ImpairmentConfig) error {
	return p.doJSON(ctx, "POST", "/links", map[string]any{
		"id":         linkID,
		"endpoints":  eps,
		"impairment": imp,
	}, nil)
}

func (p *Pod) DisconnectLink(ctx context.Context, linkID string) error {
	return p.doJSON(ctx, "DELETE", "/links/"+linkID, nil, nil)
}

func (p *Pod) ImpairLink(ctx context.Context, linkID string, imp dataplane.ImpairmentConfig, flapMs int) error {
	return p.doJSON(ctx, "POST", "/links/"+linkID+"/impair", map[string]any{
		"impairment": imp,
		"flap_ms":    flapMs,
	}, nil)
}

func (p *Pod) CaptureLink(ctx context.Context, linkID string, duration time.Duration, maxPackets int) ([][]byte, []time.Time, error) {
	var resp struct {
		Frames []CapturedFrame `json:"frames"`
	}
	err := p.doJSON(ctx, "POST", "/links/"+linkID+"/capture", map[string]any{
		"duration_ms": duration.Milliseconds(),
		"max_packets": maxPackets,
	}, &resp)
	if err != nil {
		return nil, nil, err
	}
	frames := make([][]byte, 0, len(resp.Frames))
	times := make([]time.Time, 0, len(resp.Frames))
	for _, f := range resp.Frames {
		raw, err := base64.StdEncoding.DecodeString(f.DataB64)
		if err != nil {
			continue
		}
		frames = append(frames, raw)
		times = append(times, time.Unix(0, f.TsNs))
	}
	return frames, times, nil
}

// AcquireExternalTrunk binds an in-Pod container interface to one of the Pod's
// virtio-net-pci trunk NICs and returns (trunkIdx, PatchPanel PortID).
func (p *Pod) AcquireExternalTrunk(ctx context.Context, alias, ifName string) (int, string, error) {
	p.mu.Lock()
	var chosen *ExternalTrunk
	for _, t := range p.trunks {
		if !t.InUse {
			t.InUse = true
			t.NodeAlias = alias
			t.IfName = ifName
			chosen = t
			break
		}
	}
	p.mu.Unlock()
	if chosen == nil {
		return -1, "", fmt.Errorf("pod %s exhausted all %d external trunk NICs", p.ID, ExternalTrunkCount)
	}

	if err := p.doJSON(ctx, "POST", "/ext-bridge", map[string]any{
		"trunk_idx": chosen.Index,
		"alias":     alias,
		"if_name":   ifName,
	}, nil); err != nil {
		p.mu.Lock()
		chosen.InUse = false
		chosen.NodeAlias = ""
		chosen.IfName = ""
		p.mu.Unlock()
		return -1, "", err
	}
	return chosen.Index, chosen.PortID, nil
}

func (p *Pod) ReleaseExternalTrunk(ctx context.Context, trunkIdx int) error {
	if trunkIdx < 0 || trunkIdx >= len(p.trunks) {
		return nil
	}
	_ = p.doJSON(ctx, "DELETE", fmt.Sprintf("/ext-bridge/%d", trunkIdx), nil, nil)
	p.mu.Lock()
	p.trunks[trunkIdx].InUse = false
	p.trunks[trunkIdx].NodeAlias = ""
	p.trunks[trunkIdx].IfName = ""
	p.mu.Unlock()
	return nil
}

// DialConsole opens a raw TCP console stream to an in-Pod container's time_client PTY.
func (p *Pod) DialConsole(alias string) (net.Conn, error) {
	conn, err := net.DialTimeout("tcp", fmt.Sprintf("127.0.0.1:%d", p.AgentPort), 2*time.Second)
	if err != nil {
		return nil, err
	}
	if _, err := conn.Write([]byte("CONSOLE " + alias + "\n")); err != nil {
		_ = conn.Close()
		return nil, err
	}
	return conn, nil
}

// Stats returns cached (1s TTL) container RSS MB and in-Pod link counters.
func (p *Pod) Stats() *PodStats {
	p.statsCacheMu.RLock()
	if p.statsCache != nil && time.Since(p.statsAt) < 1500*time.Millisecond {
		cp := p.statsCache
		p.statsCacheMu.RUnlock()
		return cp
	}
	p.statsCacheMu.RUnlock()

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	var st PodStats
	if err := p.doJSON(ctx, "GET", "/stats", nil, &st); err != nil {
		return nil
	}
	p.statsCacheMu.Lock()
	p.statsCache = &st
	p.statsAt = time.Now()
	p.statsCacheMu.Unlock()
	return &st
}

func (p *Pod) NodeRSSMB(alias string) int64 {
	if st := p.Stats(); st != nil {
		return st.NodesRSSMB[alias]
	}
	return 0
}

func (p *Pod) LinkStats(linkID string) dataplane.LinkStats {
	if st := p.Stats(); st != nil {
		if ls, ok := st.LinkStats[linkID]; ok {
			return dataplane.LinkStats{
				AToBPkts:  ls.Packets,
				AToBBytes: ls.Bytes,
			}
		}
	}
	return dataplane.LinkStats{}
}

func (p *Pod) Pause() error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if !p.running || p.paused || p.qmp == nil {
		return nil
	}
	if err := p.qmp.Stop(); err != nil {
		return err
	}
	p.paused = true
	return nil
}

func (p *Pod) Resume() error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if !p.running || !p.paused || p.qmp == nil {
		return nil
	}
	if err := p.qmp.Cont(); err != nil {
		return err
	}
	p.paused = false
	return nil
}

func (p *Pod) State() string {
	p.mu.Lock()
	defer p.mu.Unlock()
	if !p.running {
		return "stopped"
	}
	if p.paused {
		return "paused"
	}
	return "running"
}

// HostRSSMB reads the actual physical host memory footprint of the entire Pod VM.
func (p *Pod) HostRSSMB() int64 {
	p.mu.Lock()
	var pid int
	if p.running && p.cmd != nil && p.cmd.Process != nil {
		pid = p.cmd.Process.Pid
	}
	p.mu.Unlock()
	if pid <= 0 {
		return 0
	}
	f, err := os.Open(fmt.Sprintf("/proc/%d/status", pid))
	if err != nil {
		return 0
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := sc.Text()
		if strings.HasPrefix(line, "VmRSS:") {
			fields := strings.Fields(line)
			if len(fields) >= 2 {
				kb, err := strconv.ParseInt(fields[1], 10, 64)
				if err == nil {
					return kb / 1024
				}
			}
		}
	}
	return 0
}

// Stop cleanly terminates the Pod VM, unregisters its external trunk ports, and cleans its workspace.
func (p *Pod) Stop() error {
	p.mu.Lock()
	qmp := p.qmp
	cmd := p.cmd
	p.qmp = nil
	p.cmd = nil
	p.running = false
	p.paused = false
	trunks := p.trunks
	p.mu.Unlock()

	if qmp != nil {
		_ = qmp.Quit()
		_ = qmp.Close()
	}
	if cmd != nil && cmd.Process != nil {
		done := make(chan struct{})
		go func() {
			_ = cmd.Wait()
			close(done)
		}()
		select {
		case <-done:
		case <-time.After(3 * time.Second):
			_ = cmd.Process.Kill()
			<-done
		}
	}
	for _, t := range trunks {
		p.panel.UnregisterPort(t.PortID)
	}
	_ = os.RemoveAll(p.WorkDir)
	return nil
}
