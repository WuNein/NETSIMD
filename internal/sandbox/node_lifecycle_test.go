package sandbox

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"testing"

	"netsim/internal/dataplane"
)

func TestResolveStartupConfigLines(t *testing.T) {
	// 1. Inline config
	lines, err := resolveStartupConfigLines("#\nsysname R1\n!\n! comment\ninterface LoopBack0\n ip address 1.1.1.1 32\n")
	if err != nil {
		t.Fatalf("inline resolve failed: %v", err)
	}
	if len(lines) != 3 || lines[0] != "sysname R1" || lines[1] != "interface LoopBack0" || lines[2] != " ip address 1.1.1.1 32" {
		t.Fatalf("unexpected inline lines: %#v", lines)
	}

	// 2. File path
	tmp := t.TempDir()
	cfgPath := filepath.Join(tmp, "R1.cfg")
	if err := os.WriteFile(cfgPath, []byte("# header\nhostname SW1\n\ninterface Ethernet0\n"), 0644); err != nil {
		t.Fatal(err)
	}
	lines2, err := resolveStartupConfigLines(cfgPath)
	if err != nil {
		t.Fatalf("file resolve failed: %v", err)
	}
	if len(lines2) != 2 || lines2[0] != "hostname SW1" || lines2[1] != "interface Ethernet0" {
		t.Fatalf("unexpected file lines: %#v", lines2)
	}
}

func TestSingleNodeStopWipeAndOverlayDetection(t *testing.T) {
	tmp := t.TempDir()
	panel := dataplane.NewPatchPanel()
	mgr := &Manager{
		dataDir:   tmp,
		panel:     panel,
		sandboxes: make(map[string]*Sandbox),
	}

	sbxDir := filepath.Join(tmp, "sandboxes", "sbx-n1")
	r1Dir := filepath.Join(sbxDir, "nodes", "R1")
	if err := os.MkdirAll(r1Dir, 0755); err != nil {
		t.Fatal(err)
	}
	overlayFile := filepath.Join(r1Dir, "hda.qcow2")
	if err := os.WriteFile(overlayFile, []byte("fake-qcow2-overlay"), 0644); err != nil {
		t.Fatal(err)
	}
	if !hasOverlayDisks(r1Dir) {
		t.Fatalf("expected hasOverlayDisks=true")
	}

	sbx := &Sandbox{
		id:      "sbx-n1",
		name:    "SingleNodeTest",
		workDir: sbxDir,
		state:   "running",
		nodes: map[string]*managedNode{
			"R1": {
				id: "R1", name: "R1", templateID: "huaweiar2200", driver: "qemu",
				workDir:  r1Dir,
				ui:       &NodeUI{X: 300, Y: 400},
				nodeSpec: &NodeSpec{ID: "R1", Name: "R1", Template: "huaweiar2200", StartupConfig: "sysname R1"},
				ifaces:   []InterfaceView{{Index: 0, Name: "GE0/0/0", Carrier: "down"}},
			},
		},
		links: map[string]*managedLink{
			"L1": {
				id:        "L1",
				kind:      "p2p",
				state:     "down",
				endpoints: []LinkEndpointRef{{NodeID: "R1", Interface: "GE0/0/0"}, {NodeID: "R2", Interface: "GE0/0/0"}},
			},
		},
		usedSlots: map[string]map[uint8]bool{"huaweiar2200": {0: true}},
	}
	mgr.sandboxes[sbx.id] = sbx

	// StopNode on already-stopped node is idempotent and preserves overlay
	v, err := mgr.StopNode("sbx-n1", "R1")
	if err != nil {
		t.Fatalf("StopNode failed: %v", err)
	}
	if v.State != "stopped" {
		t.Fatalf("expected stopped state, got %s", v.State)
	}
	if !hasOverlayDisks(r1Dir) {
		t.Fatalf("StopNode must preserve overlay disk!")
	}

	// WipeNode deletes overlay workDir while preserving node & link records
	v2, err := mgr.WipeNode(context.Background(), "sbx-n1", "R1", false)
	if err != nil {
		t.Fatalf("WipeNode failed: %v", err)
	}
	if v2.State != "stopped" {
		t.Fatalf("expected stopped state after wipe, got %s", v2.State)
	}
	if hasOverlayDisks(r1Dir) {
		t.Fatalf("WipeNode should have removed overlay disk")
	}
	if _, ok := sbx.nodes["R1"]; !ok {
		t.Fatalf("WipeNode must keep node record")
	}
	if _, ok := sbx.links["L1"]; !ok {
		t.Fatalf("WipeNode must keep down link record")
	}
}

func TestExportConfigBundleTarGz(t *testing.T) {
	tmp := t.TempDir()
	mgr := &Manager{
		dataDir:   tmp,
		sandboxes: make(map[string]*Sandbox),
	}
	sbx := &Sandbox{
		id:          "sbx-exp",
		name:        "ExportBundle",
		description: "Bundle test",
		workDir:     filepath.Join(tmp, "sandboxes", "sbx-exp"),
		state:       "stopped",
		nodes: map[string]*managedNode{
			"R1": {
				id: "R1", name: "R1", templateID: "huaweiar2200", driver: "qemu",
				ui:       &NodeUI{X: 250, Y: 500, Icon: "router"},
				nodeSpec: &NodeSpec{ID: "R1", Name: "R1", Template: "huaweiar2200"},
			},
		},
		links: map[string]*managedLink{},
	}
	mgr.sandboxes[sbx.id] = sbx

	raw, ec, err := mgr.ExportConfigBundleTarGz(context.Background(), "sbx-exp")
	if err != nil {
		t.Fatalf("ExportConfigBundleTarGz failed: %v", err)
	}
	if ec.SandboxID != "sbx-exp" {
		t.Fatalf("unexpected sandbox_id: %s", ec.SandboxID)
	}

	gr, err := gzip.NewReader(bytes.NewReader(raw))
	if err != nil {
		t.Fatalf("gzip open: %v", err)
	}
	defer gr.Close()
	tr := tar.NewReader(gr)
	entries := make(map[string][]byte)
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatalf("tar next: %v", err)
		}
		data, err := io.ReadAll(tr)
		if err != nil {
			t.Fatal(err)
		}
		entries[hdr.Name] = data
	}
	if _, ok := entries["lab.json"]; !ok {
		t.Fatalf("missing lab.json in bundle")
	}
	if _, ok := entries["export_report.json"]; !ok {
		t.Fatalf("missing export_report.json in bundle")
	}
	var lab CreateSandboxSpec
	if err := json.Unmarshal(entries["lab.json"], &lab); err != nil {
		t.Fatalf("parse lab.json: %v", err)
	}
	if lab.Name != "ExportBundle" || len(lab.Nodes) != 1 || lab.Nodes[0].UI == nil || lab.Nodes[0].UI.X != 250 {
		t.Fatalf("unexpected lab.json content: %+v", lab)
	}
}
