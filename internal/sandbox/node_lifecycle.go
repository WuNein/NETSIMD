package sandbox

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

func (mn *managedNode) isRunning() bool {
	if mn == nil {
		return false
	}
	return mn.vm != nil || mn.ctr != nil || mn.pod != nil || mn.extEP != nil || mn.remoteWorker != nil
}

func hasOverlayDisks(workDir string) bool {
	if workDir == "" {
		return false
	}
	entries, err := os.ReadDir(workDir)
	if err != nil {
		return false
	}
	for _, e := range entries {
		if !e.IsDir() && strings.HasSuffix(strings.ToLower(e.Name()), ".qcow2") {
			return true
		}
	}
	return false
}

// StopNode stops a single node's runtime while preserving its workDir / overlay disks
// and keeping its link records in "down" state so StartNode can seamlessly re-attach them.
func (m *Manager) StopNode(sandboxID, nodeID string) (*NodeView, error) {
	sbx, err := m.getSandbox(sandboxID)
	if err != nil {
		return nil, err
	}
	sbx.lifecycleMu.Lock()
	defer sbx.lifecycleMu.Unlock()
	return m.stopNodeLocked(sbx, sandboxID, nodeID)
}

func (m *Manager) stopNodeLocked(sbx *Sandbox, sandboxID, nodeID string) (*NodeView, error) {
	sbx.mu.RLock()
	if sbx.state == "destroyed" {
		sbx.mu.RUnlock()
		return nil, fmt.Errorf("sandbox %q not found", sandboxID)
	}
	mn, ok := sbx.nodes[nodeID]
	if !ok {
		sbx.mu.RUnlock()
		return nil, fmt.Errorf("node %q not found in sandbox %q", nodeID, sandboxID)
	}
	if !mn.isRunning() {
		v := mn.toView(sandboxID, m.tunnelIP)
		sbx.mu.RUnlock()
		return &v, nil
	}

	// Collect all active links touching this node so we can cleanly tear down PatchPanel/pod wiring
	// while keeping the link metadata preserved as "down".
	var touching []*managedLink
	for _, ml := range sbx.links {
		for _, ep := range ml.endpoints {
			if ep.NodeID == nodeID {
				touching = append(touching, ml)
				break
			}
		}
	}
	sbx.mu.RUnlock()

	// Snapshot active state (e.g., nat_cloud forwards) before tearing down runtime
	_ = m.saveSandboxState(sbx)

	type savedLink struct {
		id         string
		kind       string
		endpoints  []LinkEndpointRef
		impairment LinkSpec
	}
	saved := make([]LinkSpec, 0, len(touching))
	for _, ml := range touching {
		eps := make([]LinkEndpointRef, len(ml.endpoints))
		for i, ep := range ml.endpoints {
			eps[i] = LinkEndpointRef{NodeID: ep.NodeID, Interface: ep.Interface}
		}
		saved = append(saved, LinkSpec{
			ID:         ml.id,
			Type:       ml.kind,
			Endpoints:  eps,
			Impairment: ml.impairment,
		})
		_ = m.DisconnectLink(sandboxID, ml.id)
	}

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
		mn.ifaces[i].LinkID = ""
	}
	// Restore link records in "down" state so StartNode / StartSandbox preserves wiring
	for _, ls := range saved {
		if _, exists := sbx.links[ls.ID]; !exists {
			sbx.links[ls.ID] = &managedLink{
				id:         ls.ID,
				kind:       ls.Type,
				endpoints:  ls.Endpoints,
				impairment: ls.Impairment,
				state:      "down",
				worker:     "local",
			}
		}
	}
	sbx.revision++
	view := mn.toView(sandboxID, m.tunnelIP)
	sbx.mu.Unlock()

	if err := m.saveSandboxState(sbx); err != nil {
		return nil, fmt.Errorf("persist stopped node %s/%s: %w", sandboxID, nodeID, err)
	}
	return &view, nil
}

// StartNode boots a single stopped node (reusing its preserved overlay disks if present)
// and automatically re-connects all saved links whose peer endpoints are currently running.
func (m *Manager) StartNode(ctx context.Context, sandboxID, nodeID string) (*NodeView, error) {
	sbx, err := m.getSandbox(sandboxID)
	if err != nil {
		return nil, err
	}
	sbx.lifecycleMu.Lock()
	defer sbx.lifecycleMu.Unlock()
	return m.startNodeLocked(ctx, sbx, sandboxID, nodeID)
}

func (m *Manager) startNodeLocked(ctx context.Context, sbx *Sandbox, sandboxID, nodeID string) (*NodeView, error) {
	sbx.mu.Lock()
	if sbx.state == "destroyed" {
		sbx.mu.Unlock()
		return nil, fmt.Errorf("sandbox %q not found", sandboxID)
	}
	mn, ok := sbx.nodes[nodeID]
	if !ok {
		sbx.mu.Unlock()
		return nil, fmt.Errorf("node %q not found in sandbox %q", nodeID, sandboxID)
	}
	if mn.isRunning() {
		v := mn.toView(sandboxID, m.tunnelIP)
		sbx.mu.Unlock()
		return &v, nil
	}

	// Capture saved specs and touching links before removing placeholder record
	var nodeSpecCopy *NodeSpec
	var extSpecCopy *ExternalSpec
	if mn.nodeSpec != nil {
		cp := *mn.nodeSpec
		cp.ID = mn.id
		cp.Name = mn.name
		cp.UI = cloneNodeUI(mn.ui)
		slot := mn.slotIdx
		cp.SlotIdx = &slot
		nodeSpecCopy = &cp
	} else if mn.extSpec != nil {
		cp := *mn.extSpec
		cp.ID = mn.id
		cp.Name = mn.name
		cp.UI = cloneNodeUI(mn.ui)
		extSpecCopy = &cp
	} else {
		sbx.mu.Unlock()
		return nil, fmt.Errorf("node %q has no persisted spec to restart", nodeID)
	}

	var touchingLinks []LinkSpec
	for _, ml := range sbx.links {
		touches := false
		for _, ep := range ml.endpoints {
			if ep.NodeID == nodeID {
				touches = true
				break
			}
		}
		if touches {
			eps := make([]LinkEndpointRef, len(ml.endpoints))
			for i, ep := range ml.endpoints {
				eps[i] = LinkEndpointRef{NodeID: ep.NodeID, Interface: ep.Interface}
			}
			touchingLinks = append(touchingLinks, LinkSpec{
				ID:         ml.id,
				Type:       ml.kind,
				Endpoints:  eps,
				Impairment: ml.impairment,
			})
		}
	}

	// Temporarily remove stopped placeholder & release slot reservation so AddNode/AddExternal can re-spawn cleanly
	delete(sbx.nodes, nodeID)
	if mn.templateID != "" && sbx.usedSlots[mn.templateID] != nil {
		delete(sbx.usedSlots[mn.templateID], mn.slotIdx)
	} else if mn.template != nil && sbx.usedSlots[mn.template.ID] != nil {
		delete(sbx.usedSlots[mn.template.ID], mn.slotIdx)
	}
	sbx.mu.Unlock()

	var view *NodeView
	var err error
	if extSpecCopy != nil {
		view, err = m.AddExternal(sandboxID, *extSpecCopy)
	} else {
		nodeWorkDir := mn.workDir
		if nodeWorkDir == "" {
			nodeWorkDir = nodeSpecCopy.WorkDir
		}
		if nodeWorkDir == "" {
			nodeWorkDir = filepath.Join(sbx.workDir, "nodes", nodeID)
		}
		if m.isStandaloneQemuNode(*nodeSpecCopy) && hasOverlayDisks(nodeWorkDir) {
			nodeSpecCopy.WorkDir = nodeWorkDir
			nodeSpecCopy.ReuseOverlays = true
			f := false
			nodeSpecCopy.FastBoot = &f
		} else {
			nodeSpecCopy.ReuseOverlays = false
		}
		view, err = m.AddNode(ctx, sandboxID, *nodeSpecCopy)
	}
	if err != nil {
		// Restore placeholder so the stopped node isn't lost on transient failure
		sbx.mu.Lock()
		sbx.nodes[nodeID] = mn
		if mn.templateID != "" {
			if sbx.usedSlots[mn.templateID] == nil {
				sbx.usedSlots[mn.templateID] = make(map[uint8]bool)
			}
			sbx.usedSlots[mn.templateID][mn.slotIdx] = true
		}
		sbx.mu.Unlock()
		return nil, fmt.Errorf("start node %s: %w", nodeID, err)
	}

	// Re-connect any saved links whose endpoints are all currently running
	for _, ls := range touchingLinks {
		sbx.mu.RLock()
		allRunning := true
		for _, ep := range ls.Endpoints {
			peer, exists := sbx.nodes[ep.NodeID]
			if !exists || !peer.isRunning() {
				allRunning = false
				break
			}
		}
		sbx.mu.RUnlock()
		if !allRunning {
			continue
		}
		sbx.mu.Lock()
		if existing, exists := sbx.links[ls.ID]; exists && existing.state == "down" {
			delete(sbx.links, ls.ID)
		}
		sbx.mu.Unlock()
		if _, lerr := m.ConnectLink(sandboxID, ls); lerr != nil {
			// Preserve down record if reconnect fails
			sbx.mu.Lock()
			if _, exists := sbx.links[ls.ID]; !exists {
				sbx.links[ls.ID] = &managedLink{
					id:         ls.ID,
					kind:       ls.Type,
					endpoints:  ls.Endpoints,
					impairment: ls.Impairment,
					state:      "down",
					worker:     "local",
				}
			}
			sbx.mu.Unlock()
		}
	}

	sbx.mu.Lock()
	if sbx.state == "stopped" {
		sbx.state = "running"
	}
	sbx.lastActive = time.Now()
	sbx.revision++
	if refreshed, ok := sbx.nodes[nodeID]; ok {
		v := refreshed.toView(sandboxID, m.tunnelIP)
		view = &v
	}
	sbx.mu.Unlock()

	if err := m.saveSandboxState(sbx); err != nil {
		return nil, fmt.Errorf("persist started node %s/%s: %w", sandboxID, nodeID, err)
	}
	return view, nil
}

// WipeNode factory-resets a single node: stops it, deletes its preserved overlay disks/workdir,
// and optionally immediately reboots it fresh (re-applying startup_config if configured).
func (m *Manager) WipeNode(ctx context.Context, sandboxID, nodeID string, restart bool) (*NodeView, error) {
	sbx, err := m.getSandbox(sandboxID)
	if err != nil {
		return nil, err
	}
	sbx.lifecycleMu.Lock()
	defer sbx.lifecycleMu.Unlock()

	view, err := m.stopNodeLocked(sbx, sandboxID, nodeID)
	if err != nil {
		return nil, err
	}

	sbx.mu.Lock()
	mn, ok := sbx.nodes[nodeID]
	if !ok {
		sbx.mu.Unlock()
		return nil, fmt.Errorf("node %q not found in sandbox %q", nodeID, sandboxID)
	}
	nodeDir := mn.workDir
	if nodeDir == "" && sbx.workDir != "" {
		if mn.extSpec != nil {
			nodeDir = filepath.Join(sbx.workDir, "externals", nodeID)
		} else {
			nodeDir = filepath.Join(sbx.workDir, "nodes", nodeID)
		}
	}
	sbx.revision++
	sbx.mu.Unlock()

	if nodeDir != "" {
		if err := os.RemoveAll(nodeDir); err != nil {
			return nil, fmt.Errorf("wipe workDir %s: %w", nodeDir, err)
		}
	}

	if err := m.saveSandboxState(sbx); err != nil {
		return nil, fmt.Errorf("persist wiped node %s/%s: %w", sandboxID, nodeID, err)
	}
	if restart {
		return m.startNodeLocked(ctx, sbx, sandboxID, nodeID)
	}
	return view, nil
}
