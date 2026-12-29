package sandbox

import (
	"bytes"
	"encoding/json"
	"encoding/xml"
	"fmt"
	"math"
	"sort"
	"strings"
)

// ExportTopology serializes a live TopologySnapshot into json, xml, unl (EVE-NG XML),
// dot (Graphviz), mermaid, svg, or ascii (terminal view).
func ExportTopology(topo *TopologySnapshot, format string) ([]byte, string, error) {
	switch strings.ToLower(format) {
	case "", "json":
		b, err := json.MarshalIndent(topo, "", "  ")
		return b, "application/json", err
	case "xml":
		var buf bytes.Buffer
		buf.WriteString(xml.Header)
		enc := xml.NewEncoder(&buf)
		enc.Indent("", "  ")
		if err := enc.Encode(topo); err != nil {
			return nil, "", err
		}
		return buf.Bytes(), "application/xml", nil
	case "unl", "eveng":
		b, err := exportUNL(topo)
		return b, "application/xml", err
	case "dot", "graphviz":
		return exportDOT(topo), "text/vnd.graphviz", nil
	case "mermaid", "mmd":
		return exportMermaid(topo), "text/plain; charset=utf-8", nil
	case "svg":
		return exportSVG(topo), "image/svg+xml", nil
	case "ascii", "text", "txt":
		return exportASCII(topo), "text/plain; charset=utf-8", nil
	case "mobaxterm", "mxtsessions", "mxt":
		return ExportMobaXterm(topo, MobaXtermOptions{}), "text/plain; charset=utf-8", nil
	default:
		return nil, "", fmt.Errorf("unsupported topology format %q (supported: json, lab, xml, unl, dot, mermaid, svg, ascii, mobaxterm)", format)
	}
}

// EVE-NG .unl compatible XML structures
type unlLab struct {
	XMLName     xml.Name    `xml:"lab"`
	Name        string      `xml:"name,attr"`
	ID          string      `xml:"id,attr"`
	Version     string      `xml:"version,attr"`
	Description string      `xml:"description,omitempty"`
	Topology    unlTopology `xml:"topology"`
}

type unlTopology struct {
	Nodes    []unlNode    `xml:"nodes>node"`
	Networks []unlNetwork `xml:"networks>network"`
}

type unlNode struct {
	ID         int            `xml:"id,attr"`
	Name       string         `xml:"name,attr"`
	Type       string         `xml:"type,attr"`
	Template   string         `xml:"template,attr"`
	Console    string         `xml:"console,attr,omitempty"`
	Left       *int           `xml:"left,attr,omitempty"`
	Top        *int           `xml:"top,attr,omitempty"`
	Icon       string         `xml:"icon,attr,omitempty"`
	Interfaces []unlInterface `xml:"interface"`
}

type unlInterface struct {
	ID        int    `xml:"id,attr"`
	Name      string `xml:"name,attr"`
	Type      string `xml:"type,attr"`
	NetworkID int    `xml:"network_id,attr"`
}

type unlNetwork struct {
	ID   int    `xml:"id,attr"`
	Type string `xml:"type,attr"`
	Name string `xml:"name,attr"`
}

func exportUNL(topo *TopologySnapshot) ([]byte, error) {
	lab := unlLab{
		Name:        topo.Name,
		ID:          topo.SandboxID,
		Version:     "1",
		Description: topo.Description,
	}

	linkNetID := make(map[string]int)
	for i, l := range topo.Links {
		netID := i + 1
		linkNetID[l.ID] = netID
		lab.Topology.Networks = append(lab.Topology.Networks, unlNetwork{
			ID:   netID,
			Type: "bridge",
			Name: l.ID,
		})
	}

	for i, n := range topo.Nodes {
		un := unlNode{
			ID:       i + 1,
			Name:     n.Name,
			Type:     n.Driver,
			Template: n.Template,
			Console:  "telnet",
		}
		if n.UI != nil {
			x := clampCoord(n.UI.X)
			y := clampCoord(n.UI.Y)
			un.Left = &x
			un.Top = &y
			un.Icon = n.UI.Icon
		}
		for _, ifc := range n.Interfaces {
			if ifc.LinkID == "" {
				continue
			}
			if netID, ok := linkNetID[ifc.LinkID]; ok {
				un.Interfaces = append(un.Interfaces, unlInterface{
					ID:        ifc.Index,
					Name:      ifc.Name,
					Type:      "ethernet",
					NetworkID: netID,
				})
			}
		}
		lab.Topology.Nodes = append(lab.Topology.Nodes, un)
	}

	var buf bytes.Buffer
	buf.WriteString(xml.Header)
	enc := xml.NewEncoder(&buf)
	enc.Indent("", "  ")
	if err := enc.Encode(lab); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// ParseImportSpec parses a CreateSandboxSpec from JSON or EVE-NG .unl XML.
func ParseImportSpec(format string, payload []byte) (*CreateSandboxSpec, error) {
	switch strings.ToLower(format) {
	case "", "json", "lab", "lab.json":
		var spec CreateSandboxSpec
		if err := json.Unmarshal(payload, &spec); err != nil {
			return nil, fmt.Errorf("parse json topology: %w", err)
		}
		spec.Annotations = cloneAnnotations(spec.Annotations)
		for i := range spec.Nodes {
			spec.Nodes[i].UI = cloneNodeUI(spec.Nodes[i].UI)
		}
		for i := range spec.Externals {
			spec.Externals[i].UI = cloneNodeUI(spec.Externals[i].UI)
		}
		return &spec, nil
	case "unl", "eveng", "xml":
		var lab unlLab
		if err := xml.Unmarshal(payload, &lab); err != nil {
			return nil, fmt.Errorf("parse unl xml: %w", err)
		}
		spec := &CreateSandboxSpec{
			Name:        lab.Name,
			Description: strings.TrimSpace(lab.Description),
		}

		// Inspect raw EVE-NG coordinates to detect if auto-normalization into [80..920] is needed.
		hasCoords := false
		outOfBounds := false
		minX, maxX := math.MaxInt, math.MinInt
		minY, maxY := math.MaxInt, math.MinInt
		for _, n := range lab.Topology.Nodes {
			if n.Left == nil && n.Top == nil {
				continue
			}
			hasCoords = true
			lx, ty := 0, 0
			if n.Left != nil {
				lx = *n.Left
			}
			if n.Top != nil {
				ty = *n.Top
			}
			if lx < minX {
				minX = lx
			}
			if lx > maxX {
				maxX = lx
			}
			if ty < minY {
				minY = ty
			}
			if ty > maxY {
				maxY = ty
			}
			if lx < CanvasMin || lx > CanvasMax || ty < CanvasMin || ty > CanvasMax {
				outOfBounds = true
			}
		}

		normalizeCoord := func(lx, ty int) (int, int) {
			if !hasCoords || !outOfBounds {
				return clampCoord(lx), clampCoord(ty)
			}
			spanX := float64(maxX - minX)
			spanY := float64(maxY - minY)
			if spanX == 0 && spanY == 0 {
				return 500, 500
			}
			maxSpan := math.Max(spanX, spanY)
			const margin = 80.0
			const usable = 840.0 // 920 - 80
			scale := usable / maxSpan
			padX := (usable - spanX*scale) / 2.0
			padY := (usable - spanY*scale) / 2.0
			nx := int(math.Round(margin + padX + float64(lx-minX)*scale))
			ny := int(math.Round(margin + padY + float64(ty-minY)*scale))
			return clampCoord(nx), clampCoord(ny)
		}

		netEndpoints := make(map[int][]LinkEndpointRef)
		for _, n := range lab.Topology.Nodes {
			nodeID := n.Name
			if nodeID == "" {
				nodeID = fmt.Sprintf("node-%d", n.ID)
			}
			var ui *NodeUI
			if n.Left != nil || n.Top != nil || n.Icon != "" {
				lx, ty := 0, 0
				if n.Left != nil {
					lx = *n.Left
				}
				if n.Top != nil {
					ty = *n.Top
				}
				nx, ny := normalizeCoord(lx, ty)
				ui = &NodeUI{X: nx, Y: ny, Icon: n.Icon}
			}
			spec.Nodes = append(spec.Nodes, NodeSpec{
				ID:       nodeID,
				Name:     nodeID,
				Template: n.Template,
				UI:       ui,
			})
			for _, ifc := range n.Interfaces {
				if ifc.NetworkID <= 0 {
					continue
				}
				ifName := ifc.Name
				if ifName == "" {
					ifName = fmt.Sprintf("%d", ifc.ID)
				}
				netEndpoints[ifc.NetworkID] = append(netEndpoints[ifc.NetworkID], LinkEndpointRef{
					NodeID:    nodeID,
					Interface: ifName,
				})
			}
		}
		netIDs := make([]int, 0, len(netEndpoints))
		for netID := range netEndpoints {
			netIDs = append(netIDs, netID)
		}
		sort.Ints(netIDs)
		for _, netID := range netIDs {
			eps := netEndpoints[netID]
			if len(eps) < 2 {
				continue
			}
			lType := "p2p"
			if len(eps) > 2 {
				lType = "bridge"
			}
			spec.Links = append(spec.Links, LinkSpec{
				ID:        fmt.Sprintf("net-%d", netID),
				Type:      lType,
				Endpoints: eps,
			})
		}
		return spec, nil
	default:
		return nil, fmt.Errorf("unsupported import format %q", format)
	}
}

func exportDOT(topo *TopologySnapshot) []byte {
	var b strings.Builder
	fmt.Fprintf(&b, "graph %q {\n", topo.Name)
	for _, n := range topo.Nodes {
		fmt.Fprintf(&b, "  %q [label=%q];\n", n.ID, fmt.Sprintf("%s (%s)", n.Name, n.Template))
	}
	for _, l := range topo.Links {
		if len(l.Endpoints) == 2 {
			a, c := l.Endpoints[0], l.Endpoints[1]
			fmt.Fprintf(&b, "  %q -- %q [label=%q];\n", a.NodeID, c.NodeID, fmt.Sprintf("%s <-> %s (%s)", a.Interface, c.Interface, l.ID))
		} else {
			fmt.Fprintf(&b, "  %q [shape=box,label=%q];\n", l.ID, "L2:"+l.ID)
			for _, ep := range l.Endpoints {
				fmt.Fprintf(&b, "  %q -- %q [label=%q];\n", ep.NodeID, l.ID, ep.Interface)
			}
		}
	}
	b.WriteString("}\n")
	return []byte(b.String())
}

func safeMermaidID(id string) string {
	var b strings.Builder
	for _, r := range id {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '_' {
			b.WriteRune(r)
		} else {
			b.WriteByte('_')
		}
	}
	res := b.String()
	if res == "" || (res[0] >= '0' && res[0] <= '9') {
		return "n_" + res
	}
	return res
}

func exportMermaid(topo *TopologySnapshot) []byte {
	var b strings.Builder
	b.WriteString("flowchart LR\n")

	// Group nodes by worker when multiple workers are present
	byWorker := make(map[string][]NodeView)
	nodeWorker := make(map[string]string)
	for _, n := range topo.Nodes {
		w := n.Worker
		if w == "" {
			w = "local"
		}
		byWorker[w] = append(byWorker[w], n)
		nodeWorker[n.ID] = w
	}
	workers := make([]string, 0, len(byWorker))
	for w := range byWorker {
		workers = append(workers, w)
	}
	sort.Strings(workers)

	writeNode := func(indent string, n NodeView) {
		mid := safeMermaidID(n.ID)
		label := fmt.Sprintf("%s (%s)", n.Name, n.Template)
		if n.State == "paused" {
			label += " [PAUSED]"
		}
		if n.Driver == "container" {
			fmt.Fprintf(&b, "%s%s([\"%s\"])\n", indent, mid, label)
		} else if n.Driver == "remote_udp" || n.Driver == "tap_bridge" || n.Driver == "nat_cloud" {
			fmt.Fprintf(&b, "%s%s{{\"%s\"}}\n", indent, mid, label)
		} else {
			fmt.Fprintf(&b, "%s%s[\"%s\"]\n", indent, mid, label)
		}
	}

	if len(workers) > 1 {
		for _, w := range workers {
			fmt.Fprintf(&b, "  subgraph sg_%s [\"Worker: %s\"]\n", safeMermaidID(w), w)
			for _, n := range byWorker[w] {
				writeNode("    ", n)
			}
			b.WriteString("  end\n")
		}
	} else {
		for _, n := range topo.Nodes {
			writeNode("  ", n)
		}
	}

	for _, l := range topo.Links {
		impTag := formatImpairmentTag(l)
		pktTag := ""
		totalPkts := l.Stats.AToBPkts + l.Stats.BToAPkts
		if totalPkts > 0 {
			pktTag = fmt.Sprintf(" %dpkts", totalPkts)
		}
		if len(l.Endpoints) == 2 {
			a, c := l.Endpoints[0], l.Endpoints[1]
			edge := "---"
			if l.State == "down" || l.Impairment.DropAll {
				edge = "-.-x"
			} else if nodeWorker[a.NodeID] != nodeWorker[c.NodeID] {
				edge = "-.-"
			}
			lbl := fmt.Sprintf("%s <-> %s%s%s", a.Interface, c.Interface, impTag, pktTag)
			fmt.Fprintf(&b, "  %s %s|\"%s\"| %s\n", safeMermaidID(a.NodeID), edge, lbl, safeMermaidID(c.NodeID))
		} else if len(l.Endpoints) > 2 {
			bid := safeMermaidID("br_" + l.ID)
			fmt.Fprintf(&b, "  %s((\"L2:%s\"))\n", bid, l.ID)
			for _, ep := range l.Endpoints {
				fmt.Fprintf(&b, "  %s ---|\"%s\"| %s\n", safeMermaidID(ep.NodeID), ep.Interface, bid)
			}
		}
	}
	return []byte(b.String())
}

func formatImpairmentTag(l LinkView) string {
	var parts []string
	if l.Impairment.DropAll {
		parts = append(parts, "DOWN")
	}
	if l.Impairment.DelayMs > 0 {
		parts = append(parts, fmt.Sprintf("%dms", l.Impairment.DelayMs))
	}
	if l.Impairment.LossPct > 0 {
		parts = append(parts, fmt.Sprintf("%.1f%%loss", l.Impairment.LossPct))
	}
	if len(parts) == 0 {
		return ""
	}
	return " [" + strings.Join(parts, ",") + "]"
}

func xmlEsc(s string) string {
	var buf bytes.Buffer
	_ = xml.EscapeText(&buf, []byte(s))
	return buf.String()
}

// exportSVG renders a crisp, zero-dependency dark-mode vector topology diagram.
// When any node provides normalized 0..1000 UI coordinates, it renders directly
// onto a 1000x1000 viewBox along with any canvas Annotations.
func exportSVG(topo *TopologySnapshot) []byte {
	nCount := len(topo.Nodes)
	hasUI := false
	for _, n := range topo.Nodes {
		if n.UI != nil {
			hasUI = true
			break
		}
	}

	width := 960.0
	height := 580.0
	if hasUI {
		width = 1000.0
		height = 1000.0
	} else if nCount > 8 {
		width = 1180.0
		height = 720.0
	}

	type pt struct{ x, y float64 }
	pos := make(map[string]pt, nCount)
	nodeWorker := make(map[string]string, nCount)

	// Separate nodes by worker if multi-worker, else arrange in an ellipse/row
	workersOrder := []string{}
	byWorker := make(map[string][]NodeView)
	for _, n := range topo.Nodes {
		w := n.Worker
		if w == "" {
			w = "local"
		}
		if _, ok := byWorker[w]; !ok {
			workersOrder = append(workersOrder, w)
		}
		byWorker[w] = append(byWorker[w], n)
		nodeWorker[n.ID] = w
	}
	sort.Strings(workersOrder)

	if hasUI {
		var missing []NodeView
		for _, n := range topo.Nodes {
			if n.UI != nil {
				pos[n.ID] = pt{x: float64(clampCoord(n.UI.X)), y: float64(clampCoord(n.UI.Y))}
			} else {
				missing = append(missing, n)
			}
		}
		for i, n := range missing {
			cx := 120.0 + 760.0*float64(i)/math.Max(1, float64(len(missing)-1))
			if len(missing) == 1 {
				cx = 500.0
			}
			pos[n.ID] = pt{x: cx, y: 940.0}
		}
	} else if len(workersOrder) == 2 {
		// Left column = worker 0, Right column = worker 1
		for wi, w := range workersOrder {
			list := byWorker[w]
			cx := width*0.26 + float64(wi)*width*0.48
			for i, n := range list {
				cy := 130.0 + (height-200.0)*float64(i+1)/float64(len(list)+1)
				pos[n.ID] = pt{x: cx, y: cy}
			}
		}
	} else if nCount <= 4 && nCount > 0 {
		// Clean horizontal row
		for i, n := range topo.Nodes {
			cx := 120.0 + (width-240.0)*float64(i)/math.Max(1, float64(nCount-1))
			if nCount == 1 {
				cx = width / 2
			}
			pos[n.ID] = pt{x: cx, y: height * 0.52}
		}
	} else {
		// Ellipse layout
		cx, cy := width/2, height*0.54
		rx, ry := width*0.36, height*0.34
		for i, n := range topo.Nodes {
			ang := -math.Pi/2 + 2*math.Pi*float64(i)/float64(nCount)
			pos[n.ID] = pt{x: cx + rx*math.Cos(ang), y: cy + ry*math.Sin(ang)}
		}
	}

	var b strings.Builder
	fmt.Fprintf(&b, `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 %.0f %.0f" width="%.0f" height="%.0f" font-family="ui-monospace, SFMono-Regular, Menlo, monospace">`, width, height, width, height)
	b.WriteString("\n")
	b.WriteString(`<rect width="100%" height="100%" fill="#0f172a"/>` + "\n")
	// Header bar
	fmt.Fprintf(&b, `<text x="24" y="30" fill="#f8fafc" font-size="16" font-weight="700">NetRL-Sandbox: %s</text>`+"\n", xmlEsc(topo.Name))
	subHeader := fmt.Sprintf("id=%s  rev=%d  state=%s  nodes=%d  links=%d", topo.SandboxID, topo.Revision, topo.State, len(topo.Nodes), len(topo.Links))
	if topo.Description != "" {
		subHeader = topo.Description + "  |  " + subHeader
	}
	fmt.Fprintf(&b, `<text x="24" y="48" fill="#94a3b8" font-size="11">%s</text>`+"\n", xmlEsc(subHeader))

	// Draw canvas annotations (zone boxes & labels) beneath links and nodes
	for _, ann := range topo.Annotations {
		color := ann.Color
		if color == "" {
			if ann.Type == "text" {
				color = "#cbd5e1"
			} else {
				color = "#38bdf8"
			}
		}
		if ann.Type == "box" || (ann.Width > 0 && ann.Height > 0) {
			fmt.Fprintf(&b, `<rect x="%d" y="%d" width="%d" height="%d" rx="10" fill="%s" fill-opacity="0.09" stroke="%s" stroke-width="1.5" stroke-dasharray="6,4"/>`+"\n",
				clampCoord(ann.X), clampCoord(ann.Y), clampCoord(ann.Width), clampCoord(ann.Height), xmlEsc(color), xmlEsc(color))
			if ann.Text != "" {
				fmt.Fprintf(&b, `<text x="%d" y="%d" fill="%s" font-size="11" font-weight="700">%s</text>`+"\n",
					clampCoord(ann.X)+10, clampCoord(ann.Y)+18, xmlEsc(color), xmlEsc(ann.Text))
			}
		} else if ann.Text != "" {
			fmt.Fprintf(&b, `<text x="%d" y="%d" fill="%s" font-size="12" font-weight="600">%s</text>`+"\n",
				clampCoord(ann.X), clampCoord(ann.Y), xmlEsc(color), xmlEsc(ann.Text))
		}
	}

	// Worker group boxes when 2 workers and no explicit UI coordinates
	if !hasUI && len(workersOrder) == 2 {
		for wi, w := range workersOrder {
			bx := 40.0 + float64(wi)*(width*0.48)
			bw := width * 0.44
			fmt.Fprintf(&b, `<rect x="%.0f" y="76" width="%.0f" height="%.0f" rx="12" fill="#1e293b" fill-opacity="0.35" stroke="#334155" stroke-dasharray="6,4"/>`+"\n",
				bx, bw, height-105)
			fmt.Fprintf(&b, `<text x="%.0f" y="98" fill="#38bdf8" font-size="12" font-weight="700">WORKER: %s</text>`+"\n", bx+14, xmlEsc(w))
		}
	}

	// Draw links first (under nodes)
	for _, l := range topo.Links {
		if len(l.Endpoints) == 2 {
			a, c := l.Endpoints[0], l.Endpoints[1]
			pa, okA := pos[a.NodeID]
			pc, okC := pos[c.NodeID]
			if !okA || !okC {
				continue
			}
			stroke := "#22c55e"
			dash := ""
			if l.State == "down" || l.Impairment.DropAll {
				stroke = "#ef4444"
				dash = ` stroke-dasharray="5,5"`
			} else if nodeWorker[a.NodeID] != nodeWorker[c.NodeID] {
				stroke = "#f59e0b"
				dash = ` stroke-dasharray="8,4"`
			} else if l.Impairment.DelayMs > 0 || l.Impairment.LossPct > 0 {
				stroke = "#eab308"
			}
			fmt.Fprintf(&b, `<line x1="%.1f" y1="%.1f" x2="%.1f" y2="%.1f" stroke="%s" stroke-width="2.2"%s/>`+"\n",
				pa.x, pa.y, pc.x, pc.y, stroke, dash)

			if nCount <= 12 {
				mx, my := (pa.x+pc.x)/2, (pa.y+pc.y)/2
				pkts := l.Stats.AToBPkts + l.Stats.BToAPkts
				lbl := fmt.Sprintf("%s | %s↔%s", l.ID, a.Interface, c.Interface)
				if pkts > 0 {
					lbl += fmt.Sprintf(" (%dp)", pkts)
				}
				lbl += formatImpairmentTag(l)
				pillW := float64(len(lbl))*6.2 + 12
				fmt.Fprintf(&b, `<rect x="%.1f" y="%.1f" width="%.1f" height="18" rx="5" fill="#0f172a" stroke="%s" stroke-width="1"/>`+"\n",
					mx-pillW/2, my-9, pillW, stroke)
				fmt.Fprintf(&b, `<text x="%.1f" y="%.1f" fill="#e2e8f0" font-size="10" text-anchor="middle">%s</text>`+"\n",
					mx, my+3.5, xmlEsc(lbl))
			}
		} else if len(l.Endpoints) > 2 {
			// Multi-port L2 bridge hub at endpoint centroid
			var sx, sy float64
			var valid []LinkEndpointRef
			for _, ep := range l.Endpoints {
				if p, ok := pos[ep.NodeID]; ok {
					sx += p.x
					sy += p.y
					valid = append(valid, ep)
				}
			}
			if len(valid) < 2 {
				continue
			}
			cx, cy := sx/float64(len(valid)), sy/float64(len(valid))
			for _, ep := range valid {
				p := pos[ep.NodeID]
				fmt.Fprintf(&b, `<line x1="%.1f" y1="%.1f" x2="%.1f" y2="%.1f" stroke="#38bdf8" stroke-width="2" stroke-dasharray="4,3"/>`+"\n",
					p.x, p.y, cx, cy)
			}
			fmt.Fprintf(&b, `<circle cx="%.1f" cy="%.1f" r="14" fill="#0f172a" stroke="#38bdf8" stroke-width="2"/>`+"\n", cx, cy)
			fmt.Fprintf(&b, `<text x="%.1f" y="%.1f" fill="#38bdf8" font-size="9" font-weight="700" text-anchor="middle">L2</text>`+"\n", cx, cy+3)
		}
	}

	// Draw nodes
	cardW, cardH := 160.0, 64.0
	if nCount > 10 {
		cardW, cardH = 128.0, 50.0
	}
	for _, n := range topo.Nodes {
		p := pos[n.ID]
		border := "#38bdf8"
		if n.Driver == "container" {
			border = "#a855f7"
		} else if n.Driver == "nat_cloud" {
			border = "#10b981"
		} else if n.Driver == "remote_udp" || n.Driver == "tap_bridge" {
			border = "#f97316"
		} else if strings.Contains(n.Template, "ne8000") {
			border = "#14b8a6"
		}
		dot := "#22c55e"
		if n.State == "paused" {
			dot = "#eab308"
		} else if n.State == "stopped" {
			dot = "#ef4444"
		}
		fmt.Fprintf(&b, `<rect x="%.1f" y="%.1f" width="%.1f" height="%.1f" rx="9" fill="#1e293b" stroke="%s" stroke-width="2"/>`+"\n",
			p.x-cardW/2, p.y-cardH/2, cardW, cardH, border)
		fmt.Fprintf(&b, `<circle cx="%.1f" cy="%.1f" r="4.5" fill="%s"/>`+"\n", p.x-cardW/2+12, p.y-cardH/2+16, dot)
		fmt.Fprintf(&b, `<text x="%.1f" y="%.1f" fill="#f8fafc" font-size="11.5" font-weight="700">%s</text>`+"\n",
			p.x-cardW/2+22, p.y-cardH/2+20, xmlEsc(n.Name))
		fmt.Fprintf(&b, `<text x="%.1f" y="%.1f" fill="#94a3b8" font-size="9.5">%s</text>`+"\n",
			p.x-cardW/2+12, p.y-cardH/2+36, xmlEsc(n.Template))
		if cardH >= 60 {
			sub := n.Access.Telnet
			if sub == "" {
				sub = n.Access.ExecMode
			}
			fmt.Fprintf(&b, `<text x="%.1f" y="%.1f" fill="#64748b" font-size="9">%s</text>`+"\n",
				p.x-cardW/2+12, p.y-cardH/2+52, xmlEsc(sub))
		}
	}

	b.WriteString("</svg>\n")
	return []byte(b.String())
}

// exportASCII renders a concise terminal-friendly topology view.
func exportASCII(topo *TopologySnapshot) []byte {
	var b strings.Builder
	fmt.Fprintf(&b, "=== Sandbox: %s (%s) | rev=%d | state=%s ===\n", topo.Name, topo.SandboxID, topo.Revision, topo.State)
	if len(topo.Checkpoints) > 0 {
		fmt.Fprintf(&b, "Checkpoints: %s\n", strings.Join(topo.Checkpoints, ", "))
	}
	b.WriteString("\n[NODES]\n")
	fmt.Fprintf(&b, "  %-14s %-14s %-10s %-15s %-8s %s\n", "ID", "TEMPLATE", "WORKER", "BOOT", "STATE", "ACCESS")
	for _, n := range topo.Nodes {
		acc := n.Access.Telnet
		if acc == "" {
			acc = n.Access.ExecMode
		}
		fmt.Fprintf(&b, "  %-14s %-14s %-10s %-15s %-8s %s\n", n.ID, n.Template, n.Worker, n.BootSource, n.State, acc)
	}
	b.WriteString("\n[LINKS]\n")
	for _, l := range topo.Links {
		if len(l.Endpoints) == 2 {
			a, c := l.Endpoints[0], l.Endpoints[1]
			fmt.Fprintf(&b, "  %-14s [%s] %s:%s <===> %s:%s  (tx=%d rx=%d drop=%d)%s\n",
				l.ID, strings.ToUpper(l.State), a.NodeID, a.Interface, c.NodeID, c.Interface,
				l.Stats.AToBPkts, l.Stats.BToAPkts, l.Stats.DroppedPkts, formatImpairmentTag(l))
		} else {
			var eps []string
			for _, ep := range l.Endpoints {
				eps = append(eps, ep.NodeID+":"+ep.Interface)
			}
			fmt.Fprintf(&b, "  %-14s [%s] BRIDGE(%s) (pkts=%d)\n", l.ID, strings.ToUpper(l.State), strings.Join(eps, ", "), l.Stats.AToBPkts)
		}
	}
	return []byte(b.String())
}
