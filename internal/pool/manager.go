package pool

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"netsim/internal/console"
	"netsim/internal/dataplane"
	"netsim/internal/runtime/qemu"
	"netsim/internal/template"
)

// GoldenMeta records metadata for a baked per-slot Golden Booted Snapshot.
type GoldenMeta struct {
	TemplateID string    `json:"template_id"`
	SlotIdx    uint8     `json:"slot_idx"`
	BakedAt    time.Time `json:"baked_at"`
	BootSecs   float64   `json:"boot_secs"`
	Prompt     string    `json:"prompt"`
	NICCount   int       `json:"nic_count"`
	HWVersion  int       `json:"hw_version"` // 0 = legacy, 1 = virtio-balloon(free-page-reporting) + low-latency virtio(tx=bh,gso=off)
}

// AcquireOptions configures optional per-node hardware & resource overrides.
type AcquireOptions struct {
	Ethernet    int    // Custom port count override (0 = template default)
	CPU         int    // Custom vCPU override (0 = template default)
	RAM         int    // Custom RAM MB override (0 = template default)
	CPULimitPct int    // Rootless cgroup v2 CPUQuota % (e.g. 50 = 0.5 core cap)
	CPUPin      string // Optional taskset CPU list (e.g. "0-1")
	UUID          string             // Optional custom SMBIOS UUID override (e.g. F5 BIG-IP BAM license)
	FirstMAC      string             // Optional custom first NIC MAC (subsequent NICs increment +1, +2, ...)
	NICModel      string             // Optional NIC model override (e.g. "virtio-net-pci")
	VhostTaps     map[string]string  // Optional interface -> host TAP name for kernel vhost-net zero-copy
	OOBSSHPort    int
	PortForwards  []qemu.PortForward
	VNCPort       int
	ReuseOverlays bool
	FastBoot      bool
}

// WarmNode is a pre-booted, QMP-paused (0% CPU) QEMU VM sitting in the Warm Pool
// ready for sub-second claim and hot-wiring.
type WarmNode struct {
	ID         string
	Template   *template.Template
	SlotIdx    uint8
	VM         *qemu.Instance
	Hub        *console.Hub
	PortIDs    []string
	CreatedAt  time.Time
}

// Manager coordinates Golden Snapshot baking, fast mapped-ram restoration,
// and the Frozen Warm Pool (QMP-stopped 0% CPU instances).
type Manager struct {
	mu           sync.Mutex
	dataDir      string
	panel        *dataplane.PatchPanel
	templates    *template.Registry
	warmPool     map[string][]*WarmNode // templateID -> list of paused warm nodes
	poolTargets  map[string]int         // templateID -> desired warm pool size
	baking       map[string]bool        // "tpl:slot" -> in-progress guard
	replenishing map[string]bool        // templateID -> in-progress replenish guard
}

func NewManager(dataDir string, panel *dataplane.PatchPanel, templates *template.Registry) *Manager {
	return &Manager{
		dataDir:      dataDir,
		panel:        panel,
		templates:    templates,
		warmPool:     make(map[string][]*WarmNode),
		poolTargets:  make(map[string]int),
		baking:       make(map[string]bool),
		replenishing: make(map[string]bool),
	}
}

// GoldenSlotDir returns the directory holding the golden snapshot for (templateID, slotIdx).
func (m *Manager) GoldenSlotDir(templateID string, slotIdx uint8) string {
	return filepath.Join(m.dataDir, "golden", templateID, fmt.Sprintf("slot_%02d", slotIdx))
}

// HasGoldenSnapshot returns true if a baked snapshot exists for (templateID, slotIdx).
func (m *Manager) HasGoldenSnapshot(templateID string, slotIdx uint8) bool {
	dir := m.GoldenSlotDir(templateID, slotIdx)
	_, err1 := os.Stat(filepath.Join(dir, "vmstate"))
	_, err2 := os.Stat(filepath.Join(dir, "meta.json"))
	return err1 == nil && err2 == nil
}

func (m *Manager) loadGoldenMeta(templateID string, slotIdx uint8) *GoldenMeta {
	raw, err := os.ReadFile(filepath.Join(m.GoldenSlotDir(templateID, slotIdx), "meta.json"))
	if err != nil {
		return nil
	}
	var meta GoldenMeta
	if json.Unmarshal(raw, &meta) != nil {
		return nil
	}
	return &meta
}

// ListGoldenSlots returns all baked slot indices for a template.
func (m *Manager) ListGoldenSlots(templateID string) []GoldenMeta {
	base := filepath.Join(m.dataDir, "golden", templateID)
	entries, err := os.ReadDir(base)
	if err != nil {
		return nil
	}
	var res []GoldenMeta
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		raw, err := os.ReadFile(filepath.Join(base, e.Name(), "meta.json"))
		if err != nil {
			continue
		}
		var meta GoldenMeta
		if json.Unmarshal(raw, &meta) == nil {
			res = append(res, meta)
		}
	}
	return res
}

// BakeSlot cold-boots a template with deterministic SlotIdx MACs, waits until
// the router CLI is fully ready (and paging disabled), and saves a mapped-ram
// Golden Booted Snapshot so future launches take ~0.5–1.5s instead of minutes.
func (m *Manager) BakeSlot(ctx context.Context, templateID string, slotIdx uint8, bootTimeout time.Duration) (*GoldenMeta, error) {
	tpl, ok := m.templates.Get(templateID)
	if !ok {
		return nil, fmt.Errorf("template %q not found", templateID)
	}
	if tpl.Type != "qemu" || !tpl.Ready {
		return nil, fmt.Errorf("template %q is not a ready QEMU template", tpl.ID)
	}

	key := fmt.Sprintf("%s:%d", tpl.ID, slotIdx)
	m.mu.Lock()
	if m.baking[key] {
		m.mu.Unlock()
		return nil, fmt.Errorf("bake already in progress for %s", key)
	}
	m.baking[key] = true
	m.mu.Unlock()
	defer func() {
		m.mu.Lock()
		delete(m.baking, key)
		m.mu.Unlock()
	}()

	t0 := time.Now()
	workDir := filepath.Join(m.dataDir, "tmp_bake", fmt.Sprintf("%s_slot%02d_%d", tpl.ID, slotIdx, time.Now().UnixNano()))
	defer os.RemoveAll(workDir)

	nodeID := fmt.Sprintf("bake-%s-%02d", tpl.ID, slotIdx)
	nics, portIDs, err := m.allocateNICs(nodeID, tpl, slotIdx, 0, "", nil, workDir)
	if err != nil {
		return nil, err
	}
	defer m.releasePorts(portIDs)

	useBalloon := supportsBalloon(tpl)
	vm, err := qemu.NewInstance(qemu.InstanceConfig{
		ID:               nodeID,
		Name:             nodeID,
		WorkDir:          workDir,
		Template:         tpl,
		SlotIdx:          slotIdx,
		NICs:             nics,
		EnableBalloon:    useBalloon,
		LowLatencyVirtio: true,
	})
	if err != nil {
		return nil, err
	}
	defer vm.Stop()

	if err := vm.Start(ctx, "", false); err != nil {
		return nil, fmt.Errorf("cold boot %s: %w", tpl.ID, err)
	}

	hub, err := console.NewHub(vm.SerialSock())
	if err != nil {
		return nil, err
	}
	defer hub.Close()

	profile := console.ProfileForVendor(tpl.Vendor)
	if bootTimeout <= 0 {
		bootTimeout = 240 * time.Second
	}
	prompt, err := hub.WaitReady(ctx, profile, bootTimeout)
	if err != nil {
		return nil, fmt.Errorf("wait ready during bake: %w", err)
	}

	// For modular VRPv8 devices (e.g. NE8000X-M14, S6730H, CE), the console appears
	// before linecards (e.g. GE0/7/0) finish registering and before config commit is unblocked.
	// Wait until linecard interfaces are online and a no-op commit succeeds before freezing!
	if tpl.Vendor == "huawei_vrp8" {
		ifNames := tpl.InterfaceNames()
		expectPort := ""
		if len(ifNames) > 0 {
			expectPort = ifNames[0]
		}
		log.Printf("[pool] waiting for %s VRPv8 linecards (%s) and config engine ready...", tpl.ID, expectPort)
		readyDeadline := time.Now().Add(180 * time.Second)
		for time.Now().Before(readyDeadline) {
			res, err := hub.ExecCommands(ctx, profile, []string{"display ip interface brief"}, 10*time.Second)
			hasPort := false
			if err == nil && len(res) > 0 {
				out := res[0].Output
				if expectPort == "" || containsInterface(out, expectPort) {
					hasPort = true
				}
			}
			if hasPort {
				// Also confirm config commit engine is no longer "busy in building system configurations"
				cres, cerr := hub.PushConfig(ctx, profile, []string{}, true, 15*time.Second)
				busy := cerr != nil
				for _, r := range cres {
					if r.HasError {
						busy = true
					}
				}
				if !busy {
					log.Printf("[pool] %s VRPv8 linecards & commit engine READY!", tpl.ID)
					break
				}
			}
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-time.After(5 * time.Second):
			}
		}
	}

	// Give the guest OS 1s to settle post-boot background tasks before freezing
	time.Sleep(1 * time.Second)

	dstDir := m.GoldenSlotDir(tpl.ID, slotIdx)
	_ = os.RemoveAll(dstDir)
	if err := vm.SaveSnapshot(ctx, dstDir); err != nil {
		return nil, fmt.Errorf("save golden snapshot: %w", err)
	}

	meta := &GoldenMeta{
		TemplateID: tpl.ID,
		SlotIdx:    slotIdx,
		BakedAt:    time.Now(),
		BootSecs:   time.Since(t0).Seconds(),
		Prompt:     prompt,
		NICCount:   len(nics),
		HWVersion:  1,
	}
	raw, _ := json.MarshalIndent(meta, "", "  ")
	if err := os.WriteFile(filepath.Join(dstDir, "meta.json"), raw, 0644); err != nil {
		return nil, err
	}
	log.Printf("[pool] baked golden snapshot %s slot=%02d in %.1fs (prompt=%q)", tpl.ID, slotIdx, meta.BootSecs, prompt)
	return meta, nil
}

// SetWarmTarget configures how many paused (0% CPU) instances to keep warm for templateID
// and triggers background replenishment.
func (m *Manager) SetWarmTarget(templateID string, count int) error {
	tpl, ok := m.templates.Get(templateID)
	if !ok {
		return fmt.Errorf("template %q not found", templateID)
	}
	if count < 0 {
		count = 0
	}
	m.mu.Lock()
	m.poolTargets[tpl.ID] = count
	m.mu.Unlock()

	go m.replenish(tpl.ID)
	return nil
}

// PoolStatus returns a summary of warm pool readiness and baked golden slots per template.
func (m *Manager) PoolStatus() map[string]any {
	m.mu.Lock()
	defer m.mu.Unlock()

	out := make(map[string]any)
	for _, tpl := range m.templates.List() {
		if tpl.Type != "qemu" {
			continue
		}
		warm := m.warmPool[tpl.ID]
		slots := make([]int, 0, len(warm))
		for _, w := range warm {
			slots = append(slots, int(w.SlotIdx))
		}
		out[tpl.ID] = map[string]any{
			"ready_image":   tpl.Ready,
			"warm_target":   m.poolTargets[tpl.ID],
			"warm_count":    len(warm),
			"warm_slots":    slots,
			"golden_slots":  m.ListGoldenSlots(tpl.ID),
		}
	}
	return out
}

func (m *Manager) claimWarm(templateID string, slotIdx uint8) *WarmNode {
	m.mu.Lock()
	defer m.mu.Unlock()
	list := m.warmPool[templateID]
	for i, w := range list {
		if w.SlotIdx == slotIdx {
			m.warmPool[templateID] = append(list[:i], list[i+1:]...)
			return w
		}
	}
	return nil
}

// Acquire returns a ready QEMU instance + ConsoleHub for (templateID, slotIdx).
// Strategy:
//  1. If no custom hardware overrides (ports/cpu/ram/cpulimit/cpupin), claim from Frozen Warm Pool (<5ms QMP cont!)
//  2. Else if no PCI/RAM overrides and Golden Snapshot exists for slotIdx, restore via mapped-ram (~0.5–1.5s!) with requested CPULimitPct/CPUPin!
//  3. Else cold-boot with exact custom ports/CPU/RAM + Balloon + Low-Latency Virtio + Unix DGRAM!
func (m *Manager) Acquire(ctx context.Context, nodeID, nodeName, templateID string, slotIdx uint8, workDir string, opt AcquireOptions) (*WarmNode, string, error) {
	tpl, ok := m.templates.Get(templateID)
	if !ok {
		return nil, "", fmt.Errorf("template %q not found", templateID)
	}

	if opt.Ethernet > 0 && opt.Ethernet != tpl.Ethernet && tpl.FixedNICCount() {
		return nil, "", fmt.Errorf("template %q requires exact fixed chassis NIC count %d (cannot override to %d)", tpl.ID, tpl.Ethernet, opt.Ethernet)
	}

	hasHWOverride := (opt.Ethernet > 0 && opt.Ethernet != tpl.Ethernet) ||
		(opt.CPU > 0 && opt.CPU != tpl.CPU) ||
		(opt.RAM > 0 && opt.RAM != tpl.RAM) ||
		opt.UUID != "" || opt.FirstMAC != "" || opt.NICModel != "" || len(opt.VhostTaps) > 0 ||
		opt.VNCPort > 0 || len(opt.PortForwards) > 0 || opt.ReuseOverlays
	hasProcOverride := opt.CPULimitPct > 0 || opt.CPUPin != "" || opt.OOBSSHPort > 0

	// 1. Try Frozen Warm Pool first (when no custom hardware/process overrides)
	if opt.FastBoot && !hasHWOverride && !hasProcOverride {
		if w := m.claimWarm(tpl.ID, slotIdx); w != nil {
			if err := w.VM.Resume(); err == nil {
				go m.replenish(tpl.ID)
				return w, "warm_pool", nil
			}
			_ = w.VM.Stop()
			_ = w.Hub.Close()
			m.releasePorts(w.PortIDs)
		}
	}

	// 2. Try Golden Snapshot restore for this slotIdx (supports CPULimitPct & CPUPin!)
	if opt.FastBoot && !hasHWOverride && opt.OOBSSHPort == 0 && m.HasGoldenSnapshot(tpl.ID, slotIdx) {
		goldenDir := m.GoldenSlotDir(tpl.ID, slotIdx)
		meta := m.loadGoldenMeta(tpl.ID, slotIdx)
		hwVer := 0
		if meta != nil {
			hwVer = meta.HWVersion
		}
		wn, err := m.spawnFromGolden(ctx, nodeID, nodeName, tpl, slotIdx, workDir, goldenDir, hwVer, opt.CPULimitPct, opt.CPUPin, false)
		if err == nil {
			return wn, "golden_snapshot", nil
		}
		log.Printf("[pool] golden restore failed for %s slot=%02d, falling back to cold boot: %v", tpl.ID, slotIdx, err)
	}

	// 3. Cold boot (with custom ports/CPU/RAM/UUID/FirstMAC + Balloon + Low-Latency Virtio)
	nics, portIDs, err := m.allocateNICs(nodeID, tpl, slotIdx, opt.Ethernet, opt.FirstMAC, opt.VhostTaps, workDir)
	if err != nil {
		return nil, "", err
	}
	vm, err := qemu.NewInstance(qemu.InstanceConfig{
		ID:               nodeID,
		Name:             nodeName,
		WorkDir:          workDir,
		Template:         tpl,
		SlotIdx:          slotIdx,
		NICs:             nics,
		CPUOverride:      opt.CPU,
		RAMOverride:      opt.RAM,
		NICModelOverride: opt.NICModel,
		CPULimitPct:      opt.CPULimitPct,
		CPUPin:           opt.CPUPin,
		UUID:             opt.UUID,
		EnableBalloon:    supportsBalloon(tpl),
		LowLatencyVirtio: true,
		OOBSSHPort:       opt.OOBSSHPort,
		PortForwards:     opt.PortForwards,
		VNCPort:          opt.VNCPort,
		ReuseOverlays:    opt.ReuseOverlays,
	})
	if err != nil {
		m.releasePorts(portIDs)
		return nil, "", err
	}
	if err := vm.Start(ctx, "", false); err != nil {
		m.releasePorts(portIDs)
		return nil, "", err
	}
	hub, err := console.NewHub(vm.SerialSock())
	if err != nil {
		_ = vm.Stop()
		m.releasePorts(portIDs)
		return nil, "", err
	}
	return &WarmNode{
		ID:        nodeID,
		Template:  tpl,
		SlotIdx:   slotIdx,
		VM:        vm,
		Hub:       hub,
		PortIDs:   portIDs,
		CreatedAt: time.Now(),
	}, "cold_boot", nil
}

func (m *Manager) spawnFromGolden(ctx context.Context, nodeID, nodeName string, tpl *template.Template, slotIdx uint8, workDir, goldenDir string, hwVer, cpuLimitPct int, cpuPin string, startPaused bool) (*WarmNode, error) {
	nics, portIDs, err := m.allocateNICs(nodeID, tpl, slotIdx, 0, "", nil, workDir)
	if err != nil {
		return nil, err
	}
	vm, err := qemu.NewInstance(qemu.InstanceConfig{
		ID:               nodeID,
		Name:             nodeName,
		WorkDir:          workDir,
		Template:         tpl,
		SlotIdx:          slotIdx,
		NICs:             nics,
		CPULimitPct:      cpuLimitPct,
		CPUPin:           cpuPin,
		EnableBalloon:    hwVer >= 1 && supportsBalloon(tpl),
		LowLatencyVirtio: hwVer >= 1,
		BackingDir:       goldenDir,
	})
	if err != nil {
		m.releasePorts(portIDs)
		return nil, err
	}
	if err := vm.Start(ctx, filepath.Join(goldenDir, "vmstate"), startPaused); err != nil {
		m.releasePorts(portIDs)
		return nil, err
	}
	hub, err := console.NewHub(vm.SerialSock())
	if err != nil {
		_ = vm.Stop()
		m.releasePorts(portIDs)
		return nil, err
	}
	return &WarmNode{
		ID:        nodeID,
		Template:  tpl,
		SlotIdx:   slotIdx,
		VM:        vm,
		Hub:       hub,
		PortIDs:   portIDs,
		CreatedAt: time.Now(),
	}, nil
}

func (m *Manager) replenish(templateID string) {
	tpl, ok := m.templates.Get(templateID)
	if !ok {
		return
	}
	m.mu.Lock()
	if m.replenishing[tpl.ID] {
		m.mu.Unlock()
		return
	}
	m.replenishing[tpl.ID] = true
	target := m.poolTargets[tpl.ID]
	current := len(m.warmPool[tpl.ID])
	usedSlots := make(map[uint8]bool)
	for _, w := range m.warmPool[tpl.ID] {
		usedSlots[w.SlotIdx] = true
	}
	m.mu.Unlock()

	defer func() {
		m.mu.Lock()
		delete(m.replenishing, tpl.ID)
		m.mu.Unlock()
	}()

	for slot := uint8(0); current < target && slot < 32; slot++ {
		if usedSlots[slot] || !m.HasGoldenSnapshot(tpl.ID, slot) {
			continue
		}
		nodeID := fmt.Sprintf("warm-%s-s%02d-%d", tpl.ID, slot, time.Now().UnixNano())
		workDir := filepath.Join(m.dataDir, "warm", nodeID)
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		meta := m.loadGoldenMeta(tpl.ID, slot)
		hwVer := 0
		if meta != nil {
			hwVer = meta.HWVersion
		}
		wn, err := m.spawnFromGolden(ctx, nodeID, nodeID, tpl, slot, workDir, m.GoldenSlotDir(tpl.ID, slot), hwVer, 0, "", true)
		cancel()
		if err != nil {
			log.Printf("[pool] warm replenish %s slot=%02d failed: %v", tpl.ID, slot, err)
			continue
		}
		m.mu.Lock()
		m.warmPool[tpl.ID] = append(m.warmPool[tpl.ID], wn)
		current = len(m.warmPool[tpl.ID])
		m.mu.Unlock()
		log.Printf("[pool] warmed & paused %s slot=%02d (0%% CPU)", tpl.ID, slot)
	}
}

func supportsBalloon(tpl *template.Template) bool {
	// Modern Linux-based appliances (Huawei NE8000/CE/S6700/AC/AP, VyOS, Linux, Arista vEOS)
	// support virtio-balloon-pci free-page-reporting to return unused RAM back to host OS.
	return tpl.QemuNIC == "virtio-net-pci" || tpl.Vendor == "huawei_vrp8" || tpl.Vendor == "vyos" || tpl.Vendor == "linux"
}

func macWithOffset(baseMAC string, offset int) string {
	hw, err := net.ParseMAC(strings.TrimSpace(baseMAC))
	if err != nil || len(hw) != 6 {
		return ""
	}
	var v uint64
	for _, b := range hw {
		v = (v << 8) | uint64(b)
	}
	v += uint64(offset)
	return fmt.Sprintf("%02x:%02x:%02x:%02x:%02x:%02x",
		(v>>40)&0xff, (v>>32)&0xff, (v>>24)&0xff, (v>>16)&0xff, (v>>8)&0xff, v&0xff)
}

func (m *Manager) allocateNICs(nodeID string, tpl *template.Template, slotIdx uint8, ethOverride int, firstMAC string, vhostTaps map[string]string, workDir string) ([]qemu.NICBinding, []string, error) {
	ifNames := tpl.InterfaceNamesForCount(ethOverride)
	nics := make([]qemu.NICBinding, 0, len(ifNames))
	portIDs := make([]string, 0, len(ifNames))

	for i, name := range ifNames {
		portID := fmt.Sprintf("%s:%d", nodeID, i)
		mac := template.DeterministicMAC(tpl.TemplateIdx, slotIdx, uint8(i))
		if firstMAC != "" {
			if mOff := macWithOffset(firstMAC, i); mOff != "" {
				mac = mOff
			}
		}
		if tap := vhostTaps[name]; tap != "" {
			nics = append(nics, qemu.NICBinding{
				Index:    i,
				Name:     name,
				MAC:      mac,
				PortID:   portID,
				VhostTap: tap,
			})
			continue
		}
		udpPort, panelPort, qemuPort, err := dataplane.NewQemuUDPPort(portID)
		if err != nil {
			m.releasePorts(portIDs)
			return nil, nil, err
		}
		if err := m.panel.RegisterPort(udpPort); err != nil {
			_ = udpPort.Close()
			m.releasePorts(portIDs)
			return nil, nil, err
		}
		portIDs = append(portIDs, portID)
		nics = append(nics, qemu.NICBinding{
			Index:     i,
			Name:      name,
			MAC:       mac,
			PortID:    portID,
			PanelPort: panelPort,
			QemuPort:  qemuPort,
		})
	}
	return nics, portIDs, nil
}

func (m *Manager) releasePorts(portIDs []string) {
	for _, pid := range portIDs {
		m.panel.UnregisterPort(pid)
	}
}

func containsInterface(output, shortName string) bool {
	if strings.Contains(output, shortName) {
		return true
	}
	// Expand GE0/7/0 -> GigabitEthernet0/7/0
	if strings.HasPrefix(shortName, "GE") {
		if strings.Contains(output, "GigabitEthernet"+shortName[2:]) {
			return true
		}
	}
	return false
}

// Shutdown stops all warm-pooled VMs cleanly.
func (m *Manager) Shutdown() {
	m.mu.Lock()
	defer m.mu.Unlock()
	for tplID, list := range m.warmPool {
		for _, w := range list {
			_ = w.VM.Stop()
			_ = w.Hub.Close()
			m.releasePorts(w.PortIDs)
			_ = os.RemoveAll(w.VM.WorkDir())
		}
		delete(m.warmPool, tplID)
	}
}
