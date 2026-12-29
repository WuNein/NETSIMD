package sandbox

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestClampAndCloneUI(t *testing.T) {
	u := cloneNodeUI(&NodeUI{X: -50, Y: 1450, Icon: "router", Group: "core"})
	if u.X != 0 || u.Y != 1000 || u.Icon != "router" || u.Group != "core" {
		t.Fatalf("unexpected clamped NodeUI: %+v", u)
	}
	anns := cloneAnnotations([]Annotation{
		{ID: "b1", Text: "Zone", X: -10, Y: 20, Width: 1500, Height: 300},
		{ID: "t1", Text: "Label", X: 500, Y: 1200},
	})
	if len(anns) != 2 {
		t.Fatalf("expected 2 annotations, got %d", len(anns))
	}
	if anns[0].Type != "box" || anns[0].X != 0 || anns[0].Width != 1000 {
		t.Fatalf("unexpected box annotation: %+v", anns[0])
	}
	if anns[1].Type != "text" || anns[1].Y != 1000 {
		t.Fatalf("unexpected text annotation: %+v", anns[1])
	}
}

func TestUNLRoundTripAndAutoNormalize(t *testing.T) {
	topo := &TopologySnapshot{
		SandboxID:   "sbx-test",
		Name:        "UNL-RoundTrip",
		Description: "Normalized canvas test",
		State:       "running",
		Timestamp:   time.Now(),
		Nodes: []NodeView{
			{
				ID: "R1", Name: "R1", Template: "huaweiar2200", Driver: "qemu",
				UI:         &NodeUI{X: 250, Y: 400, Icon: "router"},
				Interfaces: []InterfaceView{{Index: 0, Name: "GE0/0/0", LinkID: "L1"}},
			},
			{
				ID: "R2", Name: "R2", Template: "huaweiar2200", Driver: "qemu",
				UI:         &NodeUI{X: 750, Y: 400, Icon: "router"},
				Interfaces: []InterfaceView{{Index: 0, Name: "GE0/0/0", LinkID: "L1"}},
			},
		},
		Links: []LinkView{
			{
				ID:   "L1",
				Type: "p2p",
				Endpoints: []LinkEndpointRef{
					{NodeID: "R1", Interface: "GE0/0/0"},
					{NodeID: "R2", Interface: "GE0/0/0"},
				},
			},
		},
	}

	rawUNL, ct, err := ExportTopology(topo, "unl")
	if err != nil {
		t.Fatalf("exportUNL failed: %v", err)
	}
	if ct != "application/xml" {
		t.Fatalf("unexpected content-type: %s", ct)
	}
	xmlStr := string(rawUNL)
	if !strings.Contains(xmlStr, `left="250" top="400"`) || !strings.Contains(xmlStr, `icon="router"`) {
		t.Fatalf("expected left/top/icon attrs in UNL:\n%s", xmlStr)
	}

	spec, err := ParseImportSpec("unl", rawUNL)
	if err != nil {
		t.Fatalf("ParseImportSpec failed: %v", err)
	}
	if spec.Description != "Normalized canvas test" {
		t.Fatalf("lost description: %q", spec.Description)
	}
	if len(spec.Nodes) != 2 || spec.Nodes[0].UI == nil || spec.Nodes[0].UI.X != 250 || spec.Nodes[1].UI.X != 750 {
		t.Fatalf("unexpected imported UI coords: %+v", spec.Nodes)
	}

	// Legacy EVE-NG UNL with out-of-range coordinates (>1000 / <0) must auto-normalize into [80..920]
	legacyUNL := []byte(`<?xml version="1.0" encoding="UTF-8"?>
<lab name="Legacy" id="1" version="1">
  <topology>
    <nodes>
      <node id="1" name="N1" type="qemu" template="sonic-vs" left="-100" top="200" icon="switch.png"/>
      <node id="2" name="N2" type="qemu" template="sonic-vs" left="1900" top="1200" icon="switch.png"/>
    </nodes>
    <networks/>
  </topology>
</lab>`)
	normSpec, err := ParseImportSpec("unl", legacyUNL)
	if err != nil {
		t.Fatalf("ParseImportSpec legacy failed: %v", err)
	}
	for _, n := range normSpec.Nodes {
		if n.UI == nil {
			t.Fatalf("expected UI on %s", n.ID)
		}
		if n.UI.X < 80 || n.UI.X > 920 || n.UI.Y < 80 || n.UI.Y > 920 {
			t.Fatalf("expected auto-normalized coords in [80..920], got %s=(%d,%d)", n.ID, n.UI.X, n.UI.Y)
		}
	}
	if normSpec.Nodes[0].UI.X >= normSpec.Nodes[1].UI.X || normSpec.Nodes[0].UI.Y >= normSpec.Nodes[1].UI.Y {
		t.Fatalf("auto-normalization did not preserve relative order: %+v vs %+v", normSpec.Nodes[0].UI, normSpec.Nodes[1].UI)
	}
}

func TestSVGNormalizedCanvasAndAnnotations(t *testing.T) {
	topo := &TopologySnapshot{
		SandboxID:   "sbx-svg",
		Name:        "Canvas-Test",
		Description: "0..1000 SVG test",
		State:       "running",
		Timestamp:   time.Now(),
		Annotations: []Annotation{
			{ID: "z1", Type: "box", Text: "Core Zone", X: 100, Y: 100, Width: 800, Height: 300, Color: "#38bdf8"},
			{ID: "t1", Type: "text", Text: "Uplink 100G", X: 500, Y: 600},
		},
		Nodes: []NodeView{
			{ID: "SW1", Name: "SW1", Template: "sonic-vs", Driver: "qemu", State: "running", UI: &NodeUI{X: 300, Y: 250}},
			{ID: "Cloud0", Name: "Cloud0", Template: "nat_cloud", Driver: "nat_cloud", State: "running", UI: &NodeUI{X: 700, Y: 250}},
		},
		Links: []LinkView{
			{ID: "L1", Type: "p2p", State: "up", Endpoints: []LinkEndpointRef{{NodeID: "SW1", Interface: "Ethernet0"}, {NodeID: "Cloud0", Interface: "ext0"}}},
		},
	}
	raw, ct, err := ExportTopology(topo, "svg")
	if err != nil {
		t.Fatalf("exportSVG failed: %v", err)
	}
	if ct != "image/svg+xml" {
		t.Fatalf("unexpected content-type: %s", ct)
	}
	svg := string(raw)
	for _, want := range []string{
		`viewBox="0 0 1000 1000"`,
		`Core Zone`,
		`Uplink 100G`,
		`stroke="#10b981"`, // nat_cloud emerald border
		`0..1000 SVG test`,
	} {
		if !strings.Contains(svg, want) {
			t.Fatalf("SVG missing %q:\n%s", want, svg)
		}
	}
}

func TestUpdateLayoutAndExportLabSpec(t *testing.T) {
	tmp := t.TempDir()
	mgr := &Manager{
		dataDir:   tmp,
		sandboxes: make(map[string]*Sandbox),
	}
	sbxDir := filepath.Join(tmp, "sandboxes", "sbx-layout")
	sbx := &Sandbox{
		id:          "sbx-layout",
		name:        "LayoutLab",
		description: "initial",
		workDir:     sbxDir,
		state:       "stopped",
		revision:    1,
		nodes: map[string]*managedNode{
			"R1": {
				id: "R1", name: "R1", templateID: "huaweiar2200", driver: "qemu",
				ui:       &NodeUI{X: 100, Y: 200, Icon: "router", Group: "core"},
				nodeSpec: &NodeSpec{ID: "R1", Name: "R1", Template: "huaweiar2200", UI: &NodeUI{X: 100, Y: 200, Icon: "router", Group: "core"}},
			},
			"Cloud0": {
				id: "Cloud0", name: "Cloud0", driver: "nat_cloud",
				extSpec: &ExternalSpec{ID: "Cloud0", Name: "Cloud0", Kind: "nat_cloud", CIDR: "10.0.2.0/24"},
			},
		},
		links: map[string]*managedLink{
			"L1": {
				id:   "L1",
				kind: "p2p",
				endpoints: []LinkEndpointRef{
					{NodeID: "R1", Interface: "GE0/0/0", PortID: "runtime-port-0"},
					{NodeID: "Cloud0", Interface: "ext0", PortID: "runtime-port-1"},
				},
			},
		},
	}
	mgr.sandboxes[sbx.id] = sbx

	desc := "updated layout"
	topo, err := mgr.UpdateLayout("sbx-layout", LayoutUpdateSpec{
		Description: &desc,
		Nodes: map[string]NodeUI{
			"R1":     {X: 350, Y: 450},        // keeps existing Icon="router", Group="core"
			"Cloud0": {X: 1200, Y: -20, Icon: "cloud"}, // clamped to (1000, 0)
		},
		Annotations: []Annotation{
			{ID: "z1", Type: "box", Text: "DMZ", X: 50, Y: 50, Width: 900, Height: 400},
		},
	})
	if err != nil {
		t.Fatalf("UpdateLayout failed: %v", err)
	}
	if topo.Description != "updated layout" || len(topo.Annotations) != 1 {
		t.Fatalf("unexpected updated topo header: %+v", topo)
	}

	lab, err := mgr.ExportLabSpec("sbx-layout")
	if err != nil {
		t.Fatalf("ExportLabSpec failed: %v", err)
	}
	if lab.Description != "updated layout" || len(lab.Nodes) != 1 || len(lab.Externals) != 1 || len(lab.Links) != 1 {
		t.Fatalf("unexpected exported lab spec: %+v", lab)
	}
	if lab.Nodes[0].UI.X != 350 || lab.Nodes[0].UI.Y != 450 || lab.Nodes[0].UI.Icon != "router" || lab.Nodes[0].UI.Group != "core" {
		t.Fatalf("expected R1 UI preserved & updated, got %+v", lab.Nodes[0].UI)
	}
	if lab.Externals[0].UI.X != 1000 || lab.Externals[0].UI.Y != 0 || lab.Externals[0].UI.Icon != "cloud" {
		t.Fatalf("expected Cloud0 UI clamped to (1000,0), got %+v", lab.Externals[0].UI)
	}
	if lab.Links[0].Endpoints[0].PortID != "" {
		t.Fatalf("expected portable lab export to clear runtime PortID, got %q", lab.Links[0].Endpoints[0].PortID)
	}

	// Verify state.json persisted on disk and reloads cleanly
	if _, err := os.Stat(filepath.Join(sbxDir, "state.json")); err != nil {
		t.Fatalf("state.json not persisted: %v", err)
	}
	mgr2 := &Manager{dataDir: tmp, sandboxes: make(map[string]*Sandbox)}
	mgr2.loadPersistedSandboxes()
	reloaded, err := mgr2.GetTopology("sbx-layout")
	if err != nil {
		t.Fatalf("reloaded sandbox not found: %v", err)
	}
	if reloaded.Description != "updated layout" || len(reloaded.Annotations) != 1 {
		t.Fatalf("reloaded sandbox lost description/annotations: %+v", reloaded)
	}
}

func TestStandardLabLibraryFiles(t *testing.T) {
	files, err := filepath.Glob(filepath.Join("..", "..", "labs", "*.lab.json"))
	if err != nil {
		t.Fatalf("glob labs: %v", err)
	}
	if len(files) < 7 {
		t.Fatalf("expected at least 7 standard lab files, found %d", len(files))
	}

	for _, f := range files {
		raw, err := os.ReadFile(f)
		if err != nil {
			t.Fatalf("read %s: %v", f, err)
		}
		spec, err := ParseImportSpec("lab", raw)
		if err != nil {
			t.Fatalf("parse %s: %v", f, err)
		}
		if spec.Name == "" {
			t.Fatalf("%s missing name", f)
		}
		known := make(map[string]bool)
		var nodeViews []NodeView
		for _, n := range spec.Nodes {
			if n.ID == "" || n.Template == "" {
				t.Fatalf("%s has invalid node: %+v", f, n)
			}
			if n.UI == nil || n.UI.X < 0 || n.UI.X > 1000 || n.UI.Y < 0 || n.UI.Y > 1000 {
				t.Fatalf("%s node %s has missing or out-of-range UI: %+v", f, n.ID, n.UI)
			}
			known[n.ID] = true
			nodeViews = append(nodeViews, NodeView{ID: n.ID, Name: n.Name, Template: n.Template, Driver: n.Driver, State: "running", UI: n.UI})
		}
		for _, e := range spec.Externals {
			if e.ID == "" || e.Kind == "" {
				t.Fatalf("%s has invalid external: %+v", f, e)
			}
			if e.UI == nil || e.UI.X < 0 || e.UI.X > 1000 || e.UI.Y < 0 || e.UI.Y > 1000 {
				t.Fatalf("%s external %s has missing or out-of-range UI: %+v", f, e.ID, e.UI)
			}
			known[e.ID] = true
			nodeViews = append(nodeViews, NodeView{ID: e.ID, Name: e.Name, Template: e.Kind, Driver: e.Kind, State: "running", UI: e.UI})
		}
		var linkViews []LinkView
		for _, l := range spec.Links {
			if len(l.Endpoints) < 2 {
				t.Fatalf("%s link %s has <2 endpoints", f, l.ID)
			}
			for _, ep := range l.Endpoints {
				if !known[ep.NodeID] {
					t.Fatalf("%s link %s references unknown node %q", f, l.ID, ep.NodeID)
				}
			}
			linkViews = append(linkViews, LinkView{ID: l.ID, Type: l.Type, State: "up", Endpoints: l.Endpoints})
		}
		// Render SVG to ensure every lab renders cleanly on 1000x1000 viewBox
		svg, _, err := ExportTopology(&TopologySnapshot{
			SandboxID:   "test",
			Name:        spec.Name,
			Description: spec.Description,
			State:       "running",
			Timestamp:   time.Now(),
			Annotations: spec.Annotations,
			Nodes:       nodeViews,
			Links:       linkViews,
		}, "svg")
		if err != nil || !strings.Contains(string(svg), `viewBox="0 0 1000 1000"`) {
			t.Fatalf("%s SVG export failed or wrong viewBox: err=%v", f, err)
		}
	}
}

func TestExportMobaXterm(t *testing.T) {
	topo := &TopologySnapshot{
		SandboxID: "sbx-mxt",
		Name:      "HCIE-Lab",
		Nodes: []NodeView{
			{
				ID: "R1", Name: "R1", Template: "huaweiar2200", Driver: "qemu", Worker: "local",
				Access: AccessInfo{Telnet: "10.0.0.10:41001", ExecMode: "console"},
			},
			{
				ID: "IOS1", Name: "IOS1", Template: "vios", Driver: "qemu", Worker: "worker1",
				Access: AccessInfo{Telnet: "10.0.0.20:42002", ExecMode: "console"},
			},
			{
				ID: "PC1", Name: "PC1", Template: "alpine-host", Driver: "container", Worker: "local",
				Access: AccessInfo{ExecMode: "docker_exec"},
			},
		},
	}
	// Explicit LocalHost (e.g. ?host=192.168.1.100) must override even when Access.Telnet had another local NIC IP
	raw := ExportMobaXterm(topo, MobaXtermOptions{LocalHost: "192.168.1.100", SSHUser: "labuser"})
	s := string(raw)
	for _, want := range []string{
		"[Bookmarks]\r\nSubRep=HCIE-Lab\r\n",
		"R1= #98#1%192.168.1.100%41001%",
		"IOS1= #98#1%10.0.0.20%42002%",
		"PC1= #109#0%192.168.1.100%22%labuser%%-1%-1%docker exec -it netsim-sbx-mxt-PC1 sh%",
		"#Consolas%10%",
		"%3%-1%<none>%",
	} {
		if !strings.Contains(s, want) {
			t.Fatalf("MobaXterm export missing %q:\n%s", want, s)
		}
	}
}
