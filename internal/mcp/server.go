package mcp

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"netsim/internal/dataplane"
	"netsim/internal/sandbox"
)

// Server implements a native Model Context Protocol (MCP) JSON-RPC 2.0 server
// supporting both Streamable HTTP (/mcp) and stdio (--mcp-stdio).
type Server struct {
	mgr *sandbox.Manager
}

func NewServer(mgr *sandbox.Manager) *Server {
	return &Server{mgr: mgr}
}

type rpcRequest struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      any             `json:"id,omitempty"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params,omitempty"`
}

type rpcResponse struct {
	JSONRPC string    `json:"jsonrpc"`
	ID      any       `json:"id,omitempty"`
	Result  any       `json:"result,omitempty"`
	Error   *rpcError `json:"error,omitempty"`
}

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

// ServeHTTP exposes MCP over Streamable HTTP (POST /mcp).
func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	var req rpcRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(rpcResponse{
			JSONRPC: "2.0",
			Error:   &rpcError{Code: -32700, Message: "parse error: " + err.Error()},
		})
		return
	}
	resp := s.handleRPC(r.Context(), req)
	if resp == nil {
		w.WriteHeader(http.StatusAccepted)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(resp)
}

// ServeStdio runs MCP over stdin/stdout (newline-delimited JSON-RPC 2.0).
func (s *Server) ServeStdio(ctx context.Context, r io.Reader, w io.Writer) error {
	scanner := bufio.NewScanner(r)
	scanner.Buffer(make([]byte, 0, 1024*1024), 16*1024*1024)
	enc := json.NewEncoder(w)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		var req rpcRequest
		if err := json.Unmarshal([]byte(line), &req); err != nil {
			_ = enc.Encode(rpcResponse{JSONRPC: "2.0", Error: &rpcError{Code: -32700, Message: err.Error()}})
			continue
		}
		if resp := s.handleRPC(ctx, req); resp != nil {
			_ = enc.Encode(resp)
		}
	}
	return scanner.Err()
}

func (s *Server) handleRPC(ctx context.Context, req rpcRequest) *rpcResponse {
	// Notifications (no ID) require no response
	if req.Method == "notifications/initialized" || (req.ID == nil && strings.HasPrefix(req.Method, "notifications/")) {
		return nil
	}

	switch req.Method {
	case "initialize":
		return &rpcResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Result: map[string]any{
				"protocolVersion": "2024-11-05",
				"capabilities": map[string]any{
					"tools":     map[string]any{},
					"resources": map[string]any{},
				},
				"serverInfo": map[string]any{
					"name":    "netsim-rl-sandbox",
					"version": "0.1.0",
				},
			},
		}

	case "ping":
		return &rpcResponse{JSONRPC: "2.0", ID: req.ID, Result: map[string]any{}}

	case "tools/list":
		return &rpcResponse{JSONRPC: "2.0", ID: req.ID, Result: map[string]any{"tools": toolDefinitions()}}

	case "tools/call":
		var params struct {
			Name      string          `json:"name"`
			Arguments json.RawMessage `json:"arguments"`
		}
		if err := json.Unmarshal(req.Params, &params); err != nil {
			return &rpcResponse{JSONRPC: "2.0", ID: req.ID, Error: &rpcError{Code: -32602, Message: err.Error()}}
		}
		out, isErr := s.callTool(ctx, params.Name, params.Arguments)
		return &rpcResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Result: map[string]any{
				"content": []map[string]any{{"type": "text", "text": out}},
				"isError": isErr,
			},
		}

	case "resources/list":
		return &rpcResponse{JSONRPC: "2.0", ID: req.ID, Result: map[string]any{"resources": s.listResources()}}

	case "resources/read":
		var params struct {
			URI string `json:"uri"`
		}
		if err := json.Unmarshal(req.Params, &params); err != nil {
			return &rpcResponse{JSONRPC: "2.0", ID: req.ID, Error: &rpcError{Code: -32602, Message: err.Error()}}
		}
		text, mime, err := s.readResource(params.URI)
		if err != nil {
			return &rpcResponse{JSONRPC: "2.0", ID: req.ID, Error: &rpcError{Code: -32002, Message: err.Error()}}
		}
		return &rpcResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Result: map[string]any{
				"contents": []map[string]any{{"uri": params.URI, "mimeType": mime, "text": text}},
			},
		}

	default:
		return &rpcResponse{JSONRPC: "2.0", ID: req.ID, Error: &rpcError{Code: -32601, Message: "method not found: " + req.Method}}
	}
}

func (s *Server) listResources() []map[string]any {
	res := []map[string]any{
		{"uri": "netsim://templates", "name": "Device Templates", "mimeType": "application/json"},
		{"uri": "netsim://sandboxes", "name": "Active Sandboxes", "mimeType": "application/json"},
	}
	for _, sbx := range s.mgr.ListSandboxes() {
		res = append(res,
			map[string]any{"uri": fmt.Sprintf("netsim://sandboxes/%s/topology.json", sbx.SandboxID), "name": sbx.Name + " Topology (JSON)", "mimeType": "application/json"},
			map[string]any{"uri": fmt.Sprintf("netsim://sandboxes/%s/topology.xml", sbx.SandboxID), "name": sbx.Name + " Topology (XML)", "mimeType": "application/xml"},
			map[string]any{"uri": fmt.Sprintf("netsim://sandboxes/%s/topology.mermaid", sbx.SandboxID), "name": sbx.Name + " Topology (Mermaid)", "mimeType": "text/plain"},
			map[string]any{"uri": fmt.Sprintf("netsim://sandboxes/%s/topology.svg", sbx.SandboxID), "name": sbx.Name + " Topology (SVG)", "mimeType": "image/svg+xml"},
		)
	}
	return res
}

func (s *Server) readResource(uri string) (string, string, error) {
	switch uri {
	case "netsim://templates":
		b, _ := json.MarshalIndent(s.mgr.Templates().List(), "", "  ")
		return string(b), "application/json", nil
	case "netsim://sandboxes":
		b, _ := json.MarshalIndent(s.mgr.ListSandboxes(), "", "  ")
		return string(b), "application/json", nil
	}
	if strings.HasPrefix(uri, "netsim://sandboxes/") {
		rest := strings.TrimPrefix(uri, "netsim://sandboxes/")
		parts := strings.Split(rest, "/")
		if len(parts) == 2 {
			topo, err := s.mgr.GetTopology(parts[0])
			if err != nil {
				return "", "", err
			}
			format := "json"
			if strings.HasSuffix(parts[1], ".xml") {
				format = "xml"
			} else if strings.HasSuffix(parts[1], ".unl") {
				format = "unl"
			} else if strings.HasSuffix(parts[1], ".mermaid") || strings.HasSuffix(parts[1], ".mmd") {
				format = "mermaid"
			} else if strings.HasSuffix(parts[1], ".svg") {
				format = "svg"
			} else if strings.HasSuffix(parts[1], ".txt") || strings.HasSuffix(parts[1], ".ascii") {
				format = "ascii"
			}
			b, mime, err := sandbox.ExportTopology(topo, format)
			return string(b), mime, err
		}
	}
	return "", "", fmt.Errorf("unknown resource URI %q", uri)
}

func (s *Server) callTool(ctx context.Context, name string, rawArgs json.RawMessage) (string, bool) {
	toJSON := func(v any, err error) (string, bool) {
		if err != nil {
			return fmt.Sprintf(`{"error": %q}`, err.Error()), true
		}
		b, _ := json.MarshalIndent(v, "", "  ")
		return string(b), false
	}

	switch name {
	case "worker_list":
		return toJSON(s.mgr.ListWorkers(ctx), nil)

	case "template_list":
		return toJSON(s.mgr.Templates().List(), nil)

	case "pool_status":
		return toJSON(s.mgr.Pool().PoolStatus(), nil)

	case "pool_bake":
		var a struct {
			Template   string `json:"template"`
			Slots      int    `json:"slots"`
			StartSlot  int    `json:"start_slot"`
			TimeoutSec int    `json:"timeout_sec"`
		}
		if err := json.Unmarshal(rawArgs, &a); err != nil {
			return toJSON(nil, err)
		}
		if a.Slots <= 0 {
			a.Slots = 1
		}
		var out []any
		for i := 0; i < a.Slots; i++ {
			m, err := s.mgr.Pool().BakeSlot(ctx, a.Template, uint8(a.StartSlot+i), time.Duration(a.TimeoutSec)*time.Second)
			if err != nil {
				return toJSON(nil, err)
			}
			out = append(out, m)
		}
		return toJSON(out, nil)

	case "pool_warm":
		var a struct {
			Template string `json:"template"`
			Count    int    `json:"count"`
		}
		if err := json.Unmarshal(rawArgs, &a); err != nil {
			return toJSON(nil, err)
		}
		return toJSON(map[string]any{"status": "warming", "template": a.Template, "count": a.Count}, s.mgr.Pool().SetWarmTarget(a.Template, a.Count))

	case "sandbox_list":
		return toJSON(s.mgr.ListSandboxes(), nil)

	case "sandbox_create":
		var spec sandbox.CreateSandboxSpec
		if len(rawArgs) > 0 {
			if err := json.Unmarshal(rawArgs, &spec); err != nil {
				return toJSON(nil, err)
			}
		}
		topo, err := s.mgr.CreateSandbox(ctx, spec)
		return toJSON(topo, err)

	case "sandbox_destroy":
		var a struct {
			SandboxID string `json:"sandbox_id"`
		}
		if err := json.Unmarshal(rawArgs, &a); err != nil {
			return toJSON(nil, err)
		}
		return toJSON(map[string]any{"deleted": a.SandboxID}, s.mgr.DestroySandbox(a.SandboxID))

	case "sandbox_pause":
		var a struct{ SandboxID string `json:"sandbox_id"` }
		_ = json.Unmarshal(rawArgs, &a)
		return toJSON(map[string]any{"state": "paused"}, s.mgr.PauseSandbox(a.SandboxID))

	case "sandbox_resume":
		var a struct{ SandboxID string `json:"sandbox_id"` }
		_ = json.Unmarshal(rawArgs, &a)
		return toJSON(map[string]any{"state": "running"}, s.mgr.ResumeSandbox(a.SandboxID))

	case "sandbox_stop":
		var a struct{ SandboxID string `json:"sandbox_id"` }
		_ = json.Unmarshal(rawArgs, &a)
		topo, err := s.mgr.StopSandbox(a.SandboxID)
		return toJSON(topo, err)

	case "sandbox_start":
		var a struct{ SandboxID string `json:"sandbox_id"` }
		_ = json.Unmarshal(rawArgs, &a)
		topo, err := s.mgr.StartSandbox(ctx, a.SandboxID)
		return toJSON(topo, err)

	case "sandbox_checkpoint_save":
		var a struct {
			SandboxID string `json:"sandbox_id"`
			Label     string `json:"label"`
		}
		_ = json.Unmarshal(rawArgs, &a)
		return toJSON(map[string]any{"saved": a.Label}, s.mgr.SaveCheckpoint(ctx, a.SandboxID, a.Label))

	case "sandbox_reset":
		var a struct {
			SandboxID string `json:"sandbox_id"`
			Label     string `json:"label"`
		}
		_ = json.Unmarshal(rawArgs, &a)
		topo, err := s.mgr.ResetToCheckpoint(ctx, a.SandboxID, a.Label)
		return toJSON(topo, err)

	case "node_add":
		var a struct {
			SandboxID string `json:"sandbox_id"`
			sandbox.NodeSpec
		}
		if err := json.Unmarshal(rawArgs, &a); err != nil {
			return toJSON(nil, err)
		}
		n, err := s.mgr.AddNode(ctx, a.SandboxID, a.NodeSpec)
		return toJSON(n, err)

	case "node_remove":
		var a struct {
			SandboxID string `json:"sandbox_id"`
			NodeID    string `json:"node_id"`
		}
		_ = json.Unmarshal(rawArgs, &a)
		return toJSON(map[string]any{"removed": a.NodeID}, s.mgr.RemoveNode(a.SandboxID, a.NodeID))

	case "node_stop":
		var a struct {
			SandboxID string `json:"sandbox_id"`
			NodeID    string `json:"node_id"`
		}
		_ = json.Unmarshal(rawArgs, &a)
		v, err := s.mgr.StopNode(a.SandboxID, a.NodeID)
		return toJSON(v, err)

	case "node_start":
		var a struct {
			SandboxID string `json:"sandbox_id"`
			NodeID    string `json:"node_id"`
		}
		_ = json.Unmarshal(rawArgs, &a)
		v, err := s.mgr.StartNode(ctx, a.SandboxID, a.NodeID)
		return toJSON(v, err)

	case "node_wipe":
		var a struct {
			SandboxID string `json:"sandbox_id"`
			NodeID    string `json:"node_id"`
			Restart   bool   `json:"restart"`
		}
		_ = json.Unmarshal(rawArgs, &a)
		v, err := s.mgr.WipeNode(ctx, a.SandboxID, a.NodeID, a.Restart)
		return toJSON(v, err)

	case "sandbox_export_configs":
		var a struct {
			SandboxID string `json:"sandbox_id"`
		}
		_ = json.Unmarshal(rawArgs, &a)
		ec, err := s.mgr.ExportConfigs(ctx, a.SandboxID)
		return toJSON(ec, err)

	case "external_add":
		var a struct {
			SandboxID string `json:"sandbox_id"`
			sandbox.ExternalSpec
		}
		if err := json.Unmarshal(rawArgs, &a); err != nil {
			return toJSON(nil, err)
		}
		n, err := s.mgr.AddExternal(a.SandboxID, a.ExternalSpec)
		return toJSON(n, err)

	case "forward_list":
		var a struct {
			SandboxID string `json:"sandbox_id"`
			NodeID    string `json:"node_id"`
		}
		_ = json.Unmarshal(rawArgs, &a)
		list, err := s.mgr.ListPortForwards(a.SandboxID, a.NodeID)
		return toJSON(map[string]any{"forwards": list}, err)

	case "forward_add":
		var a struct {
			SandboxID string `json:"sandbox_id"`
			NodeID    string `json:"node_id"`
			sandbox.PortForwardSpec
		}
		if err := json.Unmarshal(rawArgs, &a); err != nil {
			return toJSON(nil, err)
		}
		fwd, err := s.mgr.AddPortForward(a.SandboxID, a.NodeID, a.PortForwardSpec)
		return toJSON(fwd, err)

	case "forward_remove":
		var a struct {
			SandboxID string `json:"sandbox_id"`
			NodeID    string `json:"node_id"`
			ForwardID int    `json:"forward_id"`
		}
		_ = json.Unmarshal(rawArgs, &a)
		return toJSON(map[string]any{"deleted": a.ForwardID}, s.mgr.RemovePortForward(a.SandboxID, a.NodeID, a.ForwardID))

	case "link_connect":
		var a struct {
			SandboxID  string                    `json:"sandbox_id"`
			LinkID     string                    `json:"link_id"`
			Type       string                    `json:"type"`
			ANode      string                    `json:"a_node"`
			AIface     string                    `json:"a_iface"`
			BNode      string                    `json:"b_node"`
			BIface     string                    `json:"b_iface"`
			Endpoints  []sandbox.LinkEndpointRef `json:"endpoints"`
			Impairment dataplane.ImpairmentConfig `json:"impairment"`
		}
		if err := json.Unmarshal(rawArgs, &a); err != nil {
			return toJSON(nil, err)
		}
		eps := a.Endpoints
		if len(eps) == 0 && a.ANode != "" && a.BNode != "" {
			eps = []sandbox.LinkEndpointRef{
				{NodeID: a.ANode, Interface: a.AIface},
				{NodeID: a.BNode, Interface: a.BIface},
			}
		}
		l, err := s.mgr.ConnectLink(a.SandboxID, sandbox.LinkSpec{
			ID: a.LinkID, Type: a.Type, Endpoints: eps, Impairment: a.Impairment,
		})
		return toJSON(l, err)

	case "link_disconnect":
		var a struct {
			SandboxID string `json:"sandbox_id"`
			LinkID    string `json:"link_id"`
		}
		_ = json.Unmarshal(rawArgs, &a)
		return toJSON(map[string]any{"disconnected": a.LinkID}, s.mgr.DisconnectLink(a.SandboxID, a.LinkID))

	case "link_impair":
		var a struct {
			SandboxID string `json:"sandbox_id"`
			LinkID    string `json:"link_id"`
			dataplane.ImpairmentConfig
			FlapMs int `json:"flap_ms"`
		}
		_ = json.Unmarshal(rawArgs, &a)
		return toJSON(map[string]any{"status": "updated"}, s.mgr.ImpairLink(a.SandboxID, a.LinkID, a.ImpairmentConfig, a.FlapMs))

	case "link_capture":
		var a struct {
			SandboxID  string `json:"sandbox_id"`
			LinkID     string `json:"link_id"`
			DurationMs int    `json:"duration_ms"`
			MaxPackets int    `json:"max_packets"`
		}
		_ = json.Unmarshal(rawArgs, &a)
		if a.DurationMs <= 0 {
			a.DurationMs = 2000
		}
		pkts, err := s.mgr.CaptureLink(a.SandboxID, a.LinkID, time.Duration(a.DurationMs)*time.Millisecond, a.MaxPackets, nil)
		return toJSON(pkts, err)

	case "sandbox_update_layout":
		var a struct {
			SandboxID   string                    `json:"sandbox_id"`
			Description *string                   `json:"description,omitempty"`
			Nodes       map[string]sandbox.NodeUI `json:"nodes,omitempty"`
			Annotations []sandbox.Annotation      `json:"annotations,omitempty"`
		}
		if err := json.Unmarshal(rawArgs, &a); err != nil {
			return toJSON(nil, err)
		}
		topo, err := s.mgr.UpdateLayout(a.SandboxID, sandbox.LayoutUpdateSpec{
			Description: a.Description,
			Nodes:       a.Nodes,
			Annotations: a.Annotations,
		})
		return toJSON(topo, err)

	case "topology_export":
		var a struct {
			SandboxID  string `json:"sandbox_id"`
			Format     string `json:"format"` // json, lab, xml, unl, dot, mermaid, svg, ascii, mobaxterm
			Host       string `json:"host"`
			RemoteHost string `json:"remote_host"`
			Font       string `json:"font"`
			Syntax     string `json:"syntax"`
		}
		_ = json.Unmarshal(rawArgs, &a)
		if a.Format == "lab" || a.Format == "lab.json" {
			spec, err := s.mgr.ExportLabSpec(a.SandboxID)
			return toJSON(spec, err)
		}
		topo, err := s.mgr.GetTopology(a.SandboxID)
		if err != nil {
			return toJSON(nil, err)
		}
		if a.Format == "mobaxterm" || a.Format == "mxtsessions" || a.Format == "mxt" {
			h := a.Host
			if h == "" {
				h = s.mgr.TunnelIP()
			}
			data := sandbox.ExportMobaXterm(topo, sandbox.MobaXtermOptions{
				LocalHost:  h,
				RemoteHost: a.RemoteHost,
				Font:       a.Font,
				Syntax:     a.Syntax,
			})
			return string(data), false
		}
		data, _, err := sandbox.ExportTopology(topo, a.Format)
		if err != nil {
			return toJSON(nil, err)
		}
		return string(data), false

	case "topology_import":
		var a struct {
			Format  string `json:"format"`
			Payload string `json:"payload"`
		}
		_ = json.Unmarshal(rawArgs, &a)
		spec, err := sandbox.ParseImportSpec(a.Format, []byte(a.Payload))
		if err != nil {
			return toJSON(nil, err)
		}
		topo, err := s.mgr.CreateSandbox(ctx, *spec)
		return toJSON(topo, err)

	case "device_exec":
		var a struct {
			SandboxID  string   `json:"sandbox_id"`
			NodeID     string   `json:"node_id"`
			Commands   []string `json:"commands"`
			Command    string   `json:"command"`
			Transport  string   `json:"transport"`
			TimeoutSec int      `json:"timeout_sec"`
		}
		if err := json.Unmarshal(rawArgs, &a); err != nil {
			return toJSON(nil, err)
		}
		if a.Command != "" && len(a.Commands) == 0 {
			a.Commands = []string{a.Command}
		}
		res, tr, err := s.mgr.ExecNode(ctx, a.SandboxID, a.NodeID, a.Commands, a.Transport, time.Duration(a.TimeoutSec)*time.Second)
		if err != nil {
			return toJSON(map[string]any{"transport": tr, "results": res, "error": err.Error()}, nil)
		}
		return toJSON(map[string]any{"transport": tr, "results": res}, nil)

	case "device_push_config":
		var a struct {
			SandboxID  string   `json:"sandbox_id"`
			NodeID     string   `json:"node_id"`
			Lines      []string `json:"lines"`
			Commit     *bool    `json:"commit"`
			TimeoutSec int      `json:"timeout_sec"`
		}
		if err := json.Unmarshal(rawArgs, &a); err != nil {
			return toJSON(nil, err)
		}
		commit := true
		if a.Commit != nil {
			commit = *a.Commit
		}
		res, err := s.mgr.PushConfig(ctx, a.SandboxID, a.NodeID, a.Lines, commit, time.Duration(a.TimeoutSec)*time.Second)
		return toJSON(res, err)

	case "device_get_config":
		var a struct {
			SandboxID string `json:"sandbox_id"`
			NodeID    string `json:"node_id"`
		}
		_ = json.Unmarshal(rawArgs, &a)
		cfg, err := s.mgr.GetConfig(ctx, a.SandboxID, a.NodeID)
		if err != nil {
			return toJSON(nil, err)
		}
		return cfg, false

	case "device_console_raw":
		var a struct {
			SandboxID   string `json:"sandbox_id"`
			NodeID      string `json:"node_id"`
			Input       string `json:"input"`
			ExpectRegex string `json:"expect_regex"`
			TimeoutMs   int    `json:"timeout_ms"`
		}
		_ = json.Unmarshal(rawArgs, &a)
		out, matched, err := s.mgr.RawConsole(ctx, a.SandboxID, a.NodeID, a.Input, a.ExpectRegex, time.Duration(a.TimeoutMs)*time.Millisecond)
		return toJSON(map[string]any{"output": out, "matched": matched}, err)

	default:
		return fmt.Sprintf(`{"error": "unknown tool %q"}`, name), true
	}
}

func toolDefinitions() []map[string]any {
	obj := func(props map[string]any, req ...string) map[string]any {
		m := map[string]any{"type": "object", "properties": props}
		if len(req) > 0 {
			m["required"] = req
		}
		return m
	}
	str := func(d string) map[string]any { return map[string]any{"type": "string", "description": d} }
	num := func(d string) map[string]any { return map[string]any{"type": "integer", "description": d} }
	boolT := func(d string) map[string]any { return map[string]any{"type": "boolean", "description": d} }

	return []map[string]any{
		{"name": "worker_list", "description": "List local and remote compute workers with live CPU cores, free RAM, and ready vendor templates.", "inputSchema": obj(map[string]any{})},
		{"name": "template_list", "description": "List available EVE-NG QEMU router/switch and Linux container templates.", "inputSchema": obj(map[string]any{})},
		{"name": "pool_status", "description": "Inspect baked Golden Booted Snapshots and Frozen Warm Pool readiness.", "inputSchema": obj(map[string]any{})},
		{"name": "pool_bake", "description": "Cold-boot and bake Golden Booted Snapshot slots for fast sub-second startup.", "inputSchema": obj(map[string]any{"template": str("Template ID e.g. huaweiar2200, huaweis5700, huaweine8000"), "slots": num("Number of unique-MAC slots to bake"), "start_slot": num("Starting slot index"), "timeout_sec": num("Boot timeout seconds")}, "template")},
		{"name": "pool_warm", "description": "Set target count of pre-loaded QMP-paused (0% CPU) Warm Pool nodes for a template.", "inputSchema": obj(map[string]any{"template": str("Template ID"), "count": num("Warm pool target count")}, "template", "count")},
		{"name": "sandbox_list", "description": "List all active RL network sandboxes.", "inputSchema": obj(map[string]any{})},
		{"name": "sandbox_create", "description": "Create a new isolated RL network sandbox with optional initial nodes, externals, links, and idle auto-pause.", "inputSchema": obj(map[string]any{"name": str("Sandbox name"), "auto_pause_idle_sec": num("Optional idle seconds before auto QMP-stop (0% CPU; auto-wakes <5ms)"), "nodes": map[string]any{"type": "array", "description": "Initial node specs"}, "links": map[string]any{"type": "array", "description": "Initial link specs"}})},
		{"name": "sandbox_destroy", "description": "Destroy a sandbox and reclaim all VMs/containers/ports.", "inputSchema": obj(map[string]any{"sandbox_id": str("Sandbox ID")}, "sandbox_id")},
		{"name": "sandbox_pause", "description": "Freeze all VMs/containers in a sandbox (0% CPU).", "inputSchema": obj(map[string]any{"sandbox_id": str("Sandbox ID")}, "sandbox_id")},
		{"name": "sandbox_resume", "description": "Resume all paused VMs/containers in a sandbox (<5ms).", "inputSchema": obj(map[string]any{"sandbox_id": str("Sandbox ID")}, "sandbox_id")},
		{"name": "sandbox_stop", "description": "Gracefully stop a sandbox while preserving all node overlay disks and state.json on disk (0% CPU, 0 RAM; call sandbox_start later to boot with saved configs intact).", "inputSchema": obj(map[string]any{"sandbox_id": str("Sandbox ID")}, "sandbox_id")},
		{"name": "sandbox_start", "description": "Start a previously stopped or reloaded persisted sandbox, reusing preserved node overlay disks and re-wiring all saved links.", "inputSchema": obj(map[string]any{"sandbox_id": str("Sandbox ID")}, "sandbox_id")},
		{"name": "sandbox_checkpoint_save", "description": "Save a named Episode checkpoint (all VM states + disk overlays + link wiring).", "inputSchema": obj(map[string]any{"sandbox_id": str("Sandbox ID"), "label": str("Checkpoint label, e.g. init")}, "sandbox_id")},
		{"name": "sandbox_reset", "description": "Fast-reset an entire sandbox back to a named Episode checkpoint (~0.5-1.5s).", "inputSchema": obj(map[string]any{"sandbox_id": str("Sandbox ID"), "label": str("Checkpoint label")}, "sandbox_id")},
		{"name": "node_add", "description": "Add a router/switch/container node with optional custom ports, CPU/RAM overrides, VNC display, OOB port_forwards, rootless CPUQuota cap, and vCPU pinning.", "inputSchema": obj(map[string]any{"sandbox_id": str("Sandbox ID"), "name": str("Node name e.g. R1"), "template": str("Template ID e.g. huaweiar2200, huaweis5700, huaweine8000, alpine-host, csr1000vng, vios"), "worker": str("Optional placement: auto (default), local, or remote worker name e.g. worker1"), "ethernet": num("Optional custom port count override"), "cpu": num("Optional vCPU count override"), "ram": num("Optional RAM MB override"), "vnc": boolT("Enable QEMU VNC display (returns access.vnc)"), "vnc_port": num("Optional explicit VNC TCP port >=5900"), "port_forwards": map[string]any{"type": "array", "description": "Optional OOB SLIRP port forwards [{proto,host_port,guest_port}]"}, "cpu_limit_pct": num("Optional rootless cgroup v2 CPUQuota %"), "cpu_pin": str("Optional taskset CPU list"), "wait_ready": boolT("Wait until CLI prompt is ready")}, "sandbox_id", "name", "template")},
		{"name": "node_remove", "description": "Remove a node from a sandbox.", "inputSchema": obj(map[string]any{"sandbox_id": str("Sandbox ID"), "node_id": str("Node ID")}, "sandbox_id", "node_id")},
		{"name": "node_stop", "description": "Stop a single node while preserving its overlay disk and keeping its link wiring in down state.", "inputSchema": obj(map[string]any{"sandbox_id": str("Sandbox ID"), "node_id": str("Node ID")}, "sandbox_id", "node_id")},
		{"name": "node_start", "description": "Start a single stopped node (reusing preserved overlay disk if present) and automatically re-connect its saved links.", "inputSchema": obj(map[string]any{"sandbox_id": str("Sandbox ID"), "node_id": str("Node ID")}, "sandbox_id", "node_id")},
		{"name": "node_wipe", "description": "Factory-reset a single node: stop it, delete its overlay disk, and optionally restart it fresh (re-applying startup_config if configured).", "inputSchema": obj(map[string]any{"sandbox_id": str("Sandbox ID"), "node_id": str("Node ID"), "restart": boolT("Immediately reboot fresh after wiping (default false)")}, "sandbox_id", "node_id")},
		{"name": "sandbox_export_configs", "description": "Fetch running configurations from all active CLI devices in a sandbox in parallel.", "inputSchema": obj(map[string]any{"sandbox_id": str("Sandbox ID")}, "sandbox_id")},
		{"name": "external_add", "description": "Add a rootless Internet gateway (nat_cloud: built-in DHCP/DNS/NAT + live port-forwarding), cross-host UDP tunnel (remote_udp), or host bridge endpoint (tap_bridge).", "inputSchema": obj(map[string]any{"sandbox_id": str("Sandbox ID"), "name": str("Endpoint name e.g. Cloud0"), "kind": str("nat_cloud, remote_udp, or tap_bridge"), "cidr": str("For nat_cloud: IPv4 CIDR (default 10.0.2.0/24; gw=.2, dns=.3, dhcp=.15+)"), "mtu": num("For nat_cloud: MTU (default 1500)"), "forwards": map[string]any{"type": "array", "description": "For nat_cloud: initial host->guest port forwards"}, "listen_addr": str("Local UDP listen addr"), "peer_addr": str("Remote host:port"), "tap_name": str("Host TAP interface name"), "bridge_name": str("Host Linux bridge name")}, "sandbox_id", "name", "kind")},
		{"name": "forward_list", "description": "List active host->guest TCP/UDP port forwards on a nat_cloud or QEMU node.", "inputSchema": obj(map[string]any{"sandbox_id": str("Sandbox ID"), "node_id": str("Node ID")}, "sandbox_id", "node_id")},
		{"name": "forward_add", "description": "Create a live host->guest TCP/UDP port forward (e.g. WebUI 443/8443/80 or SSH 22) on a nat_cloud node.", "inputSchema": obj(map[string]any{"sandbox_id": str("Sandbox ID"), "node_id": str("nat_cloud node ID"), "proto": str("tcp (default) or udp"), "host_port": num("Host port (0 = auto-allocate)"), "guest_addr": str("Guest IP inside nat_cloud (default dhcp_start e.g. 10.0.2.15)"), "guest_port": num("Guest port e.g. 443, 8443, 80, 22")}, "sandbox_id", "node_id", "guest_port")},
		{"name": "forward_remove", "description": "Remove an active port forward by ID from a nat_cloud node.", "inputSchema": obj(map[string]any{"sandbox_id": str("Sandbox ID"), "node_id": str("nat_cloud node ID"), "forward_id": num("Forward ID returned by forward_add")}, "sandbox_id", "node_id", "forward_id")},
		{"name": "link_connect", "description": "Hot-wire two interfaces (P2P) or multiple interfaces (L2 bridge) without restarting routers.", "inputSchema": obj(map[string]any{"sandbox_id": str("Sandbox ID"), "a_node": str("Node A ID"), "a_iface": str("Node A interface name e.g. GE0/0/0 or eth0"), "b_node": str("Node B ID"), "b_iface": str("Node B interface name")}, "sandbox_id")},
		{"name": "link_disconnect", "description": "Hot-unplug a virtual wire and trigger guest NIC carrier down.", "inputSchema": obj(map[string]any{"sandbox_id": str("Sandbox ID"), "link_id": str("Link ID")}, "sandbox_id", "link_id")},
		{"name": "link_impair", "description": "Inject live latency, jitter, packet loss, drop, or link flap onto a wire.", "inputSchema": obj(map[string]any{"sandbox_id": str("Sandbox ID"), "link_id": str("Link ID"), "delay_ms": num("Delay ms"), "jitter_ms": num("Jitter ms"), "loss_pct": map[string]any{"type": "number"}, "drop_all": boolT("Cut link"), "flap_ms": num("Carrier down duration ms")}, "sandbox_id", "link_id")},
		{"name": "link_capture", "description": "Capture live L2/L3 packet summaries on a link.", "inputSchema": obj(map[string]any{"sandbox_id": str("Sandbox ID"), "link_id": str("Link ID"), "duration_ms": num("Capture duration ms"), "max_packets": num("Max packets")}, "sandbox_id", "link_id")},
		{"name": "sandbox_update_layout", "description": "Update normalized 0..1000 node canvas coordinates (ui.x/ui.y), description, and zone annotations on a sandbox and persist immediately to state.json.", "inputSchema": obj(map[string]any{"sandbox_id": str("Sandbox ID"), "description": str("Optional lab description"), "nodes": map[string]any{"type": "object", "description": "Map of node_id -> {x: 0..1000, y: 0..1000, icon?, group?}"}, "annotations": map[string]any{"type": "array", "description": "Optional array of canvas boxes/text labels [{id, type: 'box'|'text', text, x, y, width?, height?, color?}]"}}, "sandbox_id")},
		{"name": "topology_export", "description": "Export real-time structured or visual topology as json, lab (portable *.lab.json), xml, unl (EVE-NG XML with left/top coords), dot, mermaid, svg (0..1000 canvas when ui coords present), ascii, or mobaxterm (.mxtsessions).", "inputSchema": obj(map[string]any{"sandbox_id": str("Sandbox ID"), "format": str("json, lab, xml, unl, dot, mermaid, svg, ascii, or mobaxterm"), "host": str("For mobaxterm: explicit local server IP (e.g. 192.168.1.100 or 10.0.0.10)"), "remote_host": str("For mobaxterm: optional remote worker IP override"), "font": str("For mobaxterm: terminal font (default Consolas)"), "syntax": str("For mobaxterm: syntax theme (default cisco)")}, "sandbox_id")},
		{"name": "topology_import", "description": "Create a sandbox from JSON or EVE-NG .unl XML topology.", "inputSchema": obj(map[string]any{"format": str("json or unl"), "payload": str("Raw JSON or XML content")}, "format", "payload")},
		{"name": "device_exec", "description": "Execute CLI commands on a router/switch/container (SSH preferred with Telnet/Console fallback).", "inputSchema": obj(map[string]any{"sandbox_id": str("Sandbox ID"), "node_id": str("Node ID"), "commands": map[string]any{"type": "array", "items": map[string]any{"type": "string"}}, "command": str("Single command shorthand"), "transport": str("auto, ssh, or telnet")}, "sandbox_id", "node_id")},
		{"name": "device_push_config", "description": "Enter configuration mode, push config lines, and auto-commit on VRPv8 (NE8000).", "inputSchema": obj(map[string]any{"sandbox_id": str("Sandbox ID"), "node_id": str("Node ID"), "lines": map[string]any{"type": "array", "items": map[string]any{"type": "string"}}, "commit": boolT("Auto-commit on VRPv8/VyOS (default true)")}, "sandbox_id", "node_id", "lines")},
		{"name": "device_get_config", "description": "Retrieve the current running configuration from a device.", "inputSchema": obj(map[string]any{"sandbox_id": str("Sandbox ID"), "node_id": str("Node ID")}, "sandbox_id", "node_id")},
		{"name": "device_console_raw", "description": "Low-level send/expect against the QEMU serial console.", "inputSchema": obj(map[string]any{"sandbox_id": str("Sandbox ID"), "node_id": str("Node ID"), "input": str("Raw text to send"), "expect_regex": str("Regex to wait for"), "timeout_ms": num("Timeout ms")}, "sandbox_id", "node_id")},
	}
}
