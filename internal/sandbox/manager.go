package sandbox

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"netsim/internal/console"
	"netsim/internal/dataplane"
	"netsim/internal/pool"
	"netsim/internal/runtime/container"
	"netsim/internal/runtime/ensppod"
	"netsim/internal/runtime/qemu"
	"netsim/internal/template"
)

// AccessInfo exposes direct connection details for Telnet / SSH / WebSocket clients.
type AccessInfo struct {
	Telnet    string            `json:"telnet,omitempty" xml:"telnet,attr,omitempty"`
	SSH       string            `json:"ssh,omitempty" xml:"ssh,attr,omitempty"`
	VNC       string            `json:"vnc,omitempty" xml:"vnc,attr,omitempty"`
	WSConsole string            `json:"ws_console,omitempty" xml:"ws_console,attr,omitempty"`
	Forwards  []PortForwardView `json:"forwards,omitempty" xml:"-"`
	ExecMode  string            `json:"exec_mode" xml:"exec_mode,attr"` // "console", "ssh+console", "docker_exec", "external"
}

// InterfaceView is the real-time state of a single node interface.
type InterfaceView struct {
	Index   int    `json:"index" xml:"index,attr"`
	Name    string `json:"name" xml:"name,attr"`
	MAC     string `json:"mac,omitempty" xml:"mac,attr,omitempty"`
	PortID  string `json:"port_id" xml:"port_id,attr"`
	Carrier string `json:"carrier" xml:"carrier,attr"` // "up" or "down"
	LinkID  string `json:"link_id,omitempty" xml:"link_id,attr,omitempty"`
}

// NodeView is the structured topology representation of a node (router/switch/container/external).
type NodeView struct {
	ID         string            `json:"id" xml:"id,attr"`
	Name       string            `json:"name" xml:"name,attr"`
	Template   string            `json:"template" xml:"template,attr"`
	Driver     string            `json:"driver" xml:"driver,attr"` // "qemu", "container", "remote_udp", "tap_bridge"
	Worker     string            `json:"worker" xml:"worker,attr"` // "local" or remote worker name (e.g. "worker1")
	Vendor     string            `json:"vendor" xml:"vendor,attr"`
	SlotIdx    uint8             `json:"slot_idx" xml:"slot_idx,attr"`
	BootSource string            `json:"boot_source,omitempty" xml:"boot_source,attr,omitempty"` // warm_pool, golden_snapshot, cold_boot, container
	State      string            `json:"state" xml:"state,attr"`
	RSSMB      int64             `json:"rss_mb,omitempty" xml:"rss_mb,attr,omitempty"`
	Access     AccessInfo        `json:"access" xml:"access"`
	UI         *NodeUI           `json:"ui,omitempty" xml:"ui,omitempty"`
	Meta       map[string]string `json:"meta,omitempty" xml:"-"`
	Interfaces []InterfaceView   `json:"interfaces" xml:"interfaces>interface"`
}

// LinkEndpointRef identifies one side of a virtual link.
type LinkEndpointRef struct {
	NodeID    string `json:"node_id" xml:"node_id,attr"`
	Interface string `json:"interface" xml:"interface,attr"`
	PortID    string `json:"port_id,omitempty" xml:"port_id,attr,omitempty"`
}

// LinkView is the structured topology representation of a virtual link or bridge.
type LinkView struct {
	ID         string                     `json:"id" xml:"id,attr"`
	Type       string                     `json:"type" xml:"type,attr"` // "p2p" or "bridge"
	State      string                     `json:"state" xml:"state,attr"`
	Endpoints  []LinkEndpointRef          `json:"endpoints" xml:"endpoints>endpoint"`
	Impairment dataplane.ImpairmentConfig `json:"impairment" xml:"impairment"`
	Stats      dataplane.LinkStats        `json:"stats" xml:"stats"`
}

// TopologySnapshot is the complete SSOT topology document for JSON / XML export.
type TopologySnapshot struct {
	SandboxID   string       `json:"sandbox_id" xml:"sandbox_id,attr"`
	Name        string       `json:"name" xml:"name,attr"`
	Description string       `json:"description,omitempty" xml:"description,attr,omitempty"`
	Revision    uint64       `json:"revision" xml:"revision,attr"`
	Timestamp   time.Time    `json:"timestamp" xml:"timestamp,attr"`
	State       string       `json:"state" xml:"state,attr"`
	Checkpoints []string     `json:"checkpoints,omitempty" xml:"checkpoints>checkpoint,omitempty"`
	Annotations []Annotation `json:"annotations,omitempty" xml:"annotations>annotation,omitempty"`
	Nodes       []NodeView   `json:"nodes" xml:"nodes>node"`
	Links       []LinkView   `json:"links" xml:"links>link"`
}

// NodeSpec defines a node to add to a sandbox.
type NodeSpec struct {
	ID          string `json:"id,omitempty"`
	Name        string `json:"name"`
	Template    string `json:"template"`
	Driver      string `json:"driver,omitempty"`        // "auto" (default), "ensp-pod" (elastic shared Pod for eNSP Pro), or "qemu" (standalone VM)
	PICSlot     int    `json:"pic_slot,omitempty"`      // Optional NE8000 PIC subcard slot (1-9; default 5 -> native GE0/5/0..9 matching real HCIE rack; 7 -> GE0/7/0..9)
	Worker      string `json:"worker,omitempty"`        // "auto" (default), "local", or remote worker name (e.g. "worker1")
	Ethernet    int    `json:"ethernet,omitempty"`      // Optional custom port count override (e.g. 12 for AR2200, 8 for alpine-host)
	CPU         int    `json:"cpu,omitempty"`           // Optional vCPU count override
	RAM         int    `json:"ram,omitempty"`           // Optional RAM MB override
	CPULimitPct int    `json:"cpu_limit_pct,omitempty"` // Optional rootless cgroup v2 CPUQuota % (e.g. 50 = 0.5 core cap for NE8000)
	CPUPin      string `json:"cpu_pin,omitempty"`       // Optional taskset CPU list (e.g. "0-1") for low-jitter BFD
	UUID        string `json:"uuid,omitempty"`          // Optional custom SMBIOS UUID (e.g. F5 BIG-IP BAM license)
	FirstMAC    string `json:"first_mac,omitempty"`     // Optional custom first NIC MAC (subsequent NICs increment +1, +2, ...)
	SlotIdx     *uint8            `json:"slot_idx,omitempty"`
	NICModel    string            `json:"nic_model,omitempty"`  // Optional QEMU NIC model override (e.g. "virtio-net-pci")
	VhostTaps   map[string]string `json:"vhost_taps,omitempty"` // Optional interface -> pre-created TAP name for kernel vhost-net fast path
	FastBoot    *bool  `json:"fast_boot,omitempty"`     // default true (uses Golden Snapshot or Golden Pod Snapshot when available)
	PodSnapshot string `json:"pod_snapshot,omitempty"`  // Optional exact ensp-pod snapshot name (e.g. "huaweine8000-n4-slot5")
	WaitReady   bool   `json:"wait_ready,omitempty"`    // wait until CLI prompt ready
	OOBSSHPort    int               `json:"oob_ssh_port,omitempty"`
	PortForwards  []PortForwardSpec `json:"port_forwards,omitempty"`  // Optional host->guest TCP/UDP forwards on OOB SLIRP NIC (e.g. WebUI 443/8443/80)
	VNC           bool              `json:"vnc,omitempty"`            // Enable QEMU VNC display (auto-allocates free port >=5901, keeps serial Telnet active)
	VNCPort       int               `json:"vnc_port,omitempty"`       // Optional explicit VNC TCP port (>=5900; implies VNC=true)
	ReuseOverlays bool              `json:"reuse_overlays,omitempty"` // Internal/restart: reuse preserved qcow2 overlay disks in WorkDir
	WorkDir       string            `json:"work_dir,omitempty"`       // Internal/persisted: actual QEMU/node workDir (tracks warm-pool claimed dirs)
	StartupConfig string            `json:"startup_config,omitempty"` // Optional startup config file/reference recorded in *.lab.json
	UI            *NodeUI           `json:"ui,omitempty"`             // Optional normalized 0..1000 canvas coordinates & icon
	SSHAddr       string            `json:"ssh_addr,omitempty"`
	SSHUser       string            `json:"ssh_user,omitempty"`
	SSHPass       string            `json:"ssh_pass,omitempty"`
}

// ExternalSpec defines a host bridge (tap_bridge), cross-host tunnel (remote_udp), or rootless Internet gateway (nat_cloud).
type ExternalSpec struct {
	ID         string            `json:"id,omitempty"`
	Name       string            `json:"name"`
	Kind       string            `json:"kind"` // "remote_udp", "tap_bridge", or "nat_cloud"
	ListenAddr string            `json:"listen_addr,omitempty"` // for remote_udp (e.g. "0.0.0.0:50001")
	PeerAddr   string            `json:"peer_addr,omitempty"`   // for remote_udp (e.g. "10.0.0.20:50001")
	TapName    string            `json:"tap_name,omitempty"`    // for tap_bridge (e.g. "ns_tap0")
	BridgeName string            `json:"bridge_name,omitempty"` // for tap_bridge (e.g. "br0" / "pnet0")
	CIDR       string            `json:"cidr,omitempty"`        // for nat_cloud (default "10.0.2.0/24")
	MTU        int               `json:"mtu,omitempty"`         // for nat_cloud (default 1500)
	Forwards   []PortForwardSpec `json:"forwards,omitempty"`    // for nat_cloud: initial host->guest TCP/UDP port forwards
	UI         *NodeUI           `json:"ui,omitempty"`          // Optional normalized 0..1000 canvas coordinates & icon
}

// LinkSpec defines a P2P wire or multi-port bridge to create live.
type LinkSpec struct {
	ID         string                     `json:"id,omitempty"`
	Type       string                     `json:"type,omitempty"` // "p2p" (default) or "bridge"
	Endpoints  []LinkEndpointRef          `json:"endpoints"`
	Impairment dataplane.ImpairmentConfig `json:"impairment,omitempty"`
}

// CreateSandboxSpec configures a new sandbox (optionally with initial nodes & links).
type CreateSandboxSpec struct {
	ID               string         `json:"id,omitempty"`
	Name             string         `json:"name"`
	Description      string         `json:"description,omitempty"`
	AutoPauseIdleSec int            `json:"auto_pause_idle_sec,omitempty"` // >0: auto QMP-stop (0% CPU) after idle seconds; auto-wakes <5ms on any call!
	Annotations      []Annotation   `json:"annotations,omitempty"`
	Nodes            []NodeSpec     `json:"nodes,omitempty"`
	Externals        []ExternalSpec `json:"externals,omitempty"`
	Links            []LinkSpec     `json:"links,omitempty"`
}

type managedNode struct {
	id         string
	name       string
	template   *template.Template
	templateID string
	vendor     string
	driver     string // "qemu", "container", "remote_udp", "tap_bridge"
	worker     string // "local" or remote worker name
	slotIdx    uint8
	bootSource string
	workDir    string

	// Local driver handles
	vm         *qemu.Instance
	hub        *console.Hub
	ctr        *container.Instance
	pod        *ensppod.Pod
	podAlias   string
	extEP      dataplane.Endpoint

	// Remote worker handles (when worker != "local")
	remoteWorker *RemoteWorker
	remoteSbxID  string
	remoteNodeID string
	remoteAccess AccessInfo

	// Optional SSH access config
	sshAddr    string
	sshUser    string
	sshPass    string

	// Interface bindings & visual layout
	ifaces     []InterfaceView
	ui         *NodeUI
	meta       map[string]string

	// Original specs retained for StopSandbox / StartSandbox persistence
	nodeSpec *NodeSpec
	extSpec  *ExternalSpec
}

type podTrunkBinding struct {
	pod      *ensppod.Pod
	trunkIdx int
}

type managedLink struct {
	id         string
	kind       string // "p2p" or "bridge"
	endpoints  []LinkEndpointRef
	impairment dataplane.ImpairmentConfig
	state      string // "up" or "down"

	// Shared ensp-pod native veth bridge or external trunk bindings
	pod          *ensppod.Pod
	podExtTrunks []podTrunkBinding

	// Remote / Cross-host link metadata
	worker          string // "local", remote worker name, or "cross_host"
	remoteWorker    *RemoteWorker
	remoteSbxID     string
	remoteLinkID    string
	crossLocalPort  string // local remote_udp port ID (for cleanup)
	crossRemoteExt  string // remote external node ID (for cleanup)
}

type Sandbox struct {
	mu               sync.RWMutex
	lifecycleMu      sync.Mutex // serializes Start/Stop/Destroy sandbox & node lifecycle transitions
	saveMu           sync.Mutex // serializes snapshot -> temp write -> atomic rename of state.json
	restoring        bool       // true during StartSandbox so midway adds never overwrite persisted state.json
	id               string
	name             string
	description      string
	workDir          string
	state            string
	revision         uint64
	annotations      []Annotation
	nodes            map[string]*managedNode
	links            map[string]*managedLink
	usedSlots        map[string]map[uint8]bool // templateID -> used slots in this sandbox
	checkpoints      map[string]checkpointMeta
	remoteSandboxes  map[string]string // workerName -> remote sandbox ID
	autoPauseIdleSec int
	autoPaused       bool
	lastActive       time.Time
	nextLinkSeq      int
}

type checkpointMeta struct {
	Label     string    `json:"label"`
	CreatedAt time.Time `json:"created_at"`
	Dir       string    `json:"dir"`
	Links     []LinkSpec `json:"links"`
}

// Manager is the top-level orchestrator for all sandboxes (local + remote compute workers).
type Manager struct {
	mu                  sync.RWMutex
	dataDir             string
	nicAgentPath        string
	tunnelIP            string
	defaultIdlePauseSec int
	panel               *dataplane.PatchPanel
	templates           *template.Registry
	pool                *pool.Manager
	enspPods            *ensppod.Manager
	sandboxes           map[string]*Sandbox
	workers             map[string]*RemoteWorker
	stopReaper          chan struct{}
	seq                 atomic.Uint64
}

func NewManager(dataDir, nicAgentPath, tunnelIP string, defaultIdlePauseSec int, panel *dataplane.PatchPanel, templates *template.Registry, poolMgr *pool.Manager) *Manager {
	if tunnelIP == "" {
		tunnelIP = "127.0.0.1"
	}
	mgr := &Manager{
		dataDir:             dataDir,
		nicAgentPath:        nicAgentPath,
		tunnelIP:            tunnelIP,
		defaultIdlePauseSec: defaultIdlePauseSec,
		panel:               panel,
		templates:           templates,
		pool:                poolMgr,
		enspPods:            ensppod.NewManager(dataDir, panel),
		sandboxes:           make(map[string]*Sandbox),
		workers:             make(map[string]*RemoteWorker),
		stopReaper:          make(chan struct{}),
	}
	if templates != nil {
		var acDisk, apDisk string
		if t, ok := templates.Get("huaweiac"); ok && len(t.Disks) > 0 {
			acDisk = t.Disks[0].Path
		}
		if t, ok := templates.Get("huaweiap"); ok && len(t.Disks) > 0 {
			apDisk = t.Disks[0].Path
		}
		if acDisk != "" || apDisk != "" {
			mgr.enspPods.SetWlanDisks(acDisk, apDisk)
		}
	}
	mgr.loadPersistedSandboxes()
	go mgr.idleAutoPauseLoop()
	return mgr
}

func (m *Manager) idleAutoPauseLoop() {
	ticker := time.NewTicker(5 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-m.stopReaper:
			return
		case <-ticker.C:
			m.mu.RLock()
			var toPause []string
			for id, sbx := range m.sandboxes {
				sbx.mu.RLock()
				if sbx.autoPauseIdleSec > 0 && sbx.state == "running" && time.Since(sbx.lastActive) > time.Duration(sbx.autoPauseIdleSec)*time.Second {
					toPause = append(toPause, id)
				}
				sbx.mu.RUnlock()
			}
			m.mu.RUnlock()
			for _, id := range toPause {
				if err := m.PauseSandbox(id); err == nil {
					if sbx, err := m.getSandbox(id); err == nil {
						sbx.mu.Lock()
						sbx.autoPaused = true
						sbx.mu.Unlock()
					}
				}
			}
		}
	}
}

// touchAndWake updates sandbox activity timestamp and transparently wakes (<5ms QMP cont)
// a sandbox that was frozen by idle auto-pause.
func (m *Manager) touchAndWake(sandboxID string) {
	sbx, err := m.getSandbox(sandboxID)
	if err != nil {
		return
	}
	sbx.mu.Lock()
	sbx.lastActive = time.Now()
	wasAutoPaused := sbx.autoPaused && sbx.state == "paused"
	sbx.autoPaused = false
	sbx.mu.Unlock()
	if wasAutoPaused {
		_ = m.ResumeSandbox(sandboxID)
	}
}

func (m *Manager) Templates() *template.Registry { return m.templates }
func (m *Manager) Pool() *pool.Manager           { return m.pool }
func (m *Manager) PatchPanel() *dataplane.PatchPanel { return m.panel }
func (m *Manager) TunnelIP() string              { return m.tunnelIP }

func (m *Manager) newID(prefix string) string {
	n := m.seq.Add(1)
	return fmt.Sprintf("%s-%d-%03d", prefix, time.Now().Unix()%100000, n)
}

// CreateSandbox creates an isolated RL sandbox, optionally spawning initial nodes, externals, and links.
func (m *Manager) CreateSandbox(ctx context.Context, spec CreateSandboxSpec) (*TopologySnapshot, error) {
	id := spec.ID
	if id == "" {
		id = m.newID("sbx")
	}
	name := spec.Name
	if name == "" {
		name = id
	}
	workDir := filepath.Join(m.dataDir, "sandboxes", id)
	if err := os.MkdirAll(workDir, 0755); err != nil {
		return nil, err
	}

	idleSec := spec.AutoPauseIdleSec
	if idleSec == 0 {
		idleSec = m.defaultIdlePauseSec
	}
	sbx := &Sandbox{
		id:               id,
		name:             name,
		description:      spec.Description,
		workDir:          workDir,
		state:            "running",
		revision:         1,
		annotations:      cloneAnnotations(spec.Annotations),
		nodes:            make(map[string]*managedNode),
		links:            make(map[string]*managedLink),
		usedSlots:        make(map[string]map[uint8]bool),
		checkpoints:      make(map[string]checkpointMeta),
		remoteSandboxes:  make(map[string]string),
		autoPauseIdleSec: idleSec,
		lastActive:       time.Now(),
	}

	m.mu.Lock()
	if _, exists := m.sandboxes[id]; exists {
		m.mu.Unlock()
		return nil, fmt.Errorf("sandbox %q already exists", id)
	}
	m.sandboxes[id] = sbx
	m.mu.Unlock()

	// Add initial nodes in parallel if multiple!
	if len(spec.Nodes) > 0 {
		var wg sync.WaitGroup
		errCh := make(chan error, len(spec.Nodes))
		for _, ns := range spec.Nodes {
			wg.Add(1)
			go func(nodeSpec NodeSpec) {
				defer wg.Done()
				if _, err := m.AddNode(ctx, id, nodeSpec); err != nil {
					errCh <- fmt.Errorf("node %s: %w", nodeSpec.Name, err)
				}
			}(ns)
		}
		wg.Wait()
		close(errCh)
		if err, ok := <-errCh; ok {
			_ = m.DestroySandbox(id)
			return nil, err
		}
	}

	for _, ext := range spec.Externals {
		if _, err := m.AddExternal(id, ext); err != nil {
			_ = m.DestroySandbox(id)
			return nil, err
		}
	}

	for _, ls := range spec.Links {
		if _, err := m.ConnectLink(id, ls); err != nil {
			_ = m.DestroySandbox(id)
			return nil, err
		}
	}

	if err := m.saveSandboxState(sbx); err != nil {
		return nil, fmt.Errorf("persist sandbox %s: %w", id, err)
	}
	return m.GetTopology(id)
}

func (m *Manager) getSandbox(id string) (*Sandbox, error) {
	m.mu.RLock()
	sbx, ok := m.sandboxes[id]
	m.mu.RUnlock()
	if !ok {
		return nil, fmt.Errorf("sandbox %q not found", id)
	}
	return sbx, nil
}

func (m *Manager) ListSandboxes() []*TopologySnapshot {
	m.mu.RLock()
	ids := make([]string, 0, len(m.sandboxes))
	for id := range m.sandboxes {
		ids = append(ids, id)
	}
	m.mu.RUnlock()
	sort.Strings(ids)
	res := make([]*TopologySnapshot, 0, len(ids))
	for _, id := range ids {
		if topo, err := m.GetTopology(id); err == nil {
			res = append(res, topo)
		}
	}
	return res
}

// AddNode launches a QEMU router/switch (on local or a remote compute worker via auto/explicit placement)
// or a lightweight Alpine/Ubuntu verification container inside the sandbox.
func (m *Manager) AddNode(ctx context.Context, sandboxID string, spec NodeSpec) (*NodeView, error) {
	sbx, err := m.getSandbox(sandboxID)
	if err != nil {
		return nil, err
	}

	nodeID := spec.ID
	if nodeID == "" {
		nodeID = spec.Name
	}
	if nodeID == "" {
		nodeID = m.newID("n")
	}
	nodeName := spec.Name
	if nodeName == "" {
		nodeName = nodeID
	}

	// Pick worker: nil => local, non-nil => remote worker
	remoteW, err := m.pickWorker(ctx, spec)
	if err != nil {
		return nil, err
	}
	if remoteW != nil {
		return m.addRemoteNode(ctx, sbx, remoteW, nodeID, nodeName, spec)
	}

	tpl, ok := m.templates.Get(spec.Template)
	if !ok {
		return nil, fmt.Errorf("template %q not found", spec.Template)
	}

	// Reserve unique slotIdx for this template inside the sandbox (prevents MAC collision!)
	sbx.mu.Lock()
	if _, exists := sbx.nodes[nodeID]; exists {
		sbx.mu.Unlock()
		return nil, fmt.Errorf("node %q already exists in sandbox %q", nodeID, sandboxID)
	}
	if sbx.usedSlots[tpl.ID] == nil {
		sbx.usedSlots[tpl.ID] = make(map[uint8]bool)
	}
	var slotIdx uint8
	if spec.SlotIdx != nil {
		slotIdx = *spec.SlotIdx
	} else {
		for s := uint8(0); s < 255; s++ {
			if !sbx.usedSlots[tpl.ID][s] {
				slotIdx = s
				break
			}
		}
	}
	sbx.usedSlots[tpl.ID][slotIdx] = true
	sbx.mu.Unlock()

	nodeWorkDir := filepath.Join(sbx.workDir, "nodes", nodeID)
	if spec.ReuseOverlays && spec.WorkDir != "" {
		nodeWorkDir = spec.WorkDir
	}

	var mn *managedNode
	if tpl.Type == "container" {
		mn, err = m.spawnContainerNode(ctx, sandboxID, nodeID, nodeName, tpl, slotIdx, nodeWorkDir, spec.Ethernet)
	} else if (tpl.IsENSPPro() && spec.Driver != "qemu") || (tpl.ID == "huaweiap" && spec.Driver == "ensp-pod") {
		fastBoot := true
		if spec.FastBoot != nil {
			fastBoot = *spec.FastBoot
		}
		mn, err = m.spawnENSPPodNode(ctx, sandboxID, nodeID, nodeName, tpl, slotIdx, spec, fastBoot)
	} else {
		fastBoot := true
		if spec.FastBoot != nil {
			fastBoot = *spec.FastBoot
		}
		mn, err = m.spawnQemuNode(ctx, sandboxID, nodeID, nodeName, tpl, slotIdx, nodeWorkDir, spec, fastBoot)
	}
	if err != nil {
		sbx.mu.Lock()
		delete(sbx.usedSlots[tpl.ID], slotIdx)
		sbx.mu.Unlock()
		return nil, err
	}
	mn.worker = "local"
	mn.ui = cloneNodeUI(spec.UI)
	specCopy := spec
	specCopy.ID = nodeID
	specCopy.Name = nodeName
	specCopy.ReuseOverlays = false
	specCopy.WorkDir = mn.workDir
	specCopy.UI = cloneNodeUI(spec.UI)
	mn.nodeSpec = &specCopy

	sbx.mu.Lock()
	sbx.nodes[nodeID] = mn
	sbx.revision++
	view := mn.toView(sandboxID, m.tunnelIP)
	sbx.mu.Unlock()
	if err := m.saveSandboxState(sbx); err != nil {
		return nil, fmt.Errorf("persist sandbox %s after adding %s: %w", sandboxID, nodeID, err)
	}

	m.maybeApplyStartupConfig(ctx, sandboxID, nodeID, spec)

	return &view, nil
}

func (m *Manager) ensureRemoteSandbox(ctx context.Context, sbx *Sandbox, w *RemoteWorker) (string, error) {
	sbx.mu.RLock()
	rsbx := sbx.remoteSandboxes[w.Name]
	sbx.mu.RUnlock()
	if rsbx != "" {
		return rsbx, nil
	}
	created, err := w.CreateSandbox(ctx, sbx.name+"-"+w.Name)
	if err != nil {
		return "", err
	}
	sbx.mu.Lock()
	if existing := sbx.remoteSandboxes[w.Name]; existing != "" {
		sbx.mu.Unlock()
		_ = w.DestroySandbox(ctx, created)
		return existing, nil
	}
	sbx.remoteSandboxes[w.Name] = created
	sbx.mu.Unlock()
	return created, nil
}

func (m *Manager) addRemoteNode(ctx context.Context, sbx *Sandbox, w *RemoteWorker, nodeID, nodeName string, spec NodeSpec) (*NodeView, error) {
	sbx.mu.RLock()
	_, exists := sbx.nodes[nodeID]
	sbx.mu.RUnlock()
	if exists {
		return nil, fmt.Errorf("node %q already exists in sandbox %q", nodeID, sbx.id)
	}

	rsbxID, err := m.ensureRemoteSandbox(ctx, sbx, w)
	if err != nil {
		return nil, err
	}

	remoteSpec := spec
	remoteSpec.ID = nodeID
	remoteSpec.Name = nodeName
	nv, err := w.AddNode(ctx, rsbxID, remoteSpec)
	if err != nil {
		return nil, err
	}

	// Rewrite Telnet/SSH addresses from remote loopback/0.0.0.0 to remote worker's reachable TunnelIP
	nv.Access.Telnet = rewriteHost(nv.Access.Telnet, w.TunnelIP)
	nv.Access.SSH = rewriteHost(nv.Access.SSH, w.TunnelIP)
	nv.Worker = w.Name

	specCopy := spec
	specCopy.ID = nodeID
	specCopy.Name = nodeName
	specCopy.UI = cloneNodeUI(spec.UI)
	mn := &managedNode{
		id:           nodeID,
		name:         nodeName,
		templateID:   nv.Template,
		vendor:       nv.Vendor,
		driver:       nv.Driver,
		worker:       w.Name,
		slotIdx:      nv.SlotIdx,
		bootSource:   nv.BootSource,
		remoteWorker: w,
		remoteSbxID:  rsbxID,
		remoteNodeID: nv.ID,
		remoteAccess: nv.Access,
		ifaces:       nv.Interfaces,
		ui:           cloneNodeUI(spec.UI),
		meta:         nv.Meta,
		nodeSpec:     &specCopy,
	}

	sbx.mu.Lock()
	sbx.nodes[nodeID] = mn
	sbx.revision++
	view := mn.toView(sbx.id, m.tunnelIP)
	sbx.mu.Unlock()
	if err := m.saveSandboxState(sbx); err != nil {
		return nil, fmt.Errorf("persist sandbox %s after adding remote %s: %w", sbx.id, nodeID, err)
	}

	m.maybeApplyStartupConfig(ctx, sbx.id, nodeID, spec)
	return &view, nil
}

func (m *Manager) spawnQemuNode(ctx context.Context, sandboxID, nodeID, nodeName string, tpl *template.Template, slotIdx uint8, workDir string, spec NodeSpec, fastBoot bool) (*managedNode, error) {
	globalNodeID := fmt.Sprintf("%s-%s", sandboxID, nodeID)
	vncPort := spec.VNCPort
	if vncPort == 0 && spec.VNC {
		var err error
		vncPort, err = reserveFreePortInRange(5901, 6499)
		if err != nil {
			return nil, fmt.Errorf("allocate VNC port: %w", err)
		}
	}
	portFwds, err := m.resolvePortForwards(spec.PortForwards)
	if err != nil {
		return nil, err
	}
	wn, source, err := m.pool.Acquire(ctx, globalNodeID, nodeName, tpl.ID, slotIdx, workDir, pool.AcquireOptions{
		Ethernet:      spec.Ethernet,
		CPU:           spec.CPU,
		RAM:           spec.RAM,
		CPULimitPct:   spec.CPULimitPct,
		CPUPin:        spec.CPUPin,
		UUID:          spec.UUID,
		FirstMAC:      spec.FirstMAC,
		NICModel:      spec.NICModel,
		VhostTaps:     spec.VhostTaps,
		OOBSSHPort:    spec.OOBSSHPort,
		PortForwards:  portFwds,
		VNCPort:       vncPort,
		ReuseOverlays: spec.ReuseOverlays,
		FastBoot:      fastBoot,
	})
	if err != nil {
		return nil, err
	}

	ifaces := make([]InterfaceView, 0, len(wn.VM.NICs()))
	for _, nic := range wn.VM.NICs() {
		carrier := "down"
		if nic.VhostTap != "" {
			carrier = "up"
		}
		ifaces = append(ifaces, InterfaceView{
			Index:   nic.Index,
			Name:    nic.Name,
			MAC:     nic.MAC,
			PortID:  nic.PortID,
			Carrier: carrier,
		})
		// Initially set unconnected non-vhost interfaces carrier down
		if nic.VhostTap == "" {
			_ = wn.VM.SetLink(nic.Index, false)
		}
	}

	if spec.WaitReady {
		profile := console.ProfileForVendor(tpl.Vendor)
		if _, err := wn.Hub.WaitReady(ctx, profile, 180*time.Second); err != nil {
			_ = wn.VM.Stop()
			_ = wn.Hub.Close()
			for _, pid := range wn.PortIDs {
				m.panel.UnregisterPort(pid)
			}
			return nil, fmt.Errorf("wait ready %s: %w", nodeName, err)
		}
	}

	sshAddr := spec.SSHAddr
	if sshAddr == "" && spec.OOBSSHPort > 0 {
		sshAddr = fmt.Sprintf("127.0.0.1:%d", spec.OOBSSHPort)
	}

	return &managedNode{
		id:         nodeID,
		name:       nodeName,
		template:   tpl,
		driver:     "qemu",
		slotIdx:    slotIdx,
		bootSource: source,
		workDir:    wn.VM.WorkDir(),
		vm:         wn.VM,
		hub:        wn.Hub,
		sshAddr:    sshAddr,
		sshUser:    spec.SSHUser,
		sshPass:    spec.SSHPass,
		ifaces:     ifaces,
	}, nil
}

// waitENSPNodeReady waits for VRPv8 CLI prompt (setting password Huawei@123 if first boot),
// verifies the configured PIC subcard (GE0/<picSlot>/0) is registered, and disables PNP.
func waitENSPNodeReady(ctx context.Context, hub *console.Hub, profile *console.VendorProfile, nodeName string, picSlot int, requireLinecard bool) error {
	prompt, err := hub.WaitReady(ctx, profile, 600*time.Second)
	if err != nil {
		log.Printf("[ensp-pod] %s WaitReady FAILED: %v (tail=%q)", nodeName, err, hub.RecentLog(400))
		return fmt.Errorf("wait ready %s: %w", nodeName, err)
	}
	log.Printf("[ensp-pod] %s WaitReady OK (prompt=%q), waiting for linecard...", nodeName, prompt)
	if profile.Name == "huawei_vrp8" {
		slotMarker := fmt.Sprintf("0/%d/0", picSlot)
		deadline := time.Now().Add(180 * time.Second)
		linecardOK := false
		for time.Now().Before(deadline) {
			res, _ := hub.ExecCommands(ctx, profile, []string{"display ip interface brief"}, 12*time.Second)
			if len(res) > 0 && ((picSlot > 0 && strings.Contains(res[0].Output, slotMarker)) || (picSlot == 0 && (strings.Contains(res[0].Output, "0/7/0") || strings.Contains(res[0].Output, "1/0/1")))) {
				log.Printf("[ensp-pod] %s linecard UP (%s)!", nodeName, slotMarker)
				linecardOK = true
				break
			}
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(2 * time.Second):
			}
		}
		if requireLinecard && !linecardOK {
			return fmt.Errorf("linecard %s did not register on %s within 180s (check Pod RAM headroom)", slotMarker, nodeName)
		}
		// Disable PNP and ensure VRPv8 has finished background "building system configurations"
		// so subsequent commits (and baked Golden Pod Snapshots) succeed with 0 errors immediately!
		pnpDeadline := time.Now().Add(90 * time.Second)
		pnpOK := false
		for time.Now().Before(pnpDeadline) {
			res, perr := hub.PushConfig(ctx, profile, []string{"undo pnp enable"}, true, 25*time.Second)
			if perr == nil {
				hasBusy := false
				for _, r := range res {
					low := strings.ToLower(r.Output)
					if r.HasError && (strings.Contains(low, "system is busy") || strings.Contains(low, "conflict")) {
						hasBusy = true
						break
					}
				}
				if !hasBusy {
					pnpOK = true
					break
				}
			}
			// Clear any half-committed edit view before retrying
			_, _ = hub.ExecCommands(ctx, profile, []string{"clear configuration candidate", "return"}, 10*time.Second)
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(3 * time.Second):
			}
		}
		if requireLinecard && !pnpOK {
			return fmt.Errorf("VRPv8 commit remained busy on %s after 90s", nodeName)
		}
		log.Printf("[ensp-pod] %s PNP disabled & commit verified ready!", nodeName)
	}
	return nil
}

// spawnENSPPodNode launches a Huawei eNSP Pro device (NE8000X-M14, S6730H-V2, AirEngine AC, etc.)
// as a Docker container inside the sandbox's elastic shared 5.10.0-ensp KVM Pod VM (~1.5-1.7GB RAM, ~1-3% CPU).
// When fastBoot is true and a matching Golden Pod Snapshot exists, the Pod restores in ~2-5s and
// prebaked containers are claimed instantaneously (~0.2s each), falling back seamlessly to elastic
// dynamic container creation once prebaked slots are exhausted.
func (m *Manager) spawnENSPPodNode(ctx context.Context, sandboxID, nodeID, nodeName string, tpl *template.Template, slotIdx uint8, spec NodeSpec, fastBoot bool) (*managedNode, error) {
	picSlot := spec.PICSlot
	if picSlot == 0 && strings.Contains(strings.ToLower(tpl.ID), "ne8000") {
		picSlot = 5 // Default to real HCIE NE8000-M14 subcard 5 (native GE0/5/0..9)
	}

	pod, err := m.enspPods.GetOrStartPod(ctx, sandboxID, tpl, picSlot, fastBoot, spec.PodSnapshot)
	if err != nil {
		return nil, fmt.Errorf("start ensp-pod for %s: %w", tpl.ID, err)
	}

	var alias, sysMAC, bootSource string
	var ifNames []string
	var claimedFromSnapshot bool

	if pre, ok := pod.ClaimPrebakedNode(picSlot); ok {
		alias = pre.Alias
		sysMAC = pre.SysMAC
		ifNames = pre.Interfaces
		slotIdx = pre.SlotIdx
		bootSource = "pod_snapshot"
		claimedFromSnapshot = true
		log.Printf("[ensp-pod] claimed prebaked %s (alias=%s, slot=%d, pic_slot=%d) from snapshot %q!", nodeName, alias, slotIdx, picSlot, pod.FromSnapshot())
	} else {
		alias = pod.AllocateAlias()
		bootSource = "ensp_pod"
		log.Printf("[ensp-pod] creating container %s (alias=%s, slot=%d, pic_slot=%d) in pod %s...", nodeName, alias, slotIdx, picSlot, pod.ID)
		ifNames, sysMAC, err = pod.CreateNode(ctx, alias, slotIdx, picSlot, tpl.ID)
		if err != nil {
			remaining, _ := pod.DeleteNode(context.Background(), alias)
			m.enspPods.ReleaseIfEmpty(sandboxID, tpl.ID, remaining)
			return nil, fmt.Errorf("create container %s in ensp-pod: %w", nodeName, err)
		}
		log.Printf("[ensp-pod] container %s (alias=%s) CONSOLE live! starting console hub...", nodeName, alias)
	}

	if len(ifNames) == 0 {
		ifNames = tpl.InterfaceNames()
	}

	ifaces := make([]InterfaceView, 0, len(ifNames))
	for i, name := range ifNames {
		ifaces = append(ifaces, InterfaceView{
			Index:   i,
			Name:    name,
			MAC:     template.DeterministicMAC(tpl.TemplateIdx, slotIdx, uint8(i)),
			PortID:  fmt.Sprintf("pod-%s:%s:%s", pod.ID, alias, name),
			Carrier: "down",
		})
	}

	hub, err := console.NewHubDialer(func() (net.Conn, error) {
		return pod.DialConsole(alias)
	})
	if err != nil {
		remaining, _ := pod.DeleteNode(context.Background(), alias)
		m.enspPods.ReleaseIfEmpty(sandboxID, tpl.ID, remaining)
		return nil, fmt.Errorf("create console hub for %s: %w", nodeName, err)
	}

	if spec.WaitReady {
		profile := console.ProfileForVendor(tpl.Vendor)
		if claimedFromSnapshot {
			// Already booted + Huawei@123 + GE0/<picSlot>/0 UP + PNP disabled inside snapshot;
			// just attach time_client and verify prompt (~0.2-1s)!
			if _, err := hub.WaitReady(ctx, profile, 30*time.Second); err != nil {
				log.Printf("[ensp-pod] %s snapshot WaitReady FAILED: %v (tail=%q)", nodeName, err, hub.RecentLog(400))
				_ = hub.Close()
				remaining, _ := pod.DeleteNode(context.Background(), alias)
				m.enspPods.ReleaseIfEmpty(sandboxID, tpl.ID, remaining)
				return nil, fmt.Errorf("wait ready snapshot %s: %w", nodeName, err)
			}
		} else {
			if err := waitENSPNodeReady(ctx, hub, profile, nodeName, picSlot, false); err != nil {
				_ = hub.Close()
				remaining, _ := pod.DeleteNode(context.Background(), alias)
				m.enspPods.ReleaseIfEmpty(sandboxID, tpl.ID, remaining)
				return nil, err
			}
		}
	}

	meta := map[string]string{
		"pod_id":    pod.ID,
		"pod_alias": alias,
		"sys_mac":   sysMAC,
		"pic_slot":  fmt.Sprintf("%d", picSlot),
	}
	if snap := pod.FromSnapshot(); snap != "" {
		meta["pod_snapshot"] = snap
	}

	return &managedNode{
		id:         nodeID,
		name:       nodeName,
		template:   tpl,
		driver:     "ensp-pod",
		slotIdx:    slotIdx,
		bootSource: bootSource,
		pod:        pod,
		podAlias:   alias,
		hub:        hub,
		sshAddr:    spec.SSHAddr,
		sshUser:    spec.SSHUser,
		sshPass:    spec.SSHPass,
		ifaces:     ifaces,
		meta:       meta,
	}, nil
}

// BakePodSnapshot bakes an immutable Golden Pod Snapshot with `count` ready eNSP Pro containers
// (locally or forwarded to a named remote compute worker such as "worker1").
func (m *Manager) BakePodSnapshot(ctx context.Context, tplID string, count, picSlot int, workerName string, force bool) (*ensppod.PodSnapshotMeta, error) {
	if workerName != "" && workerName != "local" {
		m.mu.RLock()
		w, ok := m.workers[workerName]
		m.mu.RUnlock()
		if !ok {
			return nil, fmt.Errorf("unknown worker %q", workerName)
		}
		meta, err := w.BakePodSnapshot(ctx, tplID, count, picSlot, force)
		if err != nil {
			return nil, err
		}
		meta.Worker = workerName
		return meta, nil
	}

	tpl, ok := m.templates.Get(tplID)
	if !ok {
		return nil, fmt.Errorf("unknown template %q", tplID)
	}
	if !tpl.IsENSPPro() {
		return nil, fmt.Errorf("template %q is not an eNSP Pro Pod template", tplID)
	}
	if picSlot == 0 && strings.Contains(strings.ToLower(tpl.ID), "ne8000") {
		picSlot = 5
	}
	profile := console.ProfileForVendor(tpl.Vendor)

	meta, err := m.enspPods.BakePodSnapshot(ctx, tpl, count, picSlot, force, func(ctx context.Context, pod *ensppod.Pod, alias string, slotIdx uint8, pSlot int) error {
		hub, err := console.NewHubDialer(func() (net.Conn, error) {
			return pod.DialConsole(alias)
		})
		if err != nil {
			return err
		}
		defer hub.Close()
		return waitENSPNodeReady(ctx, hub, profile, fmt.Sprintf("%s[%s]", tpl.ID, alias), pSlot, true)
	})
	if err != nil {
		return nil, err
	}
	meta.Worker = "local"
	return meta, nil
}

// ListPodSnapshots returns all baked Golden Pod Snapshots across local and registered online workers.
func (m *Manager) ListPodSnapshots(ctx context.Context) []ensppod.PodSnapshotMeta {
	var all []ensppod.PodSnapshotMeta
	if localSnaps, err := m.enspPods.ListSnapshots(); err == nil {
		for _, s := range localSnaps {
			s.Worker = "local"
			all = append(all, s)
		}
	}
	m.mu.RLock()
	workers := make([]*RemoteWorker, 0, len(m.workers))
	for _, w := range m.workers {
		workers = append(workers, w)
	}
	m.mu.RUnlock()
	for _, w := range workers {
		rctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		snaps, err := w.ListPodSnapshots(rctx)
		cancel()
		if err == nil {
			for _, s := range snaps {
				s.Worker = w.Name
				all = append(all, s)
			}
		}
	}
	return all
}

// DeletePodSnapshot deletes a baked Golden Pod Snapshot on local or a named remote worker.
func (m *Manager) DeletePodSnapshot(ctx context.Context, name, workerName string) error {
	if workerName != "" && workerName != "local" {
		m.mu.RLock()
		w, ok := m.workers[workerName]
		m.mu.RUnlock()
		if !ok {
			return fmt.Errorf("unknown worker %q", workerName)
		}
		return w.DeletePodSnapshot(ctx, name)
	}
	return m.enspPods.DeleteSnapshot(name)
}

func (m *Manager) spawnContainerNode(ctx context.Context, sandboxID, nodeID, nodeName string, tpl *template.Template, slotIdx uint8, workDir string, ethOverride int) (*managedNode, error) {
	if m.nicAgentPath == "" {
		return nil, fmt.Errorf("netsim-nic-agent binary path not configured")
	}
	sockDir := filepath.Join(workDir, "socks")
	if err := os.MkdirAll(sockDir, 0777); err != nil {
		return nil, err
	}

	ifNames := tpl.InterfaceNamesForCount(ethOverride)
	ctrNICs := make([]container.NICSpec, 0, len(ifNames))
	ifaces := make([]InterfaceView, 0, len(ifNames))
	var regPorts []string

	for i, ifName := range ifNames {
		portID := fmt.Sprintf("%s-%s:%d", sandboxID, nodeID, i)
		panelSockName := fmt.Sprintf("panel_%d.sock", i)
		peerSockName := fmt.Sprintf("peer_%d.sock", i)
		ep, err := dataplane.NewUnixDgramPort(portID, filepath.Join(sockDir, panelSockName), filepath.Join(sockDir, peerSockName))
		if err != nil {
			for _, pid := range regPorts {
				m.panel.UnregisterPort(pid)
			}
			return nil, err
		}
		if err := m.panel.RegisterPort(ep); err != nil {
			_ = ep.Close()
			for _, pid := range regPorts {
				m.panel.UnregisterPort(pid)
			}
			return nil, err
		}
		regPorts = append(regPorts, portID)
		mac := template.DeterministicMAC(tpl.TemplateIdx, slotIdx, uint8(i))
		ctrNICs = append(ctrNICs, container.NICSpec{
			Index:         i,
			Name:          ifName,
			MAC:           mac,
			PortID:        portID,
			PanelSockName: panelSockName,
			PeerSockName:  peerSockName,
		})
		ifaces = append(ifaces, InterfaceView{
			Index:   i,
			Name:    ifName,
			MAC:     mac,
			PortID:  portID,
			Carrier: "up",
		})
	}

	ctr, err := container.NewInstance(container.Config{
		ID:           fmt.Sprintf("%s-%s", sandboxID, nodeID),
		Name:         nodeName,
		DockerImage:  tpl.DockerImage,
		SockDir:      sockDir,
		NicAgentPath: m.nicAgentPath,
		NICs:         ctrNICs,
	})
	if err != nil {
		for _, pid := range regPorts {
			m.panel.UnregisterPort(pid)
		}
		return nil, err
	}
	if err := ctr.Start(ctx); err != nil {
		for _, pid := range regPorts {
			m.panel.UnregisterPort(pid)
		}
		return nil, err
	}

	return &managedNode{
		id:         nodeID,
		name:       nodeName,
		template:   tpl,
		driver:     "container",
		slotIdx:    slotIdx,
		bootSource: "container",
		workDir:    workDir,
		ctr:        ctr,
		ifaces:     ifaces,
	}, nil
}

// AddExternal adds either a cross-host L2-over-UDP peer (`remote_udp`) or a
// host physical bridge endpoint (`tap_bridge`) as a connectable node in the sandbox.
func (m *Manager) AddExternal(sandboxID string, spec ExternalSpec) (*NodeView, error) {
	sbx, err := m.getSandbox(sandboxID)
	if err != nil {
		return nil, err
	}
	nodeID := spec.ID
	if nodeID == "" {
		nodeID = spec.Name
	}
	if nodeID == "" {
		nodeID = m.newID("ext")
	}
	name := spec.Name
	if name == "" {
		name = nodeID
	}

	portID := fmt.Sprintf("%s-%s:0", sandboxID, nodeID)
	var ep dataplane.Endpoint

	switch spec.Kind {
	case "remote_udp":
		ep, err = dataplane.NewRemoteUDPPort(portID, spec.ListenAddr, spec.PeerAddr)
	case "tap_bridge":
		tapName := spec.TapName
		if tapName == "" {
			tapName = fmt.Sprintf("ns_%d", m.seq.Add(1)%10000)
		}
		ep, err = dataplane.NewTapBridgePort(portID, tapName, spec.BridgeName)
	case "nat_cloud":
		extDir := filepath.Join(sbx.workDir, "externals", nodeID)
		nc, ncErr := dataplane.NewNatCloudPort(portID, spec.CIDR, spec.MTU, extDir)
		if ncErr != nil {
			err = ncErr
		} else {
			for _, f := range spec.Forwards {
				if _, ferr := nc.AddForward(f.Proto, f.HostAddr, f.HostPort, f.GuestAddr, f.GuestPort); ferr != nil {
					_ = nc.Close()
					return nil, fmt.Errorf("nat_cloud initial forward (guest %d): %w", f.GuestPort, ferr)
				}
			}
			ep = nc
		}
	default:
		return nil, fmt.Errorf("unsupported external kind %q (use 'remote_udp', 'tap_bridge', or 'nat_cloud')", spec.Kind)
	}
	if err != nil {
		return nil, err
	}
	if err := m.panel.RegisterPort(ep); err != nil {
		_ = ep.Close()
		return nil, err
	}

	extCopy := spec
	extCopy.ID = nodeID
	extCopy.Name = name
	extCopy.UI = cloneNodeUI(spec.UI)
	mn := &managedNode{
		id:         nodeID,
		name:       name,
		driver:     spec.Kind,
		worker:     "local",
		bootSource: "external",
		extEP:      ep,
		extSpec:    &extCopy,
		ui:         cloneNodeUI(spec.UI),
		meta:       ep.Meta(),
		ifaces: []InterfaceView{
			{
				Index:   0,
				Name:    "ext0",
				PortID:  portID,
				Carrier: "up",
			},
		},
	}

	sbx.mu.Lock()
	if _, exists := sbx.nodes[nodeID]; exists {
		sbx.mu.Unlock()
		m.panel.UnregisterPort(portID)
		return nil, fmt.Errorf("node %q already exists", nodeID)
	}
	sbx.nodes[nodeID] = mn
	sbx.revision++
	view := mn.toView(sandboxID, m.tunnelIP)
	sbx.mu.Unlock()
	if err := m.saveSandboxState(sbx); err != nil {
		return nil, fmt.Errorf("persist sandbox %s after adding external %s: %w", sandboxID, nodeID, err)
	}
	return &view, nil
}

// RemoveNode disconnects all links touching the node and destroys its runtime.
func (m *Manager) RemoveNode(sandboxID, nodeID string) error {
	sbx, err := m.getSandbox(sandboxID)
	if err != nil {
		return err
	}
	sbx.lifecycleMu.Lock()
	defer sbx.lifecycleMu.Unlock()

	sbx.mu.Lock()
	if sbx.state == "destroyed" {
		sbx.mu.Unlock()
		return fmt.Errorf("sandbox %q not found", sandboxID)
	}
	mn, ok := sbx.nodes[nodeID]
	if !ok {
		sbx.mu.Unlock()
		return fmt.Errorf("node %q not found", nodeID)
	}
	// Collect links attached to this node
	var linksToDel []string
	for lid, l := range sbx.links {
		for _, ep := range l.endpoints {
			if ep.NodeID == nodeID {
				linksToDel = append(linksToDel, lid)
				break
			}
		}
	}
	sbx.mu.Unlock()

	for _, lid := range linksToDel {
		_ = m.DisconnectLink(sandboxID, lid)
	}

	sbx.mu.Lock()
	delete(sbx.nodes, nodeID)
	if mn.template != nil && sbx.usedSlots[mn.template.ID] != nil {
		delete(sbx.usedSlots[mn.template.ID], mn.slotIdx)
	}
	sbx.revision++
	sbx.mu.Unlock()

	m.destroyNodeRuntime(sandboxID, mn)
	if err := m.saveSandboxState(sbx); err != nil {
		return fmt.Errorf("persist sandbox %s after removing %s: %w", sandboxID, nodeID, err)
	}
	return nil
}

func (m *Manager) destroyNodeRuntime(sandboxID string, mn *managedNode) {
	if mn.remoteWorker != nil {
		_ = mn.remoteWorker.RemoveNode(context.Background(), mn.remoteSbxID, mn.remoteNodeID)
		return
	}
	if mn.pod != nil && mn.podAlias != "" {
		if mn.hub != nil {
			_ = mn.hub.Close()
		}
		remaining, _ := mn.pod.DeleteNode(context.Background(), mn.podAlias)
		if mn.template != nil {
			m.enspPods.ReleaseIfEmpty(sandboxID, mn.template.ID, remaining)
		}
		return
	}
	for _, ifc := range mn.ifaces {
		m.panel.UnregisterPort(ifc.PortID)
	}
	if mn.hub != nil {
		_ = mn.hub.Close()
	}
	if mn.vm != nil {
		_ = mn.vm.Stop()
	}
	if mn.ctr != nil {
		_ = mn.ctr.Stop()
	}
	if mn.extEP != nil {
		_ = mn.extEP.Close()
	}
	if mn.workDir != "" {
		_ = os.RemoveAll(mn.workDir)
	}
}

// ConnectLink hot-wires two endpoints (P2P) or N endpoints (L2 Bridge) without restarting VMs,
// and raises the guest NIC carrier via QMP set_link.
func (m *Manager) ConnectLink(sandboxID string, spec LinkSpec) (*LinkView, error) {
	m.touchAndWake(sandboxID)
	sbx, err := m.getSandbox(sandboxID)
	if err != nil {
		return nil, err
	}
	linkType := spec.Type
	if linkType == "" {
		if len(spec.Endpoints) > 2 {
			linkType = "bridge"
		} else {
			linkType = "p2p"
		}
	}
	if len(spec.Endpoints) < 2 {
		return nil, fmt.Errorf("at least 2 endpoints required")
	}
	if linkType == "p2p" && len(spec.Endpoints) != 2 {
		return nil, fmt.Errorf("p2p link requires exactly 2 endpoints")
	}

	sbx.mu.Lock()
	linkID := spec.ID
	if linkID == "" {
		sbx.nextLinkSeq++
		linkID = fmt.Sprintf("lnk-%d", sbx.nextLinkSeq)
	}
	if _, exists := sbx.links[linkID]; exists {
		sbx.mu.Unlock()
		return nil, fmt.Errorf("link %q already exists", linkID)
	}

	resolved := make([]LinkEndpointRef, len(spec.Endpoints))
	type targetIface struct {
		node *managedNode
		idx  int
	}
	targets := make([]targetIface, len(spec.Endpoints))
	portIDs := make([]string, len(spec.Endpoints))

	for i, ep := range spec.Endpoints {
		mn, ok := sbx.nodes[ep.NodeID]
		if !ok {
			sbx.mu.Unlock()
			return nil, fmt.Errorf("node %q not found", ep.NodeID)
		}
		ifIdx, err := mn.resolveIface(ep.Interface)
		if err != nil {
			sbx.mu.Unlock()
			return nil, fmt.Errorf("node %s: %w", ep.NodeID, err)
		}
		if mn.ifaces[ifIdx].LinkID != "" {
			sbx.mu.Unlock()
			return nil, fmt.Errorf("interface %s:%s already connected to %s", ep.NodeID, mn.ifaces[ifIdx].Name, mn.ifaces[ifIdx].LinkID)
		}
		resolved[i] = LinkEndpointRef{
			NodeID:    ep.NodeID,
			Interface: mn.ifaces[ifIdx].Name,
			PortID:    mn.ifaces[ifIdx].PortID,
		}
		targets[i] = targetIface{node: mn, idx: ifIdx}
		portIDs[i] = mn.ifaces[ifIdx].PortID
	}

	// Determine worker placement of all endpoints
	workersSet := make(map[string]bool)
	for _, t := range targets {
		w := t.node.worker
		if w == "" {
			w = "local"
		}
		workersSet[w] = true
	}

	globalLinkID := fmt.Sprintf("%s:%s", sandboxID, linkID)
	ml := &managedLink{
		id:         linkID,
		kind:       linkType,
		endpoints:  resolved,
		impairment: spec.Impairment,
		state:      "up",
		worker:     "local",
	}

	switch {
	case len(workersSet) == 1 && workersSet["local"]:
		// Check if ALL endpoints reside in the SAME shared ensp-pod -> zero-copy in-kernel veth bridge!
		var sharedPod *ensppod.Pod
		allSamePod := len(targets) >= 2 && targets[0].node.pod != nil
		if allSamePod {
			sharedPod = targets[0].node.pod
			for _, t := range targets[1:] {
				if t.node.pod != sharedPod {
					allSamePod = false
					break
				}
			}
		}

		if allSamePod {
			podEps := make([]ensppod.PodLinkEndpoint, len(targets))
			for i, t := range targets {
				podEps[i] = ensppod.PodLinkEndpoint{
					Alias:  t.node.podAlias,
					IfName: resolved[i].Interface,
				}
			}
			sbx.mu.Unlock()
			if err := sharedPod.ConnectLink(context.Background(), linkID, podEps, spec.Impairment); err != nil {
				return nil, err
			}
			sbx.mu.Lock()
			ml.pod = sharedPod
			ml.worker = "ensp_pod"
		} else {
			// Mixed local endpoints (e.g. Pod NE8000 <-> Alpine CE / AR2200 / S5700 / another Pod):
			// dynamically bridge any Pod endpoint onto one of the Pod's external virtio trunk ports!
			var trunks []podTrunkBinding
			var trunkErr error
			sbx.mu.Unlock()
			for i, t := range targets {
				if t.node.pod != nil {
					tidx, tPortID, err := t.node.pod.AcquireExternalTrunk(context.Background(), t.node.podAlias, resolved[i].Interface)
					if err != nil {
						trunkErr = err
						break
					}
					trunks = append(trunks, podTrunkBinding{pod: t.node.pod, trunkIdx: tidx})
					portIDs[i] = tPortID
					resolved[i].PortID = tPortID
				}
			}
			if trunkErr != nil {
				for _, tb := range trunks {
					_ = tb.pod.ReleaseExternalTrunk(context.Background(), tb.trunkIdx)
				}
				return nil, trunkErr
			}
			if linkType == "p2p" {
				err = m.panel.ConnectP2P(globalLinkID, portIDs[0], portIDs[1], spec.Impairment)
			} else {
				err = m.panel.ConnectBridge(globalLinkID, portIDs, spec.Impairment)
			}
			if err != nil {
				for _, tb := range trunks {
					_ = tb.pod.ReleaseExternalTrunk(context.Background(), tb.trunkIdx)
				}
				return nil, err
			}
			sbx.mu.Lock()
			ml.podExtTrunks = trunks
		}

	case len(workersSet) == 1:
		// All endpoints live on the SAME remote worker -> wire directly inside remote PatchPanel!
		rw := targets[0].node.remoteWorker
		rsbxID := targets[0].node.remoteSbxID
		remoteEps := make([]LinkEndpointRef, len(targets))
		for i, t := range targets {
			remoteEps[i] = LinkEndpointRef{NodeID: t.node.remoteNodeID, Interface: resolved[i].Interface}
		}
		sbx.mu.Unlock()
		if _, err := rw.ConnectLink(context.Background(), rsbxID, LinkSpec{
			ID: linkID, Type: linkType, Endpoints: remoteEps, Impairment: spec.Impairment,
		}); err != nil {
			return nil, err
		}
		sbx.mu.Lock()
		ml.worker = rw.Name
		ml.remoteWorker = rw
		ml.remoteSbxID = rsbxID
		ml.remoteLinkID = linkID

	default:
		// Cross-Host P2P link (e.g. Local Host <-> Remote Worker)!
		if linkType != "p2p" || len(targets) != 2 {
			sbx.mu.Unlock()
			return nil, fmt.Errorf("cross-host link currently supports p2p (2 endpoints)")
		}
		localT, remoteT := targets[0], targets[1]
		localIdx, remoteIdx := 0, 1
		if localT.node.worker != "local" {
			localT, remoteT = targets[1], targets[0]
			localIdx, remoteIdx = 1, 0
		}
		if localT.node.worker != "local" || remoteT.node.remoteWorker == nil {
			sbx.mu.Unlock()
			return nil, fmt.Errorf("cross-host link requires one local endpoint and one remote worker endpoint")
		}
		rw := remoteT.node.remoteWorker
		rsbxID := remoteT.node.remoteSbxID
		localPortID := resolved[localIdx].PortID
		localPod := localT.node.pod
		localPodAlias := localT.node.podAlias
		localIface := resolved[localIdx].Interface
		remoteNodeID := remoteT.node.remoteNodeID
		remoteIface := resolved[remoteIdx].Interface
		sbx.mu.Unlock()

		var crossTrunks []podTrunkBinding
		if localPod != nil {
			tidx, tPortID, err := localPod.AcquireExternalTrunk(context.Background(), localPodAlias, localIface)
			if err != nil {
				return nil, fmt.Errorf("cross-host acquire pod external trunk: %w", err)
			}
			crossTrunks = append(crossTrunks, podTrunkBinding{pod: localPod, trunkIdx: tidx})
			localPortID = tPortID
			resolved[localIdx].PortID = tPortID
		}
		releaseCrossTrunks := func() {
			for _, tb := range crossTrunks {
				_ = tb.pod.ReleaseExternalTrunk(context.Background(), tb.trunkIdx)
			}
		}

		// 1. Bind local UDP tunnel port
		tunPortID := fmt.Sprintf("xtun-%s-%s", sandboxID, linkID)
		localTun, err := dataplane.NewRemoteUDPPort(tunPortID, "0.0.0.0:0", "")
		if err != nil {
			releaseCrossTrunks()
			return nil, fmt.Errorf("cross-host local udp: %w", err)
		}
		if err := m.panel.RegisterPort(localTun); err != nil {
			_ = localTun.Close()
			releaseCrossTrunks()
			return nil, err
		}
		localListenAddr := rewriteHost(localTun.LocalAddr(), m.tunnelIP)

		// 2. Create matching remote_udp external on remote worker pointing back to localListenAddr
		extName := fmt.Sprintf("xtun-%s", linkID)
		extNode, err := rw.AddExternal(context.Background(), rsbxID, ExternalSpec{
			ID:         extName,
			Name:       extName,
			Kind:       "remote_udp",
			ListenAddr: "0.0.0.0:0",
			PeerAddr:   localListenAddr,
		})
		if err != nil {
			m.panel.UnregisterPort(tunPortID)
			releaseCrossTrunks()
			return nil, fmt.Errorf("cross-host remote external: %w", err)
		}
		remotePeerAddr := rewriteHost(extNode.Meta["listen_addr"], rw.TunnelIP)
		if err := localTun.SetPeer(remotePeerAddr); err != nil {
			m.panel.UnregisterPort(tunPortID)
			_ = rw.RemoveNode(context.Background(), rsbxID, extName)
			releaseCrossTrunks()
			return nil, fmt.Errorf("cross-host set local peer %s: %w", remotePeerAddr, err)
		}

		// 3. Wire local port <-> localTun AND remote port <-> remote external
		if err := m.panel.ConnectP2P(globalLinkID, localPortID, tunPortID, spec.Impairment); err != nil {
			m.panel.UnregisterPort(tunPortID)
			_ = rw.RemoveNode(context.Background(), rsbxID, extName)
			releaseCrossTrunks()
			return nil, err
		}
		if _, err := rw.ConnectLink(context.Background(), rsbxID, LinkSpec{
			ID:   linkID,
			Type: "p2p",
			Endpoints: []LinkEndpointRef{
				{NodeID: remoteNodeID, Interface: remoteIface},
				{NodeID: extName, Interface: "ext0"},
			},
		}); err != nil {
			_ = m.panel.Disconnect(globalLinkID)
			m.panel.UnregisterPort(tunPortID)
			_ = rw.RemoveNode(context.Background(), rsbxID, extName)
			releaseCrossTrunks()
			return nil, fmt.Errorf("cross-host remote wire: %w", err)
		}

		sbx.mu.Lock()
		ml.worker = "cross_host"
		ml.podExtTrunks = crossTrunks
		ml.remoteWorker = rw
		ml.remoteSbxID = rsbxID
		ml.remoteLinkID = linkID
		ml.crossLocalPort = tunPortID
		ml.crossRemoteExt = extName
	}

	for _, t := range targets {
		t.node.ifaces[t.idx].LinkID = linkID
		t.node.ifaces[t.idx].Carrier = "up"
		if t.node.vm != nil {
			_ = t.node.vm.SetLink(t.idx, true)
		}
	}

	sbx.links[linkID] = ml
	sbx.revision++
	sbx.mu.Unlock()
	if err := m.saveSandboxState(sbx); err != nil {
		return nil, fmt.Errorf("persist sandbox %s after connecting %s: %w", sandboxID, linkID, err)
	}

	stats, _ := m.panel.Stats(globalLinkID)
	return &LinkView{
		ID:         ml.id,
		Type:       ml.kind,
		State:      ml.state,
		Endpoints:  ml.endpoints,
		Impairment: ml.impairment,
		Stats:      stats,
	}, nil
}

// DisconnectLink hot-unplugs a virtual link and lowers guest NIC carrier via QMP set_link.
func (m *Manager) DisconnectLink(sandboxID, linkID string) error {
	sbx, err := m.getSandbox(sandboxID)
	if err != nil {
		return err
	}

	sbx.mu.Lock()
	ml, ok := sbx.links[linkID]
	if !ok {
		sbx.mu.Unlock()
		return fmt.Errorf("link %q not found", linkID)
	}
	delete(sbx.links, linkID)
	for _, ep := range ml.endpoints {
		if mn, ok := sbx.nodes[ep.NodeID]; ok {
			if idx, err := mn.resolveIface(ep.Interface); err == nil {
				mn.ifaces[idx].LinkID = ""
				mn.ifaces[idx].Carrier = "down"
				if mn.vm != nil {
					_ = mn.vm.SetLink(idx, false)
				}
			}
		}
	}
	sbx.revision++
	sbx.mu.Unlock()

	if ml.pod != nil {
		_ = ml.pod.DisconnectLink(context.Background(), linkID)
	}
	if ml.worker == "local" || ml.worker == "cross_host" {
		_ = m.panel.Disconnect(fmt.Sprintf("%s:%s", sandboxID, linkID))
	}
	for _, tb := range ml.podExtTrunks {
		_ = tb.pod.ReleaseExternalTrunk(context.Background(), tb.trunkIdx)
	}
	if ml.crossLocalPort != "" {
		m.panel.UnregisterPort(ml.crossLocalPort)
	}
	if ml.remoteWorker != nil {
		_ = ml.remoteWorker.DisconnectLink(context.Background(), ml.remoteSbxID, ml.remoteLinkID)
		if ml.crossRemoteExt != "" {
			_ = ml.remoteWorker.RemoveNode(context.Background(), ml.remoteSbxID, ml.crossRemoteExt)
		}
	}
	if err := m.saveSandboxState(sbx); err != nil {
		return fmt.Errorf("persist sandbox %s after disconnecting %s: %w", sandboxID, linkID, err)
	}
	return nil
}

// ImpairLink updates delay/jitter/loss/drop live, and optionally flaps carrier for flapMs.
func (m *Manager) ImpairLink(sandboxID, linkID string, imp dataplane.ImpairmentConfig, flapMs int) error {
	sbx, err := m.getSandbox(sandboxID)
	if err != nil {
		return err
	}
	sbx.mu.Lock()
	ml, ok := sbx.links[linkID]
	if !ok {
		sbx.mu.Unlock()
		return fmt.Errorf("link %q not found", linkID)
	}
	ml.impairment = imp
	if imp.DropAll {
		ml.state = "down"
	} else {
		ml.state = "up"
	}
	eps := append([]LinkEndpointRef(nil), ml.endpoints...)
	sbx.revision++
	sbx.mu.Unlock()

	globalLinkID := fmt.Sprintf("%s:%s", sandboxID, linkID)
	if ml.pod != nil {
		if err := ml.pod.ImpairLink(context.Background(), linkID, imp, flapMs); err != nil {
			return err
		}
	} else if ml.worker == "local" || ml.worker == "cross_host" {
		if err := m.panel.UpdateImpairment(globalLinkID, imp); err != nil {
			return err
		}
	} else if ml.remoteWorker != nil {
		return ml.remoteWorker.ImpairLink(context.Background(), ml.remoteSbxID, ml.remoteLinkID, imp, flapMs)
	}

	if flapMs > 0 {
		m.setLinkCarrier(sbx, eps, false)
		time.AfterFunc(time.Duration(flapMs)*time.Millisecond, func() {
			m.setLinkCarrier(sbx, eps, true)
		})
	} else {
		m.setLinkCarrier(sbx, eps, !imp.DropAll)
	}
	return nil
}

func (m *Manager) setLinkCarrier(sbx *Sandbox, eps []LinkEndpointRef, up bool) {
	sbx.mu.Lock()
	defer sbx.mu.Unlock()
	state := "down"
	if up {
		state = "up"
	}
	for _, ep := range eps {
		if mn, ok := sbx.nodes[ep.NodeID]; ok {
			if idx, err := mn.resolveIface(ep.Interface); err == nil {
				mn.ifaces[idx].Carrier = state
				if mn.vm != nil {
					_ = mn.vm.SetLink(idx, up)
				}
			}
		}
	}
}

// CaptureLink captures packets on a virtual link for duration and returns summaries (+ optional PCAP).
func (m *Manager) CaptureLink(sandboxID, linkID string, duration time.Duration, maxPackets int, pcapOut io.Writer) ([]dataplane.PacketSummary, error) {
	sbx, err := m.getSandbox(sandboxID)
	if err != nil {
		return nil, err
	}
	sbx.mu.RLock()
	ml, ok := sbx.links[linkID]
	sbx.mu.RUnlock()
	if !ok {
		return nil, fmt.Errorf("link %q not found", linkID)
	}
	if ml.pod != nil {
		frames, times, err := ml.pod.CaptureLink(context.Background(), linkID, duration, maxPackets)
		if err != nil {
			return nil, err
		}
		var pw *dataplane.PcapWriter
		if pcapOut != nil {
			pw, err = dataplane.NewPcapWriter(pcapOut)
			if err != nil {
				return nil, err
			}
		}
		summaries := make([]dataplane.PacketSummary, 0, len(frames))
		for i, raw := range frames {
			ts := time.Now()
			if i < len(times) {
				ts = times[i]
			}
			if pw != nil {
				_ = pw.WritePacket(ts, raw)
			}
			summaries = append(summaries, dataplane.SummarizeFrame(ts, "in-pod", raw))
		}
		return summaries, nil
	}
	if ml.worker != "local" && ml.worker != "cross_host" && ml.remoteWorker != nil && pcapOut == nil {
		return ml.remoteWorker.CaptureLink(context.Background(), ml.remoteSbxID, ml.remoteLinkID, int(duration.Milliseconds()), maxPackets)
	}
	return m.panel.CapturePackets(fmt.Sprintf("%s:%s", sandboxID, linkID), duration, maxPackets, pcapOut)
}

// StreamCaptureLink streams live libpcap frames for a local or cross-host link until stopCh closes.
func (m *Manager) StreamCaptureLink(sandboxID, linkID string, pcapOut io.Writer, flushFn func(), stopCh <-chan struct{}) error {
	if _, err := m.getSandbox(sandboxID); err != nil {
		return err
	}
	return m.panel.StreamCapture(fmt.Sprintf("%s:%s", sandboxID, linkID), pcapOut, flushFn, stopCh)
}

// PauseSandbox freezes all QEMU vCPUs (0% CPU) and pauses containers (local + remote).
func (m *Manager) PauseSandbox(sandboxID string) error {
	sbx, err := m.getSandbox(sandboxID)
	if err != nil {
		return err
	}
	sbx.mu.Lock()
	if sbx.state == "paused" {
		sbx.mu.Unlock()
		return nil
	}
	if sbx.state != "running" {
		st := sbx.state
		sbx.mu.Unlock()
		return fmt.Errorf("cannot pause sandbox %q in state %q", sandboxID, st)
	}
	for _, mn := range sbx.nodes {
		if mn.vm != nil {
			_ = mn.vm.Pause()
		}
		if mn.ctr != nil {
			_ = mn.ctr.Pause()
		}
	}
	if m.enspPods != nil {
		for _, pod := range m.enspPods.SandboxPods(sandboxID) {
			_ = pod.Pause()
		}
	}
	remotes := make(map[string]string, len(sbx.remoteSandboxes))
	for k, v := range sbx.remoteSandboxes {
		remotes[k] = v
	}
	sbx.state = "paused"
	sbx.revision++
	sbx.mu.Unlock()

	for wName, rsbx := range remotes {
		m.mu.RLock()
		w := m.workers[wName]
		m.mu.RUnlock()
		if w != nil {
			_ = w.SimplePost(context.Background(), "/api/v1/sandboxes/"+rsbx+"/pause", nil)
		}
	}
	return nil
}

// ResumeSandbox unfreezes all QEMU vCPUs and containers (<5ms, local + remote).
func (m *Manager) ResumeSandbox(sandboxID string) error {
	sbx, err := m.getSandbox(sandboxID)
	if err != nil {
		return err
	}
	sbx.mu.Lock()
	if sbx.state == "running" {
		sbx.mu.Unlock()
		return nil
	}
	if sbx.state != "paused" {
		st := sbx.state
		sbx.mu.Unlock()
		return fmt.Errorf("cannot resume sandbox %q in state %q (use start for stopped sandboxes)", sandboxID, st)
	}
	for _, mn := range sbx.nodes {
		if mn.vm != nil {
			_ = mn.vm.Resume()
		}
		if mn.ctr != nil {
			_ = mn.ctr.Resume()
		}
	}
	if m.enspPods != nil {
		for _, pod := range m.enspPods.SandboxPods(sandboxID) {
			_ = pod.Resume()
		}
	}
	remotes := make(map[string]string, len(sbx.remoteSandboxes))
	for k, v := range sbx.remoteSandboxes {
		remotes[k] = v
	}
	sbx.state = "running"
	sbx.revision++
	sbx.mu.Unlock()

	for wName, rsbx := range remotes {
		m.mu.RLock()
		w := m.workers[wName]
		m.mu.RUnlock()
		if w != nil {
			_ = w.SimplePost(context.Background(), "/api/v1/sandboxes/"+rsbx+"/resume", nil)
		}
	}
	return nil
}

// SaveCheckpoint saves a named Episode snapshot of all QEMU nodes + current link wiring in parallel!
func (m *Manager) SaveCheckpoint(ctx context.Context, sandboxID, label string) error {
	if label == "" {
		label = "init"
	}
	sbx, err := m.getSandbox(sandboxID)
	if err != nil {
		return err
	}
	cpDir := filepath.Join(sbx.workDir, "checkpoints", label)
	_ = os.RemoveAll(cpDir)
	if err := os.MkdirAll(cpDir, 0755); err != nil {
		return err
	}

	sbx.mu.RLock()
	var qemuNodes []*managedNode
	for _, mn := range sbx.nodes {
		if mn.vm != nil {
			qemuNodes = append(qemuNodes, mn)
		}
	}
	linkSpecs := make([]LinkSpec, 0, len(sbx.links))
	for _, ml := range sbx.links {
		linkSpecs = append(linkSpecs, LinkSpec{
			ID:         ml.id,
			Type:       ml.kind,
			Endpoints:  append([]LinkEndpointRef(nil), ml.endpoints...),
			Impairment: ml.impairment,
		})
	}
	sbx.mu.RUnlock()

	var wg sync.WaitGroup
	errCh := make(chan error, len(qemuNodes))
	for _, mn := range qemuNodes {
		wg.Add(1)
		go func(node *managedNode) {
			defer wg.Done()
			if err := node.vm.SaveSnapshot(ctx, filepath.Join(cpDir, node.id)); err != nil {
				errCh <- fmt.Errorf("save %s: %w", node.id, err)
			}
		}(mn)
	}
	wg.Wait()
	close(errCh)
	if err, ok := <-errCh; ok {
		return err
	}

	// Also checkpoint shadow sandboxes on remote workers
	sbx.mu.RLock()
	remotes := make(map[string]string, len(sbx.remoteSandboxes))
	for k, v := range sbx.remoteSandboxes {
		remotes[k] = v
	}
	sbx.mu.RUnlock()
	for wName, rsbx := range remotes {
		m.mu.RLock()
		w := m.workers[wName]
		m.mu.RUnlock()
		if w != nil {
			if err := w.SimplePost(ctx, "/api/v1/sandboxes/"+rsbx+"/checkpoints", map[string]string{"label": label}); err != nil {
				return err
			}
		}
	}

	meta := checkpointMeta{
		Label:     label,
		CreatedAt: time.Now(),
		Dir:       cpDir,
		Links:     linkSpecs,
	}
	raw, _ := json.MarshalIndent(meta, "", "  ")
	_ = os.WriteFile(filepath.Join(cpDir, "checkpoint.json"), raw, 0644)

	sbx.mu.Lock()
	sbx.checkpoints[label] = meta
	sbx.revision++
	sbx.mu.Unlock()
	return nil
}

// ResetToCheckpoint rolls all QEMU nodes & link wiring back to a previously saved
// checkpoint in parallel (~0.5–1.5 seconds!).
func (m *Manager) ResetToCheckpoint(ctx context.Context, sandboxID, label string) (*TopologySnapshot, error) {
	if label == "" {
		label = "init"
	}
	sbx, err := m.getSandbox(sandboxID)
	if err != nil {
		return nil, err
	}

	sbx.mu.RLock()
	meta, ok := sbx.checkpoints[label]
	if !ok {
		sbx.mu.RUnlock()
		return nil, fmt.Errorf("checkpoint %q not found in sandbox %q", label, sandboxID)
	}
	var qemuNodes []*managedNode
	for _, mn := range sbx.nodes {
		if mn.vm != nil {
			qemuNodes = append(qemuNodes, mn)
		}
	}
	var curLinkIDs []string
	for lid := range sbx.links {
		curLinkIDs = append(curLinkIDs, lid)
	}
	sbx.mu.RUnlock()

	// Restore all VMs in parallel
	var wg sync.WaitGroup
	errCh := make(chan error, len(qemuNodes))
	for _, mn := range qemuNodes {
		wg.Add(1)
		go func(node *managedNode) {
			defer wg.Done()
			nodeSnapDir := filepath.Join(meta.Dir, node.id)
			if _, err := os.Stat(filepath.Join(nodeSnapDir, "vmstate")); err != nil {
				return
			}
			if err := node.vm.RestoreSnapshot(ctx, nodeSnapDir, false); err != nil {
				errCh <- fmt.Errorf("restore %s: %w", node.id, err)
				return
			}
			if node.hub != nil {
				node.hub.Reconnect()
			}
		}(mn)
	}
	wg.Wait()
	close(errCh)
	if err, ok := <-errCh; ok {
		return nil, err
	}

	// Also reset shadow sandboxes on remote workers
	sbx.mu.RLock()
	remotes := make(map[string]string, len(sbx.remoteSandboxes))
	for k, v := range sbx.remoteSandboxes {
		remotes[k] = v
	}
	sbx.mu.RUnlock()
	for wName, rsbx := range remotes {
		m.mu.RLock()
		w := m.workers[wName]
		m.mu.RUnlock()
		if w != nil {
			if err := w.SimplePost(ctx, "/api/v1/sandboxes/"+rsbx+"/reset", map[string]string{"label": label}); err != nil {
				return nil, err
			}
		}
	}

	// Restore exact link wiring from checkpoint
	for _, lid := range curLinkIDs {
		_ = m.DisconnectLink(sandboxID, lid)
	}
	for _, ls := range meta.Links {
		_, _ = m.ConnectLink(sandboxID, ls)
	}

	return m.GetTopology(sandboxID)
}

// ExecNode executes commands on a device via SSH (when preferred & configured),
// managed Console/Telnet FSM, `docker exec` (containers), or remote worker proxy.
func (m *Manager) ExecNode(ctx context.Context, sandboxID, nodeID string, commands []string, transport string, timeout time.Duration) ([]console.CommandResult, string, error) {
	m.touchAndWake(sandboxID)
	mn, err := m.getNode(sandboxID, nodeID)
	if err != nil {
		return nil, "", err
	}
	if mn.remoteWorker != nil {
		return mn.remoteWorker.ExecNode(ctx, mn.remoteSbxID, mn.remoteNodeID, commands, transport, int(timeout.Seconds()))
	}
	if mn.driver == "container" && mn.ctr != nil {
		results := make([]console.CommandResult, 0, len(commands))
		for _, cmd := range commands {
			t0 := time.Now()
			out, execErr := mn.ctr.Exec(ctx, cmd)
			results = append(results, console.CommandResult{
				Command:    cmd,
				Output:     strings.TrimSpace(out),
				Prompt:     "#",
				HasError:   execErr != nil,
				DurationMs: time.Since(t0).Milliseconds(),
			})
		}
		return results, "docker_exec", nil
	}
	if mn.driver != "qemu" && mn.driver != "ensp-pod" {
		return nil, "", fmt.Errorf("node %q (driver=%s) does not support command execution", nodeID, mn.driver)
	}

	profile := console.ProfileForVendor(mn.template.Vendor)
	if transport == "" {
		transport = "auto"
	}

	// SSH-first when configured and requested/auto
	if (transport == "ssh" || transport == "auto") && mn.sshAddr != "" {
		res, sshErr := console.ExecViaSSH(ctx, console.SSHConfig{
			Addr:     mn.sshAddr,
			Username: mn.sshUser,
			Password: mn.sshPass,
		}, profile, commands, timeout)
		if sshErr == nil {
			return res, "ssh", nil
		}
		if transport == "ssh" {
			return res, "ssh", sshErr
		}
		// Auto-fallback to console!
	}

	if mn.hub == nil {
		return nil, "", fmt.Errorf("console hub unavailable for %s", nodeID)
	}
	res, err := mn.hub.ExecCommands(ctx, profile, commands, timeout)
	return res, "telnet_console", err
}

// PushConfig enters configuration view, applies config lines, and commits on VRPv8/VyOS.
func (m *Manager) PushConfig(ctx context.Context, sandboxID, nodeID string, lines []string, commit bool, timeout time.Duration) ([]console.CommandResult, error) {
	m.touchAndWake(sandboxID)
	mn, err := m.getNode(sandboxID, nodeID)
	if err != nil {
		return nil, err
	}
	if mn.remoteWorker != nil {
		return mn.remoteWorker.PushConfig(ctx, mn.remoteSbxID, mn.remoteNodeID, lines, commit, int(timeout.Seconds()))
	}
	if mn.driver == "container" && mn.ctr != nil {
		res, _, err := m.ExecNode(ctx, sandboxID, nodeID, lines, "docker_exec", timeout)
		return res, err
	}
	if mn.hub == nil || mn.template == nil {
		return nil, fmt.Errorf("node %q does not support config push", nodeID)
	}
	profile := console.ProfileForVendor(mn.template.Vendor)
	return mn.hub.PushConfig(ctx, profile, lines, commit, timeout)
}

// GetConfig retrieves the running configuration of a node.
func (m *Manager) GetConfig(ctx context.Context, sandboxID, nodeID string) (string, error) {
	mn, err := m.getNode(sandboxID, nodeID)
	if err != nil {
		return "", err
	}
	if mn.remoteWorker != nil {
		return mn.remoteWorker.GetConfig(ctx, mn.remoteSbxID, mn.remoteNodeID)
	}
	vendor := "linux"
	if mn.template != nil {
		vendor = mn.template.Vendor
	}
	profile := console.ProfileForVendor(vendor)
	res, _, err := m.ExecNode(ctx, sandboxID, nodeID, []string{profile.GetConfigCmd}, "auto", 30*time.Second)
	if err != nil {
		return "", err
	}
	if len(res) == 0 {
		return "", nil
	}
	return res[0].Output, nil
}

// RawConsole runs a low-level send/expect against the QEMU serial console.
func (m *Manager) RawConsole(ctx context.Context, sandboxID, nodeID, input, expectRegex string, timeout time.Duration) (string, bool, error) {
	mn, err := m.getNode(sandboxID, nodeID)
	if err != nil {
		return "", false, err
	}
	if mn.remoteWorker != nil {
		return mn.remoteWorker.RawConsole(ctx, mn.remoteSbxID, mn.remoteNodeID, input, expectRegex, int(timeout.Milliseconds()))
	}
	if mn.hub == nil {
		return "", false, fmt.Errorf("node %q has no serial console", nodeID)
	}
	return mn.hub.RawExpect(ctx, input, expectRegex, timeout)
}

// ConsoleHub returns the underlying ConsoleHub for WebSocket streaming or log reads.
func (m *Manager) ConsoleHub(sandboxID, nodeID string) (*console.Hub, error) {
	mn, err := m.getNode(sandboxID, nodeID)
	if err != nil {
		return nil, err
	}
	if mn.hub == nil {
		return nil, fmt.Errorf("node %q has no console hub", nodeID)
	}
	return mn.hub, nil
}

func (m *Manager) getNode(sandboxID, nodeID string) (*managedNode, error) {
	sbx, err := m.getSandbox(sandboxID)
	if err != nil {
		return nil, err
	}
	sbx.mu.RLock()
	mn, ok := sbx.nodes[nodeID]
	sbx.mu.RUnlock()
	if !ok {
		return nil, fmt.Errorf("node %q not found in sandbox %q", nodeID, sandboxID)
	}
	return mn, nil
}

// GetTopology builds the real-time SSOT TopologySnapshot with live counters.
func (m *Manager) GetTopology(sandboxID string) (*TopologySnapshot, error) {
	sbx, err := m.getSandbox(sandboxID)
	if err != nil {
		return nil, err
	}

	sbx.mu.RLock()
	defer sbx.mu.RUnlock()

	nodes := make([]NodeView, 0, len(sbx.nodes))
	for _, mn := range sbx.nodes {
		nodes = append(nodes, mn.toView(sandboxID, m.tunnelIP))
	}
	sort.Slice(nodes, func(i, j int) bool { return nodes[i].ID < nodes[j].ID })

	links := make([]LinkView, 0, len(sbx.links))
	for _, ml := range sbx.links {
		var stats dataplane.LinkStats
		if ml.pod != nil {
			stats = ml.pod.LinkStats(ml.id)
		} else if m.panel != nil {
			stats, _ = m.panel.Stats(fmt.Sprintf("%s:%s", sandboxID, ml.id))
		}
		links = append(links, LinkView{
			ID:         ml.id,
			Type:       ml.kind,
			State:      ml.state,
			Endpoints:  append([]LinkEndpointRef(nil), ml.endpoints...),
			Impairment: ml.impairment,
			Stats:      stats,
		})
	}
	sort.Slice(links, func(i, j int) bool { return links[i].ID < links[j].ID })

	cps := make([]string, 0, len(sbx.checkpoints))
	for label := range sbx.checkpoints {
		cps = append(cps, label)
	}
	sort.Strings(cps)

	return &TopologySnapshot{
		SandboxID:   sbx.id,
		Name:        sbx.name,
		Description: sbx.description,
		Revision:    sbx.revision,
		Timestamp:   time.Now(),
		State:       sbx.state,
		Checkpoints: cps,
		Annotations: cloneAnnotations(sbx.annotations),
		Nodes:       nodes,
		Links:       links,
	}, nil
}

// DestroySandbox stops all nodes, tears down all links, and cleans workspace files.
// Serialized via sbx.lifecycleMu so concurrent Start/Stop/Node transitions finish
// cleanly before resources and workDir are reclaimed.
func (m *Manager) DestroySandbox(sandboxID string) error {
	sbx, err := m.getSandbox(sandboxID)
	if err != nil {
		return err
	}
	sbx.lifecycleMu.Lock()
	defer sbx.lifecycleMu.Unlock()

	m.mu.Lock()
	cur, ok := m.sandboxes[sandboxID]
	if !ok || cur != sbx {
		m.mu.Unlock()
		return fmt.Errorf("sandbox %q not found", sandboxID)
	}
	delete(m.sandboxes, sandboxID)
	m.mu.Unlock()

	sbx.mu.Lock()
	sbx.state = "destroyed"
	for lid, ml := range sbx.links {
		if (ml.worker == "local" || ml.worker == "cross_host") && m.panel != nil {
			_ = m.panel.Disconnect(fmt.Sprintf("%s:%s", sandboxID, lid))
		}
		if ml.crossLocalPort != "" && m.panel != nil {
			m.panel.UnregisterPort(ml.crossLocalPort)
		}
	}
	nodes := make([]*managedNode, 0, len(sbx.nodes))
	for _, mn := range sbx.nodes {
		if mn.remoteWorker == nil {
			nodes = append(nodes, mn)
		}
	}
	remotes := make(map[string]string, len(sbx.remoteSandboxes))
	for k, v := range sbx.remoteSandboxes {
		remotes[k] = v
	}
	sbx.nodes = nil
	sbx.links = nil
	sbx.remoteSandboxes = nil
	sbx.mu.Unlock()

	for _, mn := range nodes {
		if mn.pod != nil {
			if mn.hub != nil {
				_ = mn.hub.Close()
			}
			continue
		}
		m.destroyNodeRuntime(sandboxID, mn)
	}
	if m.enspPods != nil {
		m.enspPods.DestroySandboxPods(sandboxID)
	}
	for wName, rsbx := range remotes {
		m.mu.RLock()
		w := m.workers[wName]
		m.mu.RUnlock()
		if w != nil {
			_ = w.DestroySandbox(context.Background(), rsbx)
		}
	}
	_ = os.RemoveAll(sbx.workDir)
	return nil
}

// Shutdown gracefully stops all active sandboxes (preserving persisted overlays + state.json)
// and shuts down warm pool VMs cleanly.
func (m *Manager) Shutdown() {
	select {
	case <-m.stopReaper:
	default:
		close(m.stopReaper)
	}
	m.mu.RLock()
	ids := make([]string, 0, len(m.sandboxes))
	for id := range m.sandboxes {
		ids = append(ids, id)
	}
	m.mu.RUnlock()
	for _, id := range ids {
		_, _ = m.StopSandbox(id)
	}
	m.enspPods.Shutdown()
	m.pool.Shutdown()
}

func (mn *managedNode) resolveIface(name string) (int, error) {
	if name == "" && len(mn.ifaces) == 1 {
		return 0, nil
	}
	for i, ifc := range mn.ifaces {
		if strings.EqualFold(ifc.Name, name) || fmt.Sprintf("%d", ifc.Index) == name {
			return i, nil
		}
	}
	return -1, fmt.Errorf("interface %q not found", name)
}

func (mn *managedNode) toView(sandboxID, tunnelIP string) NodeView {
	state := "running"
	access := AccessInfo{ExecMode: "external"}
	if tunnelIP == "" {
		tunnelIP = "127.0.0.1"
	}
	tplID := mn.templateID
	if tplID == "" {
		tplID = mn.driver
	}
	vendor := mn.vendor
	if vendor == "" {
		vendor = "external"
	}
	if mn.template != nil {
		tplID = mn.template.ID
		vendor = mn.template.Vendor
	}
	worker := mn.worker
	if worker == "" {
		worker = "local"
	}
	var metaCopy map[string]string
	if len(mn.meta) > 0 {
		metaCopy = make(map[string]string, len(mn.meta)+1)
		for k, v := range mn.meta {
			metaCopy[k] = v
		}
	}

	var rssMB int64
	if mn.remoteWorker != nil {
		access = mn.remoteAccess
	} else if mn.vm != nil {
		state = mn.vm.State()
		rssMB = mn.vm.RSSMB()
		access.ExecMode = "console"
		if mn.hub != nil {
			access.Telnet = mn.hub.TelnetAddr()
			access.WSConsole = fmt.Sprintf("/api/v1/sandboxes/%s/nodes/%s/console/ws", sandboxID, mn.id)
		}
		if mn.sshAddr != "" {
			access.SSH = mn.sshAddr
			access.ExecMode = "ssh+console"
		}
		if vp := mn.vm.VNCPort(); vp >= 5900 {
			access.VNC = fmt.Sprintf("%s:%d", tunnelIP, vp)
		}
		if pfs := mn.vm.PortForwards(); len(pfs) > 0 {
			access.Forwards = make([]PortForwardView, 0, len(pfs))
			for i, pf := range pfs {
				access.Forwards = append(access.Forwards, PortForwardView{
					ID:        i + 1,
					Proto:     pf.Proto,
					HostAddr:  "0.0.0.0",
					HostPort:  pf.HostPort,
					GuestPort: pf.GuestPort,
					Endpoint:  fmt.Sprintf("%s:%d", tunnelIP, pf.HostPort),
				})
			}
		}
	} else if mn.pod != nil {
		state = mn.pod.State()
		rssMB = mn.pod.NodeRSSMB(mn.podAlias)
		access.ExecMode = "console"
		if mn.hub != nil {
			access.Telnet = mn.hub.TelnetAddr()
			access.WSConsole = fmt.Sprintf("/api/v1/sandboxes/%s/nodes/%s/console/ws", sandboxID, mn.id)
		}
		if mn.sshAddr != "" {
			access.SSH = mn.sshAddr
			access.ExecMode = "ssh+console"
		}
		if metaCopy == nil {
			metaCopy = make(map[string]string, 1)
		}
		metaCopy["pod_host_rss_mb"] = fmt.Sprintf("%d", mn.pod.HostRSSMB())
	} else if mn.ctr != nil {
		state = mn.ctr.State()
		access.ExecMode = "docker_exec"
	} else if mn.extEP != nil {
		if nc, ok := mn.extEP.(*dataplane.NatCloudPort); ok {
			if fwds, err := nc.ListForwards(); err == nil && len(fwds) > 0 {
				access.Forwards = make([]PortForwardView, 0, len(fwds))
				for _, f := range fwds {
					access.Forwards = append(access.Forwards, PortForwardView{
						ID:        f.ID,
						Proto:     f.Proto,
						HostAddr:  f.HostAddr,
						HostPort:  f.HostPort,
						GuestAddr: f.GuestAddr,
						GuestPort: f.GuestPort,
						Endpoint:  fmt.Sprintf("%s:%d", tunnelIP, f.HostPort),
					})
				}
			}
		}
	} else {
		state = "stopped"
	}

	ifacesCopy := make([]InterfaceView, len(mn.ifaces))
	copy(ifacesCopy, mn.ifaces)

	return NodeView{
		ID:         mn.id,
		Name:       mn.name,
		Template:   tplID,
		Driver:     mn.driver,
		Worker:     worker,
		Vendor:     vendor,
		SlotIdx:    mn.slotIdx,
		BootSource: mn.bootSource,
		State:      state,
		RSSMB:      rssMB,
		Access:     access,
		UI:         cloneNodeUI(mn.ui),
		Meta:       metaCopy,
		Interfaces: ifacesCopy,
	}
}
