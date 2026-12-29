package sandbox

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"runtime"
	"strconv"
	"strings"
	"time"

	"netsim/internal/console"
	"netsim/internal/dataplane"
	"netsim/internal/runtime/ensppod"
	"netsim/internal/template"
)

// HostInfo reports live compute capacity and template readiness of a netsimd node.
type HostInfo struct {
	Name           string   `json:"name"`
	Hostname       string   `json:"hostname"`
	BaseURL        string   `json:"base_url,omitempty"`
	TunnelIP       string   `json:"tunnel_ip"`
	CPUCores       int      `json:"cpu_cores"`
	RAMTotalMB     int64    `json:"ram_total_mb"`
	RAMAvailMB     int64    `json:"ram_avail_mb"`
	ReadyTemplates []string `json:"ready_templates"`
	ActiveSandboxes int     `json:"active_sandboxes"`
	Online         bool     `json:"online"`
	Error          string   `json:"error,omitempty"`
}

// RemoteWorker is a lightweight HTTP/JSON client to a remote netsimd compute worker.
type RemoteWorker struct {
	Name     string
	BaseURL  string
	TunnelIP string
	client   *http.Client
}

func NewRemoteWorker(name, baseURL, tunnelIP string) *RemoteWorker {
	baseURL = strings.TrimRight(baseURL, "/")
	if tunnelIP == "" {
		// Derive IP/host from BaseURL
		u := strings.TrimPrefix(strings.TrimPrefix(baseURL, "http://"), "https://")
		if host, _, err := net.SplitHostPort(u); err == nil {
			tunnelIP = host
		} else {
			tunnelIP = u
		}
	}
	return &RemoteWorker{
		Name:     name,
		BaseURL:  baseURL,
		TunnelIP: tunnelIP,
		client: &http.Client{
			Timeout: 900 * time.Second,
			// Bypass system HTTP_PROXY for direct LAN/VPN worker communication
			Transport: &http.Transport{
				Proxy:               nil,
				MaxIdleConnsPerHost: 32,
				IdleConnTimeout:     90 * time.Second,
			},
		},
	}
}

func (w *RemoteWorker) doJSON(ctx context.Context, method, path string, reqBody, respOut any) error {
	var body io.Reader
	if reqBody != nil {
		b, err := json.Marshal(reqBody)
		if err != nil {
			return err
		}
		body = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, w.BaseURL+path, body)
	if err != nil {
		return err
	}
	if reqBody != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := w.client.Do(req)
	if err != nil {
		return fmt.Errorf("worker %s %s %s: %w", w.Name, method, path, err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		return err
	}
	if resp.StatusCode >= 400 {
		return fmt.Errorf("worker %s %s %s HTTP %d: %s", w.Name, method, path, resp.StatusCode, strings.TrimSpace(string(raw)))
	}
	if respOut != nil && len(raw) > 0 {
		if err := json.Unmarshal(raw, respOut); err != nil {
			return fmt.Errorf("worker %s decode %s: %w", w.Name, path, err)
		}
	}
	return nil
}

func (w *RemoteWorker) HostInfo(ctx context.Context) (*HostInfo, error) {
	var info HostInfo
	if err := w.doJSON(ctx, http.MethodGet, "/api/v1/host", nil, &info); err != nil {
		return &HostInfo{
			Name:     w.Name,
			BaseURL:  w.BaseURL,
			TunnelIP: w.TunnelIP,
			Online:   false,
			Error:    err.Error(),
		}, err
	}
	info.Name = w.Name
	info.BaseURL = w.BaseURL
	if info.TunnelIP == "" {
		info.TunnelIP = w.TunnelIP
	}
	info.Online = true
	return &info, nil
}

func (w *RemoteWorker) Templates(ctx context.Context) ([]*template.Template, error) {
	var out struct {
		Templates []*template.Template `json:"templates"`
	}
	if err := w.doJSON(ctx, http.MethodGet, "/api/v1/templates", nil, &out); err != nil {
		return nil, err
	}
	return out.Templates, nil
}

func (w *RemoteWorker) CreateSandbox(ctx context.Context, name string) (string, error) {
	var topo TopologySnapshot
	if err := w.doJSON(ctx, http.MethodPost, "/api/v1/sandboxes", CreateSandboxSpec{Name: name}, &topo); err != nil {
		return "", err
	}
	return topo.SandboxID, nil
}

func (w *RemoteWorker) DestroySandbox(ctx context.Context, remoteSbxID string) error {
	return w.doJSON(ctx, http.MethodDelete, "/api/v1/sandboxes/"+remoteSbxID, nil, nil)
}

func (w *RemoteWorker) AddNode(ctx context.Context, remoteSbxID string, spec NodeSpec) (*NodeView, error) {
	spec.Worker = "local" // Force execution locally on the target worker
	var nv NodeView
	if err := w.doJSON(ctx, http.MethodPost, fmt.Sprintf("/api/v1/sandboxes/%s/nodes", remoteSbxID), spec, &nv); err != nil {
		return nil, err
	}
	return &nv, nil
}

func (w *RemoteWorker) RemoveNode(ctx context.Context, remoteSbxID, nodeID string) error {
	return w.doJSON(ctx, http.MethodDelete, fmt.Sprintf("/api/v1/sandboxes/%s/nodes/%s", remoteSbxID, nodeID), nil, nil)
}

func (w *RemoteWorker) AddExternal(ctx context.Context, remoteSbxID string, spec ExternalSpec) (*NodeView, error) {
	var nv NodeView
	if err := w.doJSON(ctx, http.MethodPost, fmt.Sprintf("/api/v1/sandboxes/%s/externals", remoteSbxID), spec, &nv); err != nil {
		return nil, err
	}
	return &nv, nil
}

func (w *RemoteWorker) ConnectLink(ctx context.Context, remoteSbxID string, spec LinkSpec) (*LinkView, error) {
	var lv LinkView
	if err := w.doJSON(ctx, http.MethodPost, fmt.Sprintf("/api/v1/sandboxes/%s/links", remoteSbxID), spec, &lv); err != nil {
		return nil, err
	}
	return &lv, nil
}

func (w *RemoteWorker) DisconnectLink(ctx context.Context, remoteSbxID, linkID string) error {
	return w.doJSON(ctx, http.MethodDelete, fmt.Sprintf("/api/v1/sandboxes/%s/links/%s", remoteSbxID, linkID), nil, nil)
}

func (w *RemoteWorker) ImpairLink(ctx context.Context, remoteSbxID, linkID string, imp dataplane.ImpairmentConfig, flapMs int) error {
	body := map[string]any{
		"delay_ms":       imp.DelayMs,
		"jitter_ms":      imp.JitterMs,
		"loss_pct":       imp.LossPct,
		"bandwidth_kbps": imp.BandwidthKbps,
		"drop_all":       imp.DropAll,
		"flap_ms":        flapMs,
	}
	return w.doJSON(ctx, http.MethodPatch, fmt.Sprintf("/api/v1/sandboxes/%s/links/%s/impair", remoteSbxID, linkID), body, nil)
}

func (w *RemoteWorker) CaptureLink(ctx context.Context, remoteSbxID, linkID string, durMs, maxPkts int) ([]dataplane.PacketSummary, error) {
	var out struct {
		Packets []dataplane.PacketSummary `json:"packets"`
	}
	path := fmt.Sprintf("/api/v1/sandboxes/%s/links/%s/capture?duration_ms=%d&max_packets=%d", remoteSbxID, linkID, durMs, maxPkts)
	if err := w.doJSON(ctx, http.MethodGet, path, nil, &out); err != nil {
		return nil, err
	}
	return out.Packets, nil
}

func (w *RemoteWorker) ExecNode(ctx context.Context, remoteSbxID, nodeID string, cmds []string, transport string, timeoutSec int) ([]console.CommandResult, string, error) {
	var out struct {
		Transport string                  `json:"transport"`
		Results   []console.CommandResult `json:"results"`
		Error     string                  `json:"error"`
	}
	body := map[string]any{"commands": cmds, "transport": transport, "timeout_sec": timeoutSec}
	if err := w.doJSON(ctx, http.MethodPost, fmt.Sprintf("/api/v1/sandboxes/%s/nodes/%s/exec", remoteSbxID, nodeID), body, &out); err != nil {
		return nil, "", err
	}
	var err error
	if out.Error != "" {
		err = fmt.Errorf("%s", out.Error)
	}
	return out.Results, out.Transport, err
}

func (w *RemoteWorker) PushConfig(ctx context.Context, remoteSbxID, nodeID string, lines []string, commit bool, timeoutSec int) ([]console.CommandResult, error) {
	var out struct {
		Results []console.CommandResult `json:"results"`
		Error   string                  `json:"error"`
	}
	body := map[string]any{"lines": lines, "commit": commit, "timeout_sec": timeoutSec}
	if err := w.doJSON(ctx, http.MethodPost, fmt.Sprintf("/api/v1/sandboxes/%s/nodes/%s/config", remoteSbxID, nodeID), body, &out); err != nil {
		return nil, err
	}
	if out.Error != "" {
		return out.Results, fmt.Errorf("%s", out.Error)
	}
	return out.Results, nil
}

func (w *RemoteWorker) GetConfig(ctx context.Context, remoteSbxID, nodeID string) (string, error) {
	var out struct {
		Config string `json:"config"`
	}
	if err := w.doJSON(ctx, http.MethodGet, fmt.Sprintf("/api/v1/sandboxes/%s/nodes/%s/config", remoteSbxID, nodeID), nil, &out); err != nil {
		return "", err
	}
	return out.Config, nil
}

func (w *RemoteWorker) RawConsole(ctx context.Context, remoteSbxID, nodeID, input, expectRegex string, timeoutMs int) (string, bool, error) {
	var out struct {
		Output  string `json:"output"`
		Matched bool   `json:"matched"`
	}
	body := map[string]any{"input": input, "expect_regex": expectRegex, "timeout_ms": timeoutMs}
	if err := w.doJSON(ctx, http.MethodPost, fmt.Sprintf("/api/v1/sandboxes/%s/nodes/%s/raw", remoteSbxID, nodeID), body, &out); err != nil {
		return "", false, err
	}
	return out.Output, out.Matched, nil
}

func (w *RemoteWorker) BakePodSnapshot(ctx context.Context, tplID string, count, picSlot int, force bool) (*ensppod.PodSnapshotMeta, error) {
	var out ensppod.PodSnapshotMeta
	body := map[string]any{
		"template": tplID,
		"count":    count,
		"pic_slot": picSlot,
		"worker":   "local",
		"force":    force,
	}
	if err := w.doJSON(ctx, http.MethodPost, "/api/v1/pods/bake", body, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (w *RemoteWorker) ListPodSnapshots(ctx context.Context) ([]ensppod.PodSnapshotMeta, error) {
	var out struct {
		Snapshots []ensppod.PodSnapshotMeta `json:"snapshots"`
	}
	if err := w.doJSON(ctx, http.MethodGet, "/api/v1/pods/snapshots", nil, &out); err != nil {
		return nil, err
	}
	return out.Snapshots, nil
}

func (w *RemoteWorker) DeletePodSnapshot(ctx context.Context, name string) error {
	return w.doJSON(ctx, http.MethodDelete, fmt.Sprintf("/api/v1/pods/snapshots/%s", name), nil, nil)
}

func (w *RemoteWorker) SimplePost(ctx context.Context, path string, body any) error {
	return w.doJSON(ctx, http.MethodPost, path, body, nil)
}

func readMemInfoMB() (totalMB, availMB int64) {
	f, err := os.Open("/proc/meminfo")
	if err != nil {
		return 0, 0
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := sc.Text()
		fields := strings.Fields(line)
		if len(fields) < 2 {
			continue
		}
		v, err := strconv.ParseInt(fields[1], 10, 64)
		if err != nil {
			continue
		}
		switch fields[0] {
		case "MemTotal:":
			totalMB = v / 1024
		case "MemAvailable:":
			availMB = v / 1024
		}
	}
	return totalMB, availMB
}

// LocalHostInfo returns live hardware & template metrics for this netsimd host.
func (m *Manager) LocalHostInfo() HostInfo {
	host, _ := os.Hostname()
	totalMB, availMB := readMemInfoMB()
	var ready []string
	for _, tpl := range m.templates.List() {
		if tpl.Ready {
			ready = append(ready, tpl.ID)
		}
	}
	m.mu.RLock()
	active := len(m.sandboxes)
	m.mu.RUnlock()

	return HostInfo{
		Name:            "local",
		Hostname:        host,
		TunnelIP:        m.tunnelIP,
		CPUCores:        runtime.NumCPU(),
		RAMTotalMB:      totalMB,
		RAMAvailMB:      availMB,
		ReadyTemplates:  ready,
		ActiveSandboxes: active,
		Online:          true,
	}
}

// RegisterWorker registers a remote netsimd compute worker (e.g. worker1 -> http://10.0.0.20:18080).
func (m *Manager) RegisterWorker(name, baseURL, tunnelIP string) *RemoteWorker {
	w := NewRemoteWorker(name, baseURL, tunnelIP)
	m.mu.Lock()
	if m.workers == nil {
		m.workers = make(map[string]*RemoteWorker)
	}
	m.workers[name] = w
	m.mu.Unlock()
	return w
}

// ListWorkers returns live HostInfo for local + all registered remote workers.
func (m *Manager) ListWorkers(ctx context.Context) []HostInfo {
	res := []HostInfo{m.LocalHostInfo()}
	m.mu.RLock()
	workers := make([]*RemoteWorker, 0, len(m.workers))
	for _, w := range m.workers {
		workers = append(workers, w)
	}
	m.mu.RUnlock()
	for _, w := range workers {
		info, _ := w.HostInfo(ctx)
		if info != nil {
			res = append(res, *info)
		}
	}
	return res
}

// pickWorker implements CPU/RAM-aware scheduling between local (fast Ryzen CPU) and remote workers (large RAM + 45+ images).
func (m *Manager) pickWorker(ctx context.Context, spec NodeSpec) (*RemoteWorker, error) {
	if spec.Worker == "local" {
		return nil, nil
	}
	m.mu.RLock()
	workers := make(map[string]*RemoteWorker, len(m.workers))
	for k, v := range m.workers {
		workers[k] = v
	}
	m.mu.RUnlock()

	if spec.Worker != "" && spec.Worker != "auto" {
		w, ok := workers[spec.Worker]
		if !ok {
			return nil, fmt.Errorf("worker %q not registered", spec.Worker)
		}
		return w, nil
	}

	// Auto mode:
	localTpl, localOK := m.templates.Get(spec.Template)
	localInfo := m.LocalHostInfo()

	// Containers, lightweight local templates (<=2GB RAM), and eNSP Pro templates in shared Pod (~1.8GB/node)
	// prefer local fast Ryzen CPU when RAM headroom >= 4.5GB!
	if localOK && localTpl.Ready {
		if localTpl.Type == "container" {
			return nil, nil
		}
		effectiveRAM := int64(localTpl.RAM)
		if localTpl.IsENSPPro() && spec.Driver != "qemu" {
			effectiveRAM = 1800
		}
		if effectiveRAM <= 2048 && localInfo.RAMAvailMB-effectiveRAM >= 4500 {
			return nil, nil
		}
	}

	// For memory-heavy templates (e.g. NE8000/CSR1000v 4GB) or templates only installed on remote 58,
	// pick the online remote worker with the most available RAM that has this template ready!
	var bestWorker *RemoteWorker
	var bestAvailMB int64 = -1
	tplLower := strings.ToLower(spec.Template)
	for _, w := range workers {
		info, err := w.HostInfo(ctx)
		if err != nil || !info.Online {
			continue
		}
		hasTpl := false
		for _, tid := range info.ReadyTemplates {
			if strings.EqualFold(tid, spec.Template) || strings.HasSuffix(strings.ToLower(tid), tplLower) {
				hasTpl = true
				break
			}
		}
		if !hasTpl {
			continue
		}
		// Prefer remote if local doesn't have the image OR remote has significantly more free RAM
		if (!localOK || !localTpl.Ready || info.RAMAvailMB > localInfo.RAMAvailMB) && info.RAMAvailMB > bestAvailMB {
			bestAvailMB = info.RAMAvailMB
			bestWorker = w
		}
	}
	if bestWorker != nil {
		return bestWorker, nil
	}

	// Fallback to local if available
	if localOK && localTpl.Ready {
		return nil, nil
	}
	return nil, fmt.Errorf("template %q not ready on local or any registered worker", spec.Template)
}

func rewriteHost(addr, newHost string) string {
	if addr == "" || newHost == "" {
		return addr
	}
	_, port, err := net.SplitHostPort(addr)
	if err != nil {
		return addr
	}
	return net.JoinHostPort(newHost, port)
}
