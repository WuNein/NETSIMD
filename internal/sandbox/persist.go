package sandbox

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"net"
	"os"
	"path/filepath"
	"sort"
	"time"

	"netsim/internal/dataplane"
	"netsim/internal/runtime/qemu"
	"netsim/internal/template"
)

// PortForwardSpec configures a host->guest TCP/UDP port forward on either
// a QEMU node's OOB SLIRP NIC or a rootless nat_cloud external node.
type PortForwardSpec struct {
	Proto     string `json:"proto,omitempty"`      // "tcp" (default) or "udp"
	HostAddr  string `json:"host_addr,omitempty"`  // default "0.0.0.0"
	HostPort  int    `json:"host_port,omitempty"`  // 0 = auto-allocate free host port
	GuestAddr string `json:"guest_addr,omitempty"` // for nat_cloud (default dhcp_start e.g. 10.0.2.15)
	GuestPort int    `json:"guest_port"`           // guest port (e.g. 443, 8443, 80, 22)
}

// PortForwardView describes an active host->guest TCP/UDP port forward exposed in AccessInfo.
type PortForwardView struct {
	ID        int    `json:"id,omitempty"`
	Proto     string `json:"proto"`
	HostAddr  string `json:"host_addr"`
	HostPort  int    `json:"host_port"`
	GuestAddr string `json:"guest_addr,omitempty"`
	GuestPort int    `json:"guest_port"`
	Endpoint  string `json:"endpoint"` // e.g. "10.0.0.10:38443"
}

type persistedSandbox struct {
	ID               string         `json:"id"`
	Name             string         `json:"name"`
	Description      string         `json:"description,omitempty"`
	State            string         `json:"state"` // "running" or "stopped"
	Revision         uint64         `json:"revision,omitempty"`
	AutoPauseIdleSec int            `json:"auto_pause_idle_sec,omitempty"`
	Annotations      []Annotation   `json:"annotations,omitempty"`
	SavedAt          time.Time      `json:"saved_at"`
	Nodes            []NodeSpec     `json:"nodes,omitempty"`
	Externals        []ExternalSpec `json:"externals,omitempty"`
	Links            []LinkSpec     `json:"links,omitempty"`
}

func reserveFreePortInRange(lo, hi int) (int, error) {
	for p := lo; p <= hi; p++ {
		ln, err := net.Listen("tcp", fmt.Sprintf("0.0.0.0:%d", p))
		if err == nil {
			_ = ln.Close()
			return p, nil
		}
	}
	return 0, fmt.Errorf("no free TCP port in range %d..%d", lo, hi)
}

func reserveAnyFreePort() (int, error) {
	ln, err := net.Listen("tcp", "0.0.0.0:0")
	if err != nil {
		return 0, err
	}
	port := ln.Addr().(*net.TCPAddr).Port
	_ = ln.Close()
	return port, nil
}

func (m *Manager) resolvePortForwards(specs []PortForwardSpec) ([]qemu.PortForward, error) {
	if len(specs) == 0 {
		return nil, nil
	}
	out := make([]qemu.PortForward, 0, len(specs))
	for _, s := range specs {
		if s.GuestPort <= 0 || s.GuestPort > 65535 {
			return nil, fmt.Errorf("invalid guest_port %d", s.GuestPort)
		}
		hp := s.HostPort
		if hp == 0 {
			var err error
			hp, err = reserveAnyFreePort()
			if err != nil {
				return nil, fmt.Errorf("reserve host port for guest %d: %w", s.GuestPort, err)
			}
		}
		proto := s.Proto
		if proto == "" {
			proto = "tcp"
		}
		out = append(out, qemu.PortForward{
			Proto:     proto,
			HostPort:  hp,
			GuestPort: s.GuestPort,
		})
	}
	return out, nil
}

// saveSandboxState atomically writes <workDir>/state.json so the lab can be stopped,
// survived across netsimd restarts, and started again preserving all node overlay disks.
// Serialized per sandbox via sbx.saveMu from snapshot capture through atomic rename so
// concurrent callers never collide on temp files or regress revisions.
func (m *Manager) saveSandboxState(sbx *Sandbox) error {
	if sbx == nil || sbx.workDir == "" {
		return nil
	}
	sbx.saveMu.Lock()
	defer sbx.saveMu.Unlock()

	sbx.mu.RLock()
	if sbx.restoring {
		sbx.mu.RUnlock()
		return nil
	}
	ps := persistedSandbox{
		ID:               sbx.id,
		Name:             sbx.name,
		Description:      sbx.description,
		State:            sbx.state,
		Revision:         sbx.revision,
		AutoPauseIdleSec: sbx.autoPauseIdleSec,
		Annotations:      cloneAnnotations(sbx.annotations),
		SavedAt:          time.Now().UTC(),
	}
	nodeIDs := make([]string, 0, len(sbx.nodes))
	for id := range sbx.nodes {
		nodeIDs = append(nodeIDs, id)
	}
	sort.Strings(nodeIDs)
	for _, id := range nodeIDs {
		mn := sbx.nodes[id]
		if mn.extSpec != nil {
			extCopy := *mn.extSpec
			extCopy.ID = mn.id
			extCopy.Name = mn.name
			extCopy.UI = cloneNodeUI(mn.ui)
			// Persist active nat_cloud forwards too
			if nc, ok := mn.extEP.(*dataplane.NatCloudPort); ok {
				if fwds, err := nc.ListForwards(); err == nil && len(fwds) > 0 {
					extCopy.Forwards = make([]PortForwardSpec, 0, len(fwds))
					for _, f := range fwds {
						extCopy.Forwards = append(extCopy.Forwards, PortForwardSpec{
							Proto:     f.Proto,
							HostAddr:  f.HostAddr,
							HostPort:  f.HostPort,
							GuestAddr: f.GuestAddr,
							GuestPort: f.GuestPort,
						})
					}
				}
			}
			ps.Externals = append(ps.Externals, extCopy)
		} else if mn.nodeSpec != nil {
			nsCopy := *mn.nodeSpec
			nsCopy.ID = mn.id
			nsCopy.Name = mn.name
			nsCopy.UI = cloneNodeUI(mn.ui)
			if mn.workDir != "" {
				nsCopy.WorkDir = mn.workDir
			}
			slot := mn.slotIdx
			nsCopy.SlotIdx = &slot
			ps.Nodes = append(ps.Nodes, nsCopy)
		}
	}
	linkIDs := make([]string, 0, len(sbx.links))
	for id := range sbx.links {
		linkIDs = append(linkIDs, id)
	}
	sort.Strings(linkIDs)
	for _, id := range linkIDs {
		ml := sbx.links[id]
		eps := make([]LinkEndpointRef, len(ml.endpoints))
		copy(eps, ml.endpoints)
		ps.Links = append(ps.Links, LinkSpec{
			ID:         ml.id,
			Type:       ml.kind,
			Endpoints:  eps,
			Impairment: ml.impairment,
		})
	}
	workDir := sbx.workDir
	sbx.mu.RUnlock()

	if err := os.MkdirAll(workDir, 0755); err != nil {
		return err
	}
	raw, err := json.MarshalIndent(ps, "", "  ")
	if err != nil {
		return err
	}
	tmpFile, err := os.CreateTemp(workDir, "state.json.tmp.*")
	if err != nil {
		return err
	}
	tmpPath := tmpFile.Name()
	cleanupTmp := true
	defer func() {
		if cleanupTmp {
			_ = os.Remove(tmpPath)
		}
	}()
	if _, err := tmpFile.Write(raw); err != nil {
		_ = tmpFile.Close()
		return err
	}
	if err := tmpFile.Sync(); err != nil {
		_ = tmpFile.Close()
		return err
	}
	if err := tmpFile.Close(); err != nil {
		return err
	}
	dst := filepath.Join(workDir, "state.json")
	if err := os.Rename(tmpPath, dst); err != nil {
		return err
	}
	cleanupTmp = false
	return nil
}

// loadPersistedSandboxes scans <dataDir>/sandboxes/*/state.json at startup and
// registers saved labs in "stopped" state so they can be started via POST /start.
func (m *Manager) loadPersistedSandboxes() {
	root := filepath.Join(m.dataDir, "sandboxes")
	entries, err := os.ReadDir(root)
	if err != nil {
		return
	}
	loaded := 0
	for _, ent := range entries {
		if !ent.IsDir() {
			continue
		}
		statePath := filepath.Join(root, ent.Name(), "state.json")
		raw, err := os.ReadFile(statePath)
		if err != nil {
			continue
		}
		var ps persistedSandbox
		if err := json.Unmarshal(raw, &ps); err != nil || ps.ID == "" {
			continue
		}
		sbx := &Sandbox{
			id:               ps.ID,
			name:             ps.Name,
			description:      ps.Description,
			workDir:          filepath.Join(root, ent.Name()),
			state:            "stopped",
			revision:         1,
			annotations:      cloneAnnotations(ps.Annotations),
			nodes:            make(map[string]*managedNode),
			links:            make(map[string]*managedLink),
			usedSlots:        make(map[string]map[uint8]bool),
			checkpoints:      make(map[string]checkpointMeta),
			remoteSandboxes:  make(map[string]string),
			autoPauseIdleSec: ps.AutoPauseIdleSec,
			lastActive:       ps.SavedAt,
		}
		for i := range ps.Nodes {
			ns := ps.Nodes[i]
			nid := ns.ID
			if nid == "" {
				nid = ns.Name
			}
			var slot uint8
			if ns.SlotIdx != nil {
				slot = *ns.SlotIdx
			}
			var tpl *template.Template
			vendor := "unknown"
			driver := ns.Driver
			if m.templates != nil {
				if t, ok := m.templates.Get(ns.Template); ok {
					tpl = t
					vendor = t.Vendor
					if driver == "" || driver == "auto" {
						driver = t.Type
					}
				}
			}
			if driver == "" {
				driver = "qemu"
			}
			nsCopy := ns
			nsCopy.UI = cloneNodeUI(ns.UI)
			nodeWorkDir := ns.WorkDir
			if nodeWorkDir == "" {
				nodeWorkDir = filepath.Join(sbx.workDir, "nodes", nid)
			}
			worker := ns.Worker
			if worker == "" {
				worker = "local"
			}
			sbx.nodes[nid] = &managedNode{
				id:         nid,
				name:       ns.Name,
				template:   tpl,
				templateID: ns.Template,
				vendor:     vendor,
				driver:     driver,
				worker:     worker,
				slotIdx:    slot,
				bootSource: "persisted",
				workDir:    nodeWorkDir,
				ui:         cloneNodeUI(ns.UI),
				nodeSpec:   &nsCopy,
			}
			if sbx.usedSlots[ns.Template] == nil {
				sbx.usedSlots[ns.Template] = make(map[uint8]bool)
			}
			sbx.usedSlots[ns.Template][slot] = true
		}
		for i := range ps.Externals {
			ext := ps.Externals[i]
			nid := ext.ID
			if nid == "" {
				nid = ext.Name
			}
			extCopy := ext
			extCopy.UI = cloneNodeUI(ext.UI)
			sbx.nodes[nid] = &managedNode{
				id:         nid,
				name:       ext.Name,
				driver:     ext.Kind,
				worker:     "local",
				bootSource: "external",
				ui:         cloneNodeUI(ext.UI),
				extSpec:    &extCopy,
				ifaces: []InterfaceView{
					{Index: 0, Name: "ext0", PortID: fmt.Sprintf("%s-%s:0", ps.ID, nid), Carrier: "down"},
				},
			}
		}
		for _, ls := range ps.Links {
			lt := ls.Type
			if lt == "" {
				lt = "p2p"
			}
			sbx.links[ls.ID] = &managedLink{
				id:         ls.ID,
				kind:       lt,
				endpoints:  ls.Endpoints,
				impairment: ls.Impairment,
				state:      "down",
				worker:     "local",
			}
		}
		m.mu.Lock()
		m.sandboxes[ps.ID] = sbx
		m.mu.Unlock()
		loaded++
	}
	if loaded > 0 {
		log.Printf("[netsimd] reloaded %d persisted sandbox(es) in stopped state (call POST /api/v1/sandboxes/{id}/start to boot)", loaded)
	}
}

// StopSandbox gracefully shuts down all running VMs/containers/pods/externals in the sandbox
// while preserving node overlay disks and state.json on disk for later StartSandbox.
// Serialized per sandbox via sbx.lifecycleMu so concurrent stop/start/destroy calls never race.
func (m *Manager) StopSandbox(sandboxID string) (*TopologySnapshot, error) {
	sbx, err := m.getSandbox(sandboxID)
	if err != nil {
		return nil, err
	}
	sbx.lifecycleMu.Lock()
	defer sbx.lifecycleMu.Unlock()

	sbx.mu.RLock()
	curState := sbx.state
	sbx.mu.RUnlock()
	if curState == "destroyed" {
		return nil, fmt.Errorf("sandbox %q not found", sandboxID)
	}
	if curState == "stopped" {
		return m.GetTopology(sandboxID)
	}

	// Capture latest state (including active nat_cloud forwards) before tearing down runtime handles
	_ = m.saveSandboxState(sbx)

	sbx.mu.Lock()
	for lid, ml := range sbx.links {
		if (ml.worker == "local" || ml.worker == "cross_host") && m.panel != nil {
			_ = m.panel.Disconnect(fmt.Sprintf("%s:%s", sandboxID, lid))
		}
		if ml.crossLocalPort != "" && m.panel != nil {
			m.panel.UnregisterPort(ml.crossLocalPort)
			ml.crossLocalPort = ""
		}
		ml.pod = nil
		ml.podExtTrunks = nil
		ml.state = "down"
	}
	nodes := make([]*managedNode, 0, len(sbx.nodes))
	for _, mn := range sbx.nodes {
		nodes = append(nodes, mn)
	}
	remotes := make(map[string]string, len(sbx.remoteSandboxes))
	for k, v := range sbx.remoteSandboxes {
		remotes[k] = v
	}
	sbx.remoteSandboxes = make(map[string]string)
	sbx.mu.Unlock()

	for _, mn := range nodes {
		m.stopNodeRuntimePreserveDisk(sandboxID, mn)
		sbx.mu.Lock()
		mn.vm = nil
		mn.hub = nil
		mn.ctr = nil
		mn.pod = nil
		mn.podAlias = ""
		mn.extEP = nil
		mn.remoteWorker = nil
		for i := range mn.ifaces {
			mn.ifaces[i].Carrier = "down"
		}
		sbx.mu.Unlock()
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

	sbx.mu.Lock()
	sbx.state = "stopped"
	sbx.autoPaused = false
	sbx.revision++
	sbx.mu.Unlock()
	if err := m.saveSandboxState(sbx); err != nil {
		return nil, fmt.Errorf("persist stopped state for %s: %w", sandboxID, err)
	}

	return m.GetTopology(sandboxID)
}

func (m *Manager) stopNodeRuntimePreserveDisk(sandboxID string, mn *managedNode) {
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
	if m.panel != nil {
		for _, ifc := range mn.ifaces {
			m.panel.UnregisterPort(ifc.PortID)
		}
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
}

// isStandaloneQemuNode reports whether a NodeSpec runs as a local standalone QEMU VM
// whose persistent overlay disks live under workDir (as opposed to ephemeral containers,
// shared ensp-pod containers, or remote worker nodes).
func (m *Manager) isStandaloneQemuNode(ns NodeSpec) bool {
	if ns.Worker != "" && ns.Worker != "local" && ns.Worker != "auto" {
		return false
	}
	if ns.Driver == "container" || ns.Driver == "ensp-pod" {
		return false
	}
	if m.templates != nil {
		if tpl, ok := m.templates.Get(ns.Template); ok {
			if tpl.Type == "container" {
				return false
			}
			if tpl.IsENSPPro() && ns.Driver != "qemu" {
				return false
			}
		}
	}
	return true
}

// teardownLiveResources stops any currently spawned runtimes/links/pods/remotes in sbx
// without touching state.json or deleting persisted node overlay disks.
func (m *Manager) teardownLiveResources(sandboxID string, sbx *Sandbox) {
	sbx.mu.Lock()
	for lid, ml := range sbx.links {
		if ml.worker == "local" || ml.worker == "cross_host" {
			if m.panel != nil {
				_ = m.panel.Disconnect(fmt.Sprintf("%s:%s", sandboxID, lid))
			}
		}
		if ml.crossLocalPort != "" && m.panel != nil {
			m.panel.UnregisterPort(ml.crossLocalPort)
			ml.crossLocalPort = ""
		}
	}
	nodes := make([]*managedNode, 0, len(sbx.nodes))
	for _, mn := range sbx.nodes {
		nodes = append(nodes, mn)
	}
	remotes := make(map[string]string, len(sbx.remoteSandboxes))
	for k, v := range sbx.remoteSandboxes {
		remotes[k] = v
	}
	sbx.mu.Unlock()

	for _, mn := range nodes {
		m.stopNodeRuntimePreserveDisk(sandboxID, mn)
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
}

// StartSandbox boots a previously stopped (or reloaded) sandbox, reusing preserved
// qcow2 overlay disks on standalone QEMU nodes and re-wiring all persisted links.
// Serialized per sandbox via sbx.lifecycleMu so concurrent starts are strictly idempotent
// (at most one start transition). Failure at any stage rolls back ONLY resources spawned
// in this attempt and leaves the original on-disk state.json completely intact.
func (m *Manager) StartSandbox(ctx context.Context, sandboxID string) (*TopologySnapshot, error) {
	sbx, err := m.getSandbox(sandboxID)
	if err != nil {
		return nil, err
	}
	sbx.lifecycleMu.Lock()
	defer sbx.lifecycleMu.Unlock()

	sbx.mu.RLock()
	curState := sbx.state
	statePath := filepath.Join(sbx.workDir, "state.json")
	sbx.mu.RUnlock()

	if curState == "destroyed" {
		return nil, fmt.Errorf("sandbox %q not found", sandboxID)
	}
	if curState == "running" {
		return m.GetTopology(sandboxID)
	}
	if curState == "paused" {
		if err := m.ResumeSandbox(sandboxID); err != nil {
			return nil, err
		}
		return m.GetTopology(sandboxID)
	}

	raw, err := os.ReadFile(statePath)
	if err != nil {
		return nil, fmt.Errorf("read persisted state for %s: %w", sandboxID, err)
	}
	var ps persistedSandbox
	if err := json.Unmarshal(raw, &ps); err != nil {
		return nil, fmt.Errorf("parse persisted state for %s: %w", sandboxID, err)
	}

	// Snapshot previous stopped state and enable restoring guard so midway
	// AddNode/AddExternal/ConnectLink calls never overwrite state.json on disk.
	sbx.mu.Lock()
	prevNodes := sbx.nodes
	prevLinks := sbx.links
	prevUsedSlots := sbx.usedSlots
	prevRemotes := sbx.remoteSandboxes
	prevDesc := sbx.description
	prevAnns := sbx.annotations
	prevState := sbx.state

	sbx.restoring = true
	sbx.description = ps.Description
	sbx.annotations = cloneAnnotations(ps.Annotations)
	sbx.nodes = make(map[string]*managedNode)
	sbx.links = make(map[string]*managedLink)
	sbx.usedSlots = make(map[string]map[uint8]bool)
	sbx.remoteSandboxes = make(map[string]string)
	sbx.state = "starting"
	sbx.lastActive = time.Now()
	sbx.mu.Unlock()

	rollback := func() {
		m.teardownLiveResources(sandboxID, sbx)
		sbx.mu.Lock()
		sbx.nodes = prevNodes
		sbx.links = prevLinks
		sbx.usedSlots = prevUsedSlots
		sbx.remoteSandboxes = prevRemotes
		sbx.description = prevDesc
		sbx.annotations = prevAnns
		sbx.state = prevState
		sbx.restoring = false
		sbx.mu.Unlock()
	}

	// Re-spawn nodes, reusing persisted qcow2 overlays ONLY for local standalone QEMU nodes
	// whose overlay disks actually exist (including warm-pool claimed WorkDirs). Ephemeral
	// drivers (container / ensp-pod) keep ReuseOverlays=false so startup_config re-applies cleanly.
	for _, ns := range ps.Nodes {
		nid := ns.ID
		if nid == "" {
			nid = ns.Name
		}
		nodeWorkDir := ns.WorkDir
		if nodeWorkDir == "" {
			nodeWorkDir = filepath.Join(sbx.workDir, "nodes", nid)
		}
		if m.isStandaloneQemuNode(ns) && hasOverlayDisks(nodeWorkDir) {
			ns.WorkDir = nodeWorkDir
			ns.ReuseOverlays = true
			f := false
			ns.FastBoot = &f
		} else {
			ns.ReuseOverlays = false
		}
		if _, err := m.AddNode(ctx, sandboxID, ns); err != nil {
			rollback()
			return nil, fmt.Errorf("restart node %s: %w", ns.Name, err)
		}
	}
	for _, ext := range ps.Externals {
		if _, err := m.AddExternal(sandboxID, ext); err != nil {
			rollback()
			return nil, fmt.Errorf("restart external %s: %w", ext.Name, err)
		}
	}
	for _, ls := range ps.Links {
		if _, err := m.ConnectLink(sandboxID, ls); err != nil {
			rollback()
			return nil, fmt.Errorf("reconnect link %s: %w", ls.ID, err)
		}
	}

	sbx.mu.Lock()
	sbx.restoring = false
	sbx.state = "running"
	sbx.lastActive = time.Now()
	sbx.revision++
	sbx.mu.Unlock()
	if err := m.saveSandboxState(sbx); err != nil {
		return nil, fmt.Errorf("save started state for %s: %w", sandboxID, err)
	}
	return m.GetTopology(sandboxID)
}

// AddPortForward adds a live host->guest TCP/UDP port forward on a nat_cloud node.
func (m *Manager) AddPortForward(sandboxID, nodeID string, spec PortForwardSpec) (*PortForwardView, error) {
	sbx, err := m.getSandbox(sandboxID)
	if err != nil {
		return nil, err
	}
	sbx.mu.RLock()
	mn, ok := sbx.nodes[nodeID]
	sbx.mu.RUnlock()
	if !ok {
		return nil, fmt.Errorf("node %q not found", nodeID)
	}
	nc, ok := mn.extEP.(*dataplane.NatCloudPort)
	if !ok || nc == nil {
		return nil, fmt.Errorf("node %q (driver=%s) does not support live port forwards (attach a nat_cloud node or configure port_forwards on QEMU node creation)", nodeID, mn.driver)
	}
	entry, err := nc.AddForward(spec.Proto, spec.HostAddr, spec.HostPort, spec.GuestAddr, spec.GuestPort)
	if err != nil {
		return nil, err
	}
	sbx.mu.Lock()
	if mn.extSpec != nil {
		if fwds, ferr := nc.ListForwards(); ferr == nil {
			mn.extSpec.Forwards = make([]PortForwardSpec, 0, len(fwds))
			for _, f := range fwds {
				mn.extSpec.Forwards = append(mn.extSpec.Forwards, PortForwardSpec{
					Proto:     f.Proto,
					HostAddr:  f.HostAddr,
					HostPort:  f.HostPort,
					GuestAddr: f.GuestAddr,
					GuestPort: f.GuestPort,
				})
			}
		}
	}
	sbx.mu.Unlock()
	if err := m.saveSandboxState(sbx); err != nil {
		return nil, fmt.Errorf("persist forward on %s/%s: %w", sandboxID, nodeID, err)
	}
	return &PortForwardView{
		ID:        entry.ID,
		Proto:     entry.Proto,
		HostAddr:  entry.HostAddr,
		HostPort:  entry.HostPort,
		GuestAddr: entry.GuestAddr,
		GuestPort: entry.GuestPort,
		Endpoint:  fmt.Sprintf("%s:%d", m.tunnelIP, entry.HostPort),
	}, nil
}

// RemovePortForward removes a live port forward on a nat_cloud node by ID.
func (m *Manager) RemovePortForward(sandboxID, nodeID string, fwdID int) error {
	sbx, err := m.getSandbox(sandboxID)
	if err != nil {
		return err
	}
	sbx.mu.RLock()
	mn, ok := sbx.nodes[nodeID]
	sbx.mu.RUnlock()
	if !ok {
		return fmt.Errorf("node %q not found", nodeID)
	}
	nc, ok := mn.extEP.(*dataplane.NatCloudPort)
	if !ok || nc == nil {
		return fmt.Errorf("node %q is not a running nat_cloud", nodeID)
	}
	if err := nc.RemoveForward(fwdID); err != nil {
		return err
	}
	sbx.mu.Lock()
	if mn.extSpec != nil {
		if fwds, ferr := nc.ListForwards(); ferr == nil {
			mn.extSpec.Forwards = make([]PortForwardSpec, 0, len(fwds))
			for _, f := range fwds {
				mn.extSpec.Forwards = append(mn.extSpec.Forwards, PortForwardSpec{
					Proto:     f.Proto,
					HostAddr:  f.HostAddr,
					HostPort:  f.HostPort,
					GuestAddr: f.GuestAddr,
					GuestPort: f.GuestPort,
				})
			}
		}
	}
	sbx.mu.Unlock()
	if err := m.saveSandboxState(sbx); err != nil {
		return fmt.Errorf("persist forward removal on %s/%s: %w", sandboxID, nodeID, err)
	}
	return nil
}

// ListPortForwards returns active port forwards for a nat_cloud or QEMU node.
func (m *Manager) ListPortForwards(sandboxID, nodeID string) ([]PortForwardView, error) {
	sbx, err := m.getSandbox(sandboxID)
	if err != nil {
		return nil, err
	}
	sbx.mu.RLock()
	mn, ok := sbx.nodes[nodeID]
	sbx.mu.RUnlock()
	if !ok {
		return nil, fmt.Errorf("node %q not found", nodeID)
	}
	if nc, ok := mn.extEP.(*dataplane.NatCloudPort); ok && nc != nil {
		entries, err := nc.ListForwards()
		if err != nil {
			return nil, err
		}
		out := make([]PortForwardView, 0, len(entries))
		for _, e := range entries {
			out = append(out, PortForwardView{
				ID:        e.ID,
				Proto:     e.Proto,
				HostAddr:  e.HostAddr,
				HostPort:  e.HostPort,
				GuestAddr: e.GuestAddr,
				GuestPort: e.GuestPort,
				Endpoint:  fmt.Sprintf("%s:%d", m.tunnelIP, e.HostPort),
			})
		}
		return out, nil
	}
	if mn.vm != nil {
		pfs := mn.vm.PortForwards()
		out := make([]PortForwardView, 0, len(pfs))
		for i, pf := range pfs {
			out = append(out, PortForwardView{
				ID:        i + 1,
				Proto:     pf.Proto,
				HostAddr:  "0.0.0.0",
				HostPort:  pf.HostPort,
				GuestPort: pf.GuestPort,
				Endpoint:  fmt.Sprintf("%s:%d", m.tunnelIP, pf.HostPort),
			})
		}
		return out, nil
	}
	return []PortForwardView{}, nil
}
