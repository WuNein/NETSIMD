package api

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/gorilla/websocket"

	"netsim/internal/dataplane"
	"netsim/internal/sandbox"
)

// Server serves the REST + WebSocket API and mounts the Streamable HTTP MCP handler.
type Server struct {
	flowSlots  chan struct{}
	mgr        *sandbox.Manager
	mcpHandler http.Handler
	mux        *http.ServeMux
	upgrader   websocket.Upgrader
}

func NewServer(mgr *sandbox.Manager, mcpHandler http.Handler) *Server {
	s := &Server{
		flowSlots:  make(chan struct{}, 2),
		mgr:        mgr,
		mcpHandler: mcpHandler,
		mux:        http.NewServeMux(),
		upgrader: websocket.Upgrader{
			CheckOrigin: func(r *http.Request) bool { return true },
		},
	}
	s.routes()
	return s
}

func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Access-Control-Allow-Origin", "*")
	w.Header().Set("Access-Control-Allow-Methods", "GET, POST, PATCH, PUT, DELETE, OPTIONS")
	w.Header().Set("Access-Control-Allow-Headers", "Content-Type, Authorization, Mcp-Session-Id")
	if r.Method == http.MethodOptions {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	s.mux.ServeHTTP(w, r)
}

func (s *Server) routes() {
	s.mux.HandleFunc("GET /health", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, map[string]any{"status": "ok", "time": time.Now()})
	})

	if s.mcpHandler != nil {
		s.mux.Handle("/mcp", s.mcpHandler)
	}

	// Host & Multi-Worker Cluster Federation
	s.mux.HandleFunc("GET /api/v1/host", s.handleHostInfo)
	s.mux.HandleFunc("GET /api/v1/workers", s.handleListWorkers)
	s.mux.HandleFunc("POST /api/v1/workers", s.handleRegisterWorker)

	// Templates & Warm Pool / Golden Snapshots
	s.mux.HandleFunc("GET /api/v1/templates", s.handleListTemplates)
	s.mux.HandleFunc("GET /api/v1/pool", s.handlePoolStatus)
	s.mux.HandleFunc("POST /api/v1/pool/bake", s.handlePoolBake)
	s.mux.HandleFunc("POST /api/v1/pool/warm", s.handlePoolWarm)
	s.mux.HandleFunc("GET /api/v1/pods/snapshots", s.handleListPodSnapshots)
	s.mux.HandleFunc("POST /api/v1/pods/bake", s.handleBakePodSnapshot)
	s.mux.HandleFunc("DELETE /api/v1/pods/snapshots/{name}", s.handleDeletePodSnapshot)

	// Sandboxes
	s.mux.HandleFunc("GET /api/v1/sandboxes", s.handleListSandboxes)
	s.mux.HandleFunc("POST /api/v1/sandboxes", s.handleCreateSandbox)
	s.mux.HandleFunc("POST /api/v1/sandboxes/import", s.handleImportSandbox)
	s.mux.HandleFunc("GET /api/v1/sandboxes/{id}", s.handleGetSandbox)
	s.mux.HandleFunc("DELETE /api/v1/sandboxes/{id}", s.handleDestroySandbox)
	s.mux.HandleFunc("GET /api/v1/sandboxes/{id}/topology", s.handleExportTopology)
	s.mux.HandleFunc("GET /api/v1/sandboxes/{id}/mobaxterm", s.handleExportMobaXterm)
	s.mux.HandleFunc("PATCH /api/v1/sandboxes/{id}/layout", s.handleUpdateLayout)
	s.mux.HandleFunc("POST /api/v1/sandboxes/{id}/pause", s.handlePauseSandbox)
	s.mux.HandleFunc("POST /api/v1/sandboxes/{id}/resume", s.handleResumeSandbox)
	s.mux.HandleFunc("POST /api/v1/sandboxes/{id}/stop", s.handleStopSandbox)
	s.mux.HandleFunc("POST /api/v1/sandboxes/{id}/start", s.handleStartSandbox)
	s.mux.HandleFunc("GET /api/v1/sandboxes/{id}/configs", s.handleExportConfigs)
	s.mux.HandleFunc("POST /api/v1/sandboxes/{id}/checkpoints", s.handleSaveCheckpoint)
	s.mux.HandleFunc("POST /api/v1/sandboxes/{id}/reset", s.handleResetCheckpoint)

	// Nodes & External Endpoints (remote_udp / tap_bridge / nat_cloud) + Port Forwards
	s.mux.HandleFunc("POST /api/v1/sandboxes/{id}/nodes", s.handleAddNode)
	s.mux.HandleFunc("DELETE /api/v1/sandboxes/{id}/nodes/{node}", s.handleRemoveNode)
	s.mux.HandleFunc("POST /api/v1/sandboxes/{id}/nodes/{node}/stop", s.handleStopNode)
	s.mux.HandleFunc("POST /api/v1/sandboxes/{id}/nodes/{node}/start", s.handleStartNode)
	s.mux.HandleFunc("POST /api/v1/sandboxes/{id}/nodes/{node}/wipe", s.handleWipeNode)
	s.mux.HandleFunc("POST /api/v1/sandboxes/{id}/externals", s.handleAddExternal)
	s.mux.HandleFunc("GET /api/v1/sandboxes/{id}/nodes/{node}/forwards", s.handleListPortForwards)
	s.mux.HandleFunc("POST /api/v1/sandboxes/{id}/nodes/{node}/forwards", s.handleAddPortForward)
	s.mux.HandleFunc("DELETE /api/v1/sandboxes/{id}/nodes/{node}/forwards/{fwd}", s.handleRemovePortForward)

	// Links & Packet Capture
	s.mux.HandleFunc("POST /api/v1/sandboxes/{id}/links", s.handleConnectLink)
	s.mux.HandleFunc("DELETE /api/v1/sandboxes/{id}/links/{link}", s.handleDisconnectLink)
	s.mux.HandleFunc("PATCH /api/v1/sandboxes/{id}/links/{link}/impair", s.handleImpairLink)
	s.mux.HandleFunc("GET /api/v1/sandboxes/{id}/links/{link}/capture", s.handleCaptureLink)
	s.mux.HandleFunc("GET /api/v1/sandboxes/{id}/links/{link}/capture/stream", s.handleStreamCaptureLink)

	// Device Interaction (SSH/Telnet CLI, Config Push, Raw Console, WebSocket)
	s.mux.HandleFunc("POST /api/v1/sandboxes/{id}/nodes/{node}/exec", s.handleExecNode)
	s.mux.HandleFunc("POST /api/v1/sandboxes/{id}/nodes/{node}/config", s.handlePushConfig)
	s.mux.HandleFunc("GET /api/v1/sandboxes/{id}/nodes/{node}/config", s.handleGetConfig)
	s.mux.HandleFunc("POST /api/v1/sandboxes/{id}/nodes/{node}/raw", s.handleRawConsole)
	s.mux.HandleFunc("GET /api/v1/sandboxes/{id}/nodes/{node}/console/log", s.handleConsoleLog)
	s.mux.HandleFunc("GET /api/v1/sandboxes/{id}/nodes/{node}/console/ws", s.handleConsoleWS)
}

func (s *Server) handleHostInfo(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, s.mgr.LocalHostInfo())
}

func (s *Server) handleListWorkers(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{"workers": s.mgr.ListWorkers(r.Context())})
}

func (s *Server) handleRegisterWorker(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Name     string `json:"name"`
		BaseURL  string `json:"base_url"`
		TunnelIP string `json:"tunnel_ip"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	if req.Name == "" || req.BaseURL == "" {
		writeErr(w, http.StatusBadRequest, io.ErrUnexpectedEOF)
		return
	}
	rw := s.mgr.RegisterWorker(req.Name, req.BaseURL, req.TunnelIP)
	info, _ := rw.HostInfo(r.Context())
	writeJSON(w, http.StatusCreated, info)
}

func (s *Server) handleListTemplates(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{"templates": s.mgr.Templates().List()})
}

func (s *Server) handlePoolStatus(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, s.mgr.Pool().PoolStatus())
}

func (s *Server) handlePoolBake(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Template   string `json:"template"`
		Slots      int    `json:"slots"`
		StartSlot  int    `json:"start_slot"`
		TimeoutSec int    `json:"timeout_sec"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	if req.Slots <= 0 {
		req.Slots = 1
	}
	timeout := time.Duration(req.TimeoutSec) * time.Second
	var baked []any
	for i := 0; i < req.Slots; i++ {
		meta, err := s.mgr.Pool().BakeSlot(r.Context(), req.Template, uint8(req.StartSlot+i), timeout)
		if err != nil {
			writeErr(w, http.StatusInternalServerError, err)
			return
		}
		baked = append(baked, meta)
	}
	writeJSON(w, http.StatusOK, map[string]any{"baked": baked})
}

func (s *Server) handlePoolWarm(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Template string `json:"template"`
		Count    int    `json:"count"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	if err := s.mgr.Pool().SetWarmTarget(req.Template, req.Count); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"status": "warming", "template": req.Template, "target": req.Count})
}

func (s *Server) handleListPodSnapshots(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{"snapshots": s.mgr.ListPodSnapshots(r.Context())})
}

func (s *Server) handleBakePodSnapshot(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Template string `json:"template"`
		Count    int    `json:"count"`
		PICSlot  int    `json:"pic_slot"`
		Worker   string `json:"worker"`
		Force    bool   `json:"force"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	if req.Template == "" {
		req.Template = "huaweine8000"
	}
	if req.Count <= 0 {
		req.Count = 4
	}
	meta, err := s.mgr.BakePodSnapshot(r.Context(), req.Template, req.Count, req.PICSlot, req.Worker, req.Force)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, http.StatusOK, meta)
}

func (s *Server) handleDeletePodSnapshot(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	worker := r.URL.Query().Get("worker")
	if err := s.mgr.DeletePodSnapshot(r.Context(), name, worker); err != nil {
		writeErr(w, http.StatusNotFound, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"deleted": name})
}

func (s *Server) handleListSandboxes(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{"sandboxes": s.mgr.ListSandboxes()})
}

func (s *Server) handleCreateSandbox(w http.ResponseWriter, r *http.Request) {
	var spec sandbox.CreateSandboxSpec
	if err := json.NewDecoder(r.Body).Decode(&spec); err != nil && err != io.EOF {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	topo, err := s.mgr.CreateSandbox(r.Context(), spec)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	writeJSON(w, http.StatusCreated, topo)
}

func (s *Server) handleImportSandbox(w http.ResponseWriter, r *http.Request) {
	format := r.URL.Query().Get("format")
	if format == "" {
		format = "unl"
	}
	body, err := io.ReadAll(r.Body)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	spec, err := sandbox.ParseImportSpec(format, body)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	topo, err := s.mgr.CreateSandbox(r.Context(), *spec)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	writeJSON(w, http.StatusCreated, topo)
}

func (s *Server) handleGetSandbox(w http.ResponseWriter, r *http.Request) {
	topo, err := s.mgr.GetTopology(r.PathValue("id"))
	if err != nil {
		writeErr(w, http.StatusNotFound, err)
		return
	}
	writeJSON(w, http.StatusOK, topo)
}

func (s *Server) handleDestroySandbox(w http.ResponseWriter, r *http.Request) {
	if err := s.mgr.DestroySandbox(r.PathValue("id")); err != nil {
		writeErr(w, http.StatusNotFound, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"deleted": r.PathValue("id")})
}

func (s *Server) handleExportTopology(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	format := r.URL.Query().Get("format")
	if format == "mobaxterm" || format == "mxtsessions" || format == "mxt" {
		s.handleExportMobaXterm(w, r)
		return
	}
	if format == "lab" || format == "lab.json" {
		spec, err := s.mgr.ExportLabSpec(id)
		if err != nil {
			writeErr(w, http.StatusNotFound, err)
			return
		}
		data, err := json.MarshalIndent(spec, "", "  ")
		if err != nil {
			writeErr(w, http.StatusInternalServerError, err)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(data)
		return
	}
	topo, err := s.mgr.GetTopology(id)
	if err != nil {
		writeErr(w, http.StatusNotFound, err)
		return
	}
	data, contentType, err := sandbox.ExportTopology(topo, format)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	w.Header().Set("Content-Type", contentType)
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(data)
}

func (s *Server) handleExportMobaXterm(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	topo, err := s.mgr.GetTopology(id)
	if err != nil {
		writeErr(w, http.StatusNotFound, err)
		return
	}
	q := r.URL.Query()
	localHost := q.Get("host")
	if localHost == "" {
		localHost = q.Get("server")
	}
	if localHost == "" {
		localHost = q.Get("ip")
	}
	if localHost == "" {
		// Auto-detect LAN host IP from request Host header (e.g. 10.0.0.10:18080 -> 10.0.0.10)
		if h, _, splitErr := net.SplitHostPort(r.Host); splitErr == nil && h != "" && h != "127.0.0.1" && h != "localhost" {
			localHost = h
		} else if r.Host != "" && !strings.Contains(r.Host, ":") && r.Host != "127.0.0.1" && r.Host != "localhost" {
			localHost = r.Host
		} else {
			localHost = s.mgr.TunnelIP()
		}
	}
	sshPort, _ := strconv.Atoi(q.Get("ssh_port"))
	fontSize, _ := strconv.Atoi(q.Get("font_size"))

	data := sandbox.ExportMobaXterm(topo, sandbox.MobaXtermOptions{
		LocalHost:  localHost,
		RemoteHost: q.Get("remote_host"),
		SSHUser:    q.Get("ssh_user"),
		SSHPort:    sshPort,
		RootFolder: q.Get("folder"),
		Font:       q.Get("font"),
		FontSize:   fontSize,
		Syntax:     q.Get("syntax"),
	})

	fname := topo.Name
	if fname == "" {
		fname = topo.SandboxID
	}
	fname = strings.ReplaceAll(fname, `"`, "")
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s.mxtsessions"`, fname))
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(data)
}

func (s *Server) handleUpdateLayout(w http.ResponseWriter, r *http.Request) {
	var req sandbox.LayoutUpdateSpec
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	topo, err := s.mgr.UpdateLayout(r.PathValue("id"), req)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	writeJSON(w, http.StatusOK, topo)
}

func (s *Server) handleStopNode(w http.ResponseWriter, r *http.Request) {
	view, err := s.mgr.StopNode(r.PathValue("id"), r.PathValue("node"))
	if err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	writeJSON(w, http.StatusOK, view)
}

func (s *Server) handleStartNode(w http.ResponseWriter, r *http.Request) {
	view, err := s.mgr.StartNode(r.Context(), r.PathValue("id"), r.PathValue("node"))
	if err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	writeJSON(w, http.StatusOK, view)
}

func (s *Server) handleWipeNode(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Restart bool `json:"restart"`
	}
	_ = json.NewDecoder(r.Body).Decode(&req)
	view, err := s.mgr.WipeNode(r.Context(), r.PathValue("id"), r.PathValue("node"), req.Restart)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	writeJSON(w, http.StatusOK, view)
}

func (s *Server) handleExportConfigs(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	format := r.URL.Query().Get("format")
	if format == "tar.gz" || format == "tgz" || format == "archive" {
		data, _, err := s.mgr.ExportConfigBundleTarGz(r.Context(), id)
		if err != nil {
			writeErr(w, http.StatusBadRequest, err)
			return
		}
		w.Header().Set("Content-Type", "application/gzip")
		w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s-configs.tar.gz"`, id))
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(data)
		return
	}
	ec, err := s.mgr.ExportConfigs(r.Context(), id)
	if err != nil {
		writeErr(w, http.StatusNotFound, err)
		return
	}
	writeJSON(w, http.StatusOK, ec)
}

func (s *Server) handlePauseSandbox(w http.ResponseWriter, r *http.Request) {
	if err := s.mgr.PauseSandbox(r.PathValue("id")); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"state": "paused"})
}

func (s *Server) handleStopSandbox(w http.ResponseWriter, r *http.Request) {
	topo, err := s.mgr.StopSandbox(r.PathValue("id"))
	if err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	writeJSON(w, http.StatusOK, topo)
}

func (s *Server) handleStartSandbox(w http.ResponseWriter, r *http.Request) {
	topo, err := s.mgr.StartSandbox(r.Context(), r.PathValue("id"))
	if err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	writeJSON(w, http.StatusOK, topo)
}

func (s *Server) handleListPortForwards(w http.ResponseWriter, r *http.Request) {
	list, err := s.mgr.ListPortForwards(r.PathValue("id"), r.PathValue("node"))
	if err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"forwards": list})
}

func (s *Server) handleAddPortForward(w http.ResponseWriter, r *http.Request) {
	var spec sandbox.PortForwardSpec
	if err := json.NewDecoder(r.Body).Decode(&spec); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	fwd, err := s.mgr.AddPortForward(r.PathValue("id"), r.PathValue("node"), spec)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	writeJSON(w, http.StatusCreated, fwd)
}

func (s *Server) handleRemovePortForward(w http.ResponseWriter, r *http.Request) {
	fwdID, err := strconv.Atoi(r.PathValue("fwd"))
	if err != nil {
		writeErr(w, http.StatusBadRequest, fmt.Errorf("invalid forward id %q", r.PathValue("fwd")))
		return
	}
	if err := s.mgr.RemovePortForward(r.PathValue("id"), r.PathValue("node"), fwdID); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"deleted": fwdID})
}

func (s *Server) handleResumeSandbox(w http.ResponseWriter, r *http.Request) {
	if err := s.mgr.ResumeSandbox(r.PathValue("id")); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"state": "running"})
}

func (s *Server) handleSaveCheckpoint(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Label string `json:"label"`
	}
	_ = json.NewDecoder(r.Body).Decode(&req)
	if err := s.mgr.SaveCheckpoint(r.Context(), r.PathValue("id"), req.Label); err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	if req.Label == "" {
		req.Label = "init"
	}
	writeJSON(w, http.StatusOK, map[string]any{"checkpoint": req.Label, "status": "saved"})
}

func (s *Server) handleResetCheckpoint(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Label string `json:"label"`
	}
	_ = json.NewDecoder(r.Body).Decode(&req)
	topo, err := s.mgr.ResetToCheckpoint(r.Context(), r.PathValue("id"), req.Label)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, http.StatusOK, topo)
}

func (s *Server) handleAddNode(w http.ResponseWriter, r *http.Request) {
	var spec sandbox.NodeSpec
	if err := json.NewDecoder(r.Body).Decode(&spec); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	node, err := s.mgr.AddNode(r.Context(), r.PathValue("id"), spec)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	writeJSON(w, http.StatusCreated, node)
}

func (s *Server) handleRemoveNode(w http.ResponseWriter, r *http.Request) {
	if err := s.mgr.RemoveNode(r.PathValue("id"), r.PathValue("node")); err != nil {
		writeErr(w, http.StatusNotFound, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"removed": r.PathValue("node")})
}

func (s *Server) handleAddExternal(w http.ResponseWriter, r *http.Request) {
	var spec sandbox.ExternalSpec
	if err := json.NewDecoder(r.Body).Decode(&spec); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	node, err := s.mgr.AddExternal(r.PathValue("id"), spec)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	writeJSON(w, http.StatusCreated, node)
}

func (s *Server) handleConnectLink(w http.ResponseWriter, r *http.Request) {
	var spec sandbox.LinkSpec
	if err := json.NewDecoder(r.Body).Decode(&spec); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	link, err := s.mgr.ConnectLink(r.PathValue("id"), spec)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	writeJSON(w, http.StatusCreated, link)
}

func (s *Server) handleDisconnectLink(w http.ResponseWriter, r *http.Request) {
	if err := s.mgr.DisconnectLink(r.PathValue("id"), r.PathValue("link")); err != nil {
		writeErr(w, http.StatusNotFound, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"disconnected": r.PathValue("link")})
}

func (s *Server) handleImpairLink(w http.ResponseWriter, r *http.Request) {
	var req struct {
		dataplane.ImpairmentConfig
		FlapMs int `json:"flap_ms"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	if err := s.mgr.ImpairLink(r.PathValue("id"), r.PathValue("link"), req.ImpairmentConfig, req.FlapMs); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"status": "updated"})
}

func (s *Server) handleCaptureLink(w http.ResponseWriter, r *http.Request) {
	durMs, _ := strconv.Atoi(r.URL.Query().Get("duration_ms"))
	if durMs <= 0 {
		durMs = 2000
	}
	maxPkts, _ := strconv.Atoi(r.URL.Query().Get("max_packets"))
	if maxPkts <= 0 {
		maxPkts = 100
	}
	format := r.URL.Query().Get("format")
	if format == "pcap" {
		var buf bytes.Buffer
		if _, err := s.mgr.CaptureLink(r.PathValue("id"), r.PathValue("link"), time.Duration(durMs)*time.Millisecond, maxPkts, &buf); err != nil {
			writeErr(w, http.StatusBadRequest, err)
			return
		}
		w.Header().Set("Content-Type", "application/vnd.tcpdump.pcap")
		w.Header().Set("Content-Disposition", "attachment; filename=capture.pcap")
		_, _ = w.Write(buf.Bytes())
		return
	}
	pkts, err := s.mgr.CaptureLink(r.PathValue("id"), r.PathValue("link"), time.Duration(durMs)*time.Millisecond, maxPkts, nil)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"packets": pkts})
}

func (s *Server) handleStreamCaptureLink(w http.ResponseWriter, r *http.Request) {
	flusher, _ := w.(http.Flusher)
	w.Header().Set("Content-Type", "application/vnd.tcpdump.pcap")
	w.Header().Set("Cache-Control", "no-cache")
	w.WriteHeader(http.StatusOK)
	flushFn := func() {
		if flusher != nil {
			flusher.Flush()
		}
	}
	_ = s.mgr.StreamCaptureLink(r.PathValue("id"), r.PathValue("link"), w, flushFn, r.Context().Done())
}

func (s *Server) handleExecNode(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Commands   []string `json:"commands"`
		Command    string   `json:"command"`
		Transport  string   `json:"transport"`
		TimeoutSec int      `json:"timeout_sec"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	if req.Command != "" && len(req.Commands) == 0 {
		req.Commands = []string{req.Command}
	}
	timeout := time.Duration(req.TimeoutSec) * time.Second
	res, usedTransport, err := s.mgr.ExecNode(r.Context(), r.PathValue("id"), r.PathValue("node"), req.Commands, req.Transport, timeout)
	if err != nil {
		writeJSON(w, http.StatusOK, map[string]any{"transport": usedTransport, "results": res, "error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"transport": usedTransport, "results": res})
}

func (s *Server) handlePushConfig(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Lines      []string `json:"lines"`
		Commit     *bool    `json:"commit"`
		TimeoutSec int      `json:"timeout_sec"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	commit := true
	if req.Commit != nil {
		commit = *req.Commit
	}
	res, err := s.mgr.PushConfig(r.Context(), r.PathValue("id"), r.PathValue("node"), req.Lines, commit, time.Duration(req.TimeoutSec)*time.Second)
	if err != nil {
		writeJSON(w, http.StatusOK, map[string]any{"results": res, "error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"results": res})
}

func (s *Server) handleGetConfig(w http.ResponseWriter, r *http.Request) {
	cfg, err := s.mgr.GetConfig(r.Context(), r.PathValue("id"), r.PathValue("node"))
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"config": cfg})
}

func (s *Server) handleRawConsole(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Input       string `json:"input"`
		ExpectRegex string `json:"expect_regex"`
		TimeoutMs   int    `json:"timeout_ms"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	out, matched, err := s.mgr.RawConsole(r.Context(), r.PathValue("id"), r.PathValue("node"), req.Input, req.ExpectRegex, time.Duration(req.TimeoutMs)*time.Millisecond)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"output": out, "matched": matched})
}

func (s *Server) handleConsoleLog(w http.ResponseWriter, r *http.Request) {
	hub, err := s.mgr.ConsoleHub(r.PathValue("id"), r.PathValue("node"))
	if err != nil {
		writeErr(w, http.StatusNotFound, err)
		return
	}
	bytesLimit, _ := strconv.Atoi(r.URL.Query().Get("bytes"))
	if bytesLimit <= 0 {
		bytesLimit = 16384
	}
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	_, _ = w.Write([]byte(hub.RecentLog(bytesLimit)))
}

func (s *Server) handleConsoleWS(w http.ResponseWriter, r *http.Request) {
	hub, err := s.mgr.ConsoleHub(r.PathValue("id"), r.PathValue("node"))
	if err != nil {
		writeErr(w, http.StatusNotFound, err)
		return
	}
	conn, err := s.upgrader.Upgrade(w, r, nil)
	if err != nil {
		return
	}
	defer conn.Close()

	if tail := hub.RecentLog(2048); tail != "" {
		_ = conn.WriteMessage(websocket.TextMessage, []byte(tail))
	}

	ch, unsub := hub.Subscribe()
	defer unsub()

	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			select {
			case chunk, ok := <-ch:
				if !ok {
					return
				}
				if err := conn.WriteMessage(websocket.TextMessage, chunk); err != nil {
					return
				}
			case <-done:
				return
			}
		}
	}()

	for {
		_, msg, err := conn.ReadMessage()
		if err != nil {
			return
		}
		_ = hub.Write(msg)
	}
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

func writeErr(w http.ResponseWriter, code int, err error) {
	writeJSON(w, code, map[string]any{"error": err.Error()})
}
