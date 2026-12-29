package sandbox

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"

	"netsim/internal/dataplane"
	"netsim/internal/runtime/ensppod"
	"netsim/internal/template"
)

func TestStartSandboxFailurePreservesPersistedState(t *testing.T) {
	d := t.TempDir()
	p := dataplane.NewPatchPanel()
	m := &Manager{
		dataDir:   d,
		panel:     p,
		enspPods:  ensppod.NewManager(d, p),
		templates: &template.Registry{},
		sandboxes: map[string]*Sandbox{},
	}

	dir := filepath.Join(d, "sandboxes", "demo")
	if err := os.MkdirAll(dir, 0755); err != nil {
		t.Fatal(err)
	}
	ps := persistedSandbox{
		ID:          "demo",
		Name:        "HCIE-Demo",
		Description: "Must survive failed restart",
		State:       "stopped",
		Nodes: []NodeSpec{
			{ID: "A", Name: "A", Worker: "local", Template: "missing"},
			{ID: "B", Name: "B", Worker: "local", Template: "other"},
		},
		Links: []LinkSpec{
			{ID: "L1", Type: "p2p", Endpoints: []LinkEndpointRef{{NodeID: "A", Interface: "GE0/0/0"}, {NodeID: "B", Interface: "GE0/0/0"}}},
		},
	}
	raw, err := json.MarshalIndent(ps, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "state.json")
	if err := os.WriteFile(path, raw, 0644); err != nil {
		t.Fatal(err)
	}

	m.loadPersistedSandboxes()

	if _, err := m.StartSandbox(context.Background(), "demo"); err == nil {
		t.Fatalf("expected StartSandbox to fail on missing template")
	}

	// Verify on-disk state.json is completely intact
	afterRaw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var after persistedSandbox
	if err := json.Unmarshal(afterRaw, &after); err != nil {
		t.Fatalf("state.json corrupted after failed start: %v", err)
	}
	if len(after.Nodes) != 2 || len(after.Links) != 1 || after.Description != "Must survive failed restart" {
		t.Fatalf("state.json regressed after failed start: %+v", after)
	}

	// Verify in-memory stopped state was also cleanly rolled back so retry is possible
	topo, err := m.GetTopology("demo")
	if err != nil {
		t.Fatalf("GetTopology failed after rollback: %v", err)
	}
	if topo.State != "stopped" || len(topo.Nodes) != 2 || len(topo.Links) != 1 {
		t.Fatalf("in-memory sandbox state not rolled back cleanly: state=%s nodes=%d links=%d", topo.State, len(topo.Nodes), len(topo.Links))
	}
}

func TestStartSandboxMidwayLinkFailureRollsBack(t *testing.T) {
	d := t.TempDir()
	p := dataplane.NewPatchPanel()
	m := &Manager{
		dataDir:   d,
		panel:     p,
		enspPods:  ensppod.NewManager(d, p),
		templates: &template.Registry{},
		sandboxes: map[string]*Sandbox{},
	}
	dir := filepath.Join(d, "sandboxes", "midfail")
	if err := os.MkdirAll(dir, 0755); err != nil {
		t.Fatal(err)
	}
	// External node succeeds (nat_cloud/remote_udp), then link referencing missing node fails!
	ps := persistedSandbox{
		ID:    "midfail",
		Name:  "MidwayFail",
		State: "stopped",
		Externals: []ExternalSpec{
			{ID: "U1", Name: "U1", Kind: "remote_udp", ListenAddr: "127.0.0.1:0", PeerAddr: "127.0.0.1:59999"},
		},
		Links: []LinkSpec{
			{ID: "L1", Type: "p2p", Endpoints: []LinkEndpointRef{{NodeID: "U1", Interface: "ext0"}, {NodeID: "NO_SUCH_NODE", Interface: "eth0"}}},
		},
	}
	raw, _ := json.MarshalIndent(ps, "", "  ")
	path := filepath.Join(dir, "state.json")
	if err := os.WriteFile(path, raw, 0644); err != nil {
		t.Fatal(err)
	}

	m.loadPersistedSandboxes()
	if _, err := m.StartSandbox(context.Background(), "midfail"); err == nil {
		t.Fatalf("expected StartSandbox to fail on broken link")
	}

	afterRaw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var after persistedSandbox
	if err := json.Unmarshal(afterRaw, &after); err != nil {
		t.Fatal(err)
	}
	if len(after.Externals) != 1 || len(after.Links) != 1 {
		t.Fatalf("state.json lost externals/links on midway rollback: %+v", after)
	}
	topo, err := m.GetTopology("midfail")
	if err != nil || topo.State != "stopped" || len(topo.Nodes) != 1 || len(topo.Links) != 1 {
		t.Fatalf("unexpected post-rollback topology: err=%v topo=%+v", err, topo)
	}
}

func TestConcurrentSaveSandboxStateSerializedAndMonotonic(t *testing.T) {
	m := &Manager{}
	workDir := t.TempDir()
	s := &Sandbox{
		id:      "concurrent-save",
		name:    "SaveTest",
		workDir: workDir,
		state:   "running",
		nodes:   map[string]*managedNode{},
		links:   map[string]*managedLink{},
	}

	const workers = 32
	var wg sync.WaitGroup
	var errCount atomic.Int64
	start := make(chan struct{})
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			s.mu.Lock()
			s.revision++
			s.mu.Unlock()
			if err := m.saveSandboxState(s); err != nil {
				errCount.Add(1)
			}
		}()
	}
	close(start)
	wg.Wait()

	if errCount.Load() != 0 {
		t.Fatalf("expected 0 concurrent save errors, got %d/%d", errCount.Load(), workers)
	}
	raw, err := os.ReadFile(filepath.Join(workDir, "state.json"))
	if err != nil {
		t.Fatalf("read final state.json: %v", err)
	}
	var ps persistedSandbox
	if err := json.Unmarshal(raw, &ps); err != nil {
		t.Fatalf("final state.json invalid JSON: %v", err)
	}
	if ps.Revision != workers {
		t.Fatalf("expected final persisted revision %d (no regression), got %d", workers, ps.Revision)
	}
}

func TestToViewCopiesMetaWithoutMutatingSharedMap(t *testing.T) {
	s := &Sandbox{
		id:   "meta-race",
		name: "MetaRace",
		nodes: map[string]*managedNode{
			"N1": {
				id:     "N1",
				name:   "N1",
				driver: "ensp-pod",
				meta:   map[string]string{"pod_id": "p1", "pod_alias": "d0"},
			},
		},
	}
	m := &Manager{sandboxes: map[string]*Sandbox{"meta-race": s}}

	var wg sync.WaitGroup
	for i := 0; i < 16; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			topo, err := m.GetTopology("meta-race")
			if err != nil {
				t.Errorf("GetTopology failed: %v", err)
				return
			}
			// Caller mutating returned response Meta must NOT race with or corrupt mn.meta
			topo.Nodes[0].Meta["caller_mutated"] = "yes"
		}()
	}
	wg.Wait()

	if _, leaked := s.nodes["N1"].meta["caller_mutated"]; leaked {
		t.Fatalf("caller mutation leaked back into managedNode.meta")
	}
}

func TestWarmPoolWorkDirPersistedAndDriverReuseCheck(t *testing.T) {
	d := t.TempDir()
	warmDir := filepath.Join(d, "warm", "warm-huaweiar2200-s00-12345")
	if err := os.MkdirAll(warmDir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(warmDir, "hda.qcow2"), []byte("overlay"), 0644); err != nil {
		t.Fatal(err)
	}

	sbxDir := filepath.Join(d, "sandboxes", "warm-persist")
	sbx := &Sandbox{
		id:      "warm-persist",
		name:    "WarmPersist",
		workDir: sbxDir,
		state:   "running",
		nodes: map[string]*managedNode{
			"R1": {
				id: "R1", name: "R1", templateID: "huaweiar2200", driver: "qemu", worker: "local",
				workDir:  warmDir,
				nodeSpec: &NodeSpec{ID: "R1", Name: "R1", Template: "huaweiar2200", Driver: "qemu", WorkDir: warmDir},
			},
			"S1": {
				id: "S1", name: "S1", templateID: "huaweis6700", driver: "ensp-pod", worker: "local",
				nodeSpec: &NodeSpec{ID: "S1", Name: "S1", Template: "huaweis6700", Driver: "ensp-pod"},
			},
			"PC1": {
				id: "PC1", name: "PC1", templateID: "alpine-host", driver: "container", worker: "local",
				nodeSpec: &NodeSpec{ID: "PC1", Name: "PC1", Template: "alpine-host", Driver: "container"},
			},
		},
		links: map[string]*managedLink{},
	}
	m := &Manager{dataDir: d, sandboxes: map[string]*Sandbox{sbx.id: sbx}}

	if err := m.saveSandboxState(sbx); err != nil {
		t.Fatalf("saveSandboxState failed: %v", err)
	}

	// Portable lab export must NOT leak internal WorkDir
	lab, err := m.ExportLabSpec(sbx.id)
	if err != nil {
		t.Fatalf("ExportLabSpec failed: %v", err)
	}
	for _, n := range lab.Nodes {
		if n.WorkDir != "" {
			t.Fatalf("portable lab export leaked internal WorkDir on %s: %q", n.ID, n.WorkDir)
		}
	}

	// Reload from state.json must preserve exact warm WorkDir on R1
	m2 := &Manager{dataDir: d, sandboxes: map[string]*Sandbox{}}
	m2.loadPersistedSandboxes()
	reloadedSbx, err := m2.getSandbox(sbx.id)
	if err != nil {
		t.Fatalf("reloaded sandbox missing: %v", err)
	}
	if reloadedSbx.nodes["R1"].workDir != warmDir {
		t.Fatalf("reloaded R1 lost warm WorkDir: want %q, got %q", warmDir, reloadedSbx.nodes["R1"].workDir)
	}
	if !m2.isStandaloneQemuNode(*reloadedSbx.nodes["R1"].nodeSpec) {
		t.Fatalf("expected R1 (qemu) isStandaloneQemuNode=true")
	}
	if m2.isStandaloneQemuNode(*reloadedSbx.nodes["S1"].nodeSpec) {
		t.Fatalf("expected S1 (ensp-pod) isStandaloneQemuNode=false")
	}
	if m2.isStandaloneQemuNode(*reloadedSbx.nodes["PC1"].nodeSpec) {
		t.Fatalf("expected PC1 (container) isStandaloneQemuNode=false")
	}
}

func TestConcurrentStopSandboxSingleTransitionNoRace(t *testing.T) {
	d := t.TempDir()
	p := dataplane.NewPatchPanel()
	s := &Sandbox{id: "demo", state: "running", workDir: d, nodes: map[string]*managedNode{}}
	for i := 0; i < 512; i++ {
		id := filepath.Join("n", string(rune('a'+(i%26)))) + string(rune('0'+(i%10))) + "_" + string(rune('0'+((i/10)%10))) + string(rune('0'+((i/100)%10)))
		s.nodes[id] = &managedNode{id: id, ifaces: []InterfaceView{{PortID: id}}}
	}
	m := &Manager{panel: p, enspPods: ensppod.NewManager(d, p), sandboxes: map[string]*Sandbox{"demo": s}}
	var wg sync.WaitGroup
	start := make(chan struct{})
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			if _, err := m.StopSandbox("demo"); err != nil {
				t.Errorf("StopSandbox failed: %v", err)
			}
		}()
	}
	close(start)
	wg.Wait()
	if s.state != "stopped" || s.revision != 1 {
		t.Fatalf("expected state=stopped revision=1, got state=%s revision=%d", s.state, s.revision)
	}
}

func TestConcurrentStartSandboxSingleTransitionNoRace(t *testing.T) {
	s := &Sandbox{id: "demo", state: "stopped", workDir: t.TempDir()}
	m := &Manager{sandboxes: map[string]*Sandbox{"demo": s}}
	if err := m.saveSandboxState(s); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	start := make(chan struct{})
	for i := 0; i < 16; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			if _, err := m.StartSandbox(context.Background(), "demo"); err != nil {
				t.Errorf("StartSandbox failed: %v", err)
			}
		}()
	}
	close(start)
	wg.Wait()
	if s.state != "running" || s.revision != 1 {
		t.Fatalf("expected state=running revision=1, got state=%s revision=%d", s.state, s.revision)
	}
}

func TestConcurrentStartStopDestroyNoRace(t *testing.T) {
	d := t.TempDir()
	p := dataplane.NewPatchPanel()
	s := &Sandbox{id: "demo", state: "stopped", workDir: filepath.Join(d, "sandboxes", "demo"), nodes: map[string]*managedNode{}, links: map[string]*managedLink{}}
	m := &Manager{dataDir: d, panel: p, enspPods: ensppod.NewManager(d, p), sandboxes: map[string]*Sandbox{"demo": s}}
	if err := m.saveSandboxState(s); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	start := make(chan struct{})
	for i := 0; i < 4; i++ {
		wg.Add(3)
		go func() { defer wg.Done(); <-start; _, _ = m.StartSandbox(context.Background(), "demo") }()
		go func() { defer wg.Done(); <-start; _, _ = m.StopSandbox("demo") }()
		go func() { defer wg.Done(); <-start; _ = m.DestroySandbox("demo") }()
	}
	close(start)
	wg.Wait()
	if _, err := m.getSandbox("demo"); err == nil {
		t.Fatalf("expected sandbox demo to be destroyed")
	}
}

func TestPauseAndResumeStoppedSandboxRejected(t *testing.T) {
	d := t.TempDir()
	p := dataplane.NewPatchPanel()
	s := &Sandbox{
		id:      "demo",
		state:   "stopped",
		workDir: d,
		nodes:   map[string]*managedNode{"A": {id: "A", name: "A", driver: "qemu"}},
	}
	m := &Manager{panel: p, enspPods: ensppod.NewManager(d, p), sandboxes: map[string]*Sandbox{"demo": s}}

	if err := m.ResumeSandbox("demo"); err == nil {
		t.Fatalf("expected ResumeSandbox on stopped sandbox to return error")
	}
	if err := m.PauseSandbox("demo"); err == nil {
		t.Fatalf("expected PauseSandbox on stopped sandbox to return error")
	}
	topo, err := m.GetTopology("demo")
	if err != nil {
		t.Fatal(err)
	}
	if topo.State != "stopped" || topo.Nodes[0].State != "stopped" {
		t.Fatalf("stopped sandbox state mutated unexpectedly: sandbox=%s node=%s", topo.State, topo.Nodes[0].State)
	}
}
