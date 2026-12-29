package sandbox

import (
	"fmt"
	"sort"

	"netsim/internal/dataplane"
)

const (
	CanvasMin = 0
	CanvasMax = 1000
)

// NodeUI stores normalized 0..1000 canvas coordinates and presentation metadata
// for Web frontends, SVG rendering, and EVE-NG .unl import/export.
type NodeUI struct {
	X     int    `json:"x" xml:"x,attr"`
	Y     int    `json:"y" xml:"y,attr"`
	Icon  string `json:"icon,omitempty" xml:"icon,attr,omitempty"`
	Group string `json:"group,omitempty" xml:"group,attr,omitempty"`
}

// Annotation draws a zone box or text label on the normalized 0..1000 canvas.
type Annotation struct {
	ID     string `json:"id,omitempty" xml:"id,attr,omitempty"`
	Type   string `json:"type" xml:"type,attr"` // "box" or "text"
	Text   string `json:"text" xml:"text,attr"`
	X      int    `json:"x" xml:"x,attr"`
	Y      int    `json:"y" xml:"y,attr"`
	Width  int    `json:"width,omitempty" xml:"width,attr,omitempty"`
	Height int    `json:"height,omitempty" xml:"height,attr,omitempty"`
	Color  string `json:"color,omitempty" xml:"color,attr,omitempty"`
}

// LayoutUpdateSpec updates normalized 0..1000 node coordinates, description, and annotations live.
type LayoutUpdateSpec struct {
	Description *string           `json:"description,omitempty"`
	Nodes       map[string]NodeUI `json:"nodes,omitempty"`
	Annotations []Annotation      `json:"annotations,omitempty"` // nil keeps existing; non-nil replaces
}

func clampCoord(v int) int {
	if v < CanvasMin {
		return CanvasMin
	}
	if v > CanvasMax {
		return CanvasMax
	}
	return v
}

func cloneNodeUI(u *NodeUI) *NodeUI {
	if u == nil {
		return nil
	}
	return &NodeUI{
		X:     clampCoord(u.X),
		Y:     clampCoord(u.Y),
		Icon:  u.Icon,
		Group: u.Group,
	}
}

func cloneAnnotations(in []Annotation) []Annotation {
	if len(in) == 0 {
		return nil
	}
	out := make([]Annotation, len(in))
	for i, a := range in {
		if a.Type == "" {
			if a.Width > 0 && a.Height > 0 {
				a.Type = "box"
			} else {
				a.Type = "text"
			}
		}
		a.X = clampCoord(a.X)
		a.Y = clampCoord(a.Y)
		a.Width = clampCoord(a.Width)
		a.Height = clampCoord(a.Height)
		out[i] = a
	}
	return out
}

// UpdateLayout updates normalized 0..1000 coordinates, description, and annotations
// on a sandbox and immediately persists them to state.json.
func (m *Manager) UpdateLayout(sandboxID string, req LayoutUpdateSpec) (*TopologySnapshot, error) {
	sbx, err := m.getSandbox(sandboxID)
	if err != nil {
		return nil, err
	}

	sbx.mu.Lock()
	for nodeID := range req.Nodes {
		if _, ok := sbx.nodes[nodeID]; !ok {
			sbx.mu.Unlock()
			return nil, fmt.Errorf("node %q not found in sandbox %q", nodeID, sandboxID)
		}
	}
	if req.Description != nil {
		sbx.description = *req.Description
	}
	for nodeID, ui := range req.Nodes {
		mn := sbx.nodes[nodeID]
		clamped := cloneNodeUI(&ui)
		// Preserve existing Icon/Group when caller only dragged (x, y)
		if mn.ui != nil {
			if clamped.Icon == "" {
				clamped.Icon = mn.ui.Icon
			}
			if clamped.Group == "" {
				clamped.Group = mn.ui.Group
			}
		}
		mn.ui = clamped
		if mn.nodeSpec != nil {
			mn.nodeSpec.UI = cloneNodeUI(clamped)
		}
		if mn.extSpec != nil {
			mn.extSpec.UI = cloneNodeUI(clamped)
		}
	}
	if req.Annotations != nil {
		sbx.annotations = cloneAnnotations(req.Annotations)
	}
	sbx.revision++
	sbx.mu.Unlock()

	if err := m.saveSandboxState(sbx); err != nil {
		return nil, fmt.Errorf("persist layout for %s: %w", sandboxID, err)
	}
	return m.GetTopology(sandboxID)
}

// ExportLabSpec produces a clean, portable *.lab.json (CreateSandboxSpec)
// including normalized 0..1000 node UI coordinates and canvas annotations.
func (m *Manager) ExportLabSpec(sandboxID string) (*CreateSandboxSpec, error) {
	sbx, err := m.getSandbox(sandboxID)
	if err != nil {
		return nil, err
	}

	sbx.mu.RLock()
	defer sbx.mu.RUnlock()

	spec := &CreateSandboxSpec{
		Name:             sbx.name,
		Description:      sbx.description,
		AutoPauseIdleSec: sbx.autoPauseIdleSec,
		Annotations:      cloneAnnotations(sbx.annotations),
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
			if nc, ok := mn.extEP.(*dataplane.NatCloudPort); ok {
				if fwds, ferr := nc.ListForwards(); ferr == nil && len(fwds) > 0 {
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
			spec.Externals = append(spec.Externals, extCopy)
		} else if mn.nodeSpec != nil {
			nsCopy := *mn.nodeSpec
			nsCopy.ID = mn.id
			nsCopy.Name = mn.name
			nsCopy.ReuseOverlays = false
			nsCopy.WorkDir = ""
			nsCopy.SlotIdx = nil
			nsCopy.UI = cloneNodeUI(mn.ui)
			spec.Nodes = append(spec.Nodes, nsCopy)
		} else {
			tplID := mn.templateID
			if mn.template != nil {
				tplID = mn.template.ID
			}
			spec.Nodes = append(spec.Nodes, NodeSpec{
				ID:       mn.id,
				Name:     mn.name,
				Template: tplID,
				Driver:   mn.driver,
				Worker:   mn.worker,
				UI:       cloneNodeUI(mn.ui),
			})
		}
	}

	linkIDs := make([]string, 0, len(sbx.links))
	for id := range sbx.links {
		linkIDs = append(linkIDs, id)
	}
	sort.Strings(linkIDs)

	for _, id := range linkIDs {
		ml := sbx.links[id]
		eps := make([]LinkEndpointRef, 0, len(ml.endpoints))
		for _, ep := range ml.endpoints {
			eps = append(eps, LinkEndpointRef{
				NodeID:    ep.NodeID,
				Interface: ep.Interface,
			})
		}
		spec.Links = append(spec.Links, LinkSpec{
			ID:         ml.id,
			Type:       ml.kind,
			Endpoints:  eps,
			Impairment: ml.impairment,
		})
	}

	return spec, nil
}
