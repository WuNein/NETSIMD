package sandbox

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"fmt"
	"log"
	"os"
	"sort"
	"strings"
	"sync"
	"time"

	"netsim/internal/console"
)

// ExportedConfigs holds running configurations fetched from all active CLI nodes in a sandbox.
type ExportedConfigs struct {
	SandboxID  string            `json:"sandbox_id"`
	Name       string            `json:"name"`
	ExportedAt time.Time         `json:"exported_at"`
	Configs    map[string]string `json:"configs"`
	Errors     map[string]string `json:"errors,omitempty"`
}

// resolveStartupConfigLines reads either inline multi-line text or an existing file path
// and returns clean non-empty command/config lines.
func resolveStartupConfigLines(raw string) ([]string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return nil, nil
	}
	content := raw
	if !strings.Contains(trimmed, "\n") {
		if info, err := os.Stat(trimmed); err == nil && !info.IsDir() {
			data, err := os.ReadFile(trimmed)
			if err != nil {
				return nil, fmt.Errorf("read startup_config %q: %w", trimmed, err)
			}
			content = string(data)
		}
	}

	var lines []string
	for _, ln := range strings.Split(strings.ReplaceAll(content, "\r\n", "\n"), "\n") {
		s := strings.TrimRight(ln, " \t")
		st := strings.TrimSpace(s)
		if st == "" || st == "#" || st == "!" || strings.HasPrefix(st, "# ") || strings.HasPrefix(st, "! ") {
			continue
		}
		lines = append(lines, s)
	}
	return lines, nil
}

// ApplyStartupConfig pushes NodeSpec.StartupConfig (file path or inline text) onto a running node.
func (m *Manager) ApplyStartupConfig(ctx context.Context, sandboxID, nodeID string) error {
	mn, err := m.getNode(sandboxID, nodeID)
	if err != nil {
		return err
	}
	if mn.nodeSpec == nil || strings.TrimSpace(mn.nodeSpec.StartupConfig) == "" {
		return nil
	}
	lines, err := resolveStartupConfigLines(mn.nodeSpec.StartupConfig)
	if err != nil {
		return err
	}
	if len(lines) == 0 {
		return nil
	}

	if mn.driver == "container" && mn.ctr != nil {
		_, _, err := m.ExecNode(ctx, sandboxID, nodeID, lines, "docker_exec", 60*time.Second)
		return err
	}
	if mn.remoteWorker != nil {
		_, err := m.PushConfig(ctx, sandboxID, nodeID, lines, true, 90*time.Second)
		return err
	}
	if mn.hub == nil || mn.template == nil {
		return fmt.Errorf("node %q (driver=%s) does not support startup_config push", nodeID, mn.driver)
	}

	profile := console.ProfileForVendor(mn.template.Vendor)
	if _, err := mn.hub.WaitReady(ctx, profile, 180*time.Second); err != nil {
		return fmt.Errorf("wait ready for startup_config on %s: %w", nodeID, err)
	}
	_, err = m.PushConfig(ctx, sandboxID, nodeID, lines, true, 90*time.Second)
	return err
}

// ExportConfigs fetches the live running configuration from every running QEMU / eNSP-Pod node
// in parallel and returns a structured map of nodeID -> running config.
func (m *Manager) ExportConfigs(ctx context.Context, sandboxID string) (*ExportedConfigs, error) {
	sbx, err := m.getSandbox(sandboxID)
	if err != nil {
		return nil, err
	}

	sbx.mu.RLock()
	name := sbx.name
	var targetIDs []string
	for id, mn := range sbx.nodes {
		if !mn.isRunning() {
			continue
		}
		if mn.driver == "qemu" || mn.driver == "ensp-pod" || mn.remoteWorker != nil {
			targetIDs = append(targetIDs, id)
		}
	}
	sbx.mu.RUnlock()
	sort.Strings(targetIDs)

	out := &ExportedConfigs{
		SandboxID:  sandboxID,
		Name:       name,
		ExportedAt: time.Now().UTC(),
		Configs:    make(map[string]string, len(targetIDs)),
	}
	if len(targetIDs) == 0 {
		return out, nil
	}

	var mu sync.Mutex
	var wg sync.WaitGroup
	for _, nid := range targetIDs {
		wg.Add(1)
		go func(nodeID string) {
			defer wg.Done()
			nctx, cancel := context.WithTimeout(ctx, 45*time.Second)
			defer cancel()
			cfg, gerr := m.GetConfig(nctx, sandboxID, nodeID)
			mu.Lock()
			defer mu.Unlock()
			if gerr != nil {
				if out.Errors == nil {
					out.Errors = make(map[string]string)
				}
				out.Errors[nodeID] = gerr.Error()
				return
			}
			out.Configs[nodeID] = cfg
		}(nid)
	}
	wg.Wait()
	return out, nil
}

// ExportConfigBundleTarGz builds a reproducible .tar.gz archive containing:
//   - lab.json (portable *.lab.json with startup_config pointing to configs/<node>.cfg)
//   - configs/<node>.cfg for every successfully exported node
//   - export_report.json (metadata and any per-node warnings)
func (m *Manager) ExportConfigBundleTarGz(ctx context.Context, sandboxID string) ([]byte, *ExportedConfigs, error) {
	ec, err := m.ExportConfigs(ctx, sandboxID)
	if err != nil {
		return nil, nil, err
	}
	labSpec, err := m.ExportLabSpec(sandboxID)
	if err != nil {
		return nil, nil, err
	}

	for i := range labSpec.Nodes {
		nid := labSpec.Nodes[i].ID
		if cfg, ok := ec.Configs[nid]; ok && strings.TrimSpace(cfg) != "" {
			labSpec.Nodes[i].StartupConfig = fmt.Sprintf("configs/%s.cfg", nid)
		}
	}

	labJSON, err := json.MarshalIndent(labSpec, "", "  ")
	if err != nil {
		return nil, nil, err
	}
	labJSON = append(labJSON, '\n')

	reportJSON, err := json.MarshalIndent(map[string]any{
		"sandbox_id":     ec.SandboxID,
		"name":           ec.Name,
		"exported_at":    ec.ExportedAt,
		"exported_nodes": sortedKeys(ec.Configs),
		"errors":         ec.Errors,
	}, "", "  ")
	if err != nil {
		return nil, nil, err
	}
	reportJSON = append(reportJSON, '\n')

	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	now := time.Now().UTC()

	writeEntry := func(path string, data []byte) error {
		hdr := &tar.Header{
			Name:    path,
			Mode:    0644,
			Size:    int64(len(data)),
			ModTime: now,
		}
		if err := tw.WriteHeader(hdr); err != nil {
			return err
		}
		_, err := tw.Write(data)
		return err
	}

	if err := writeEntry("lab.json", labJSON); err != nil {
		return nil, nil, err
	}
	if err := writeEntry("export_report.json", reportJSON); err != nil {
		return nil, nil, err
	}
	for _, nid := range sortedKeys(ec.Configs) {
		cfg := ec.Configs[nid]
		if !strings.HasSuffix(cfg, "\n") {
			cfg += "\n"
		}
		if err := writeEntry(fmt.Sprintf("configs/%s.cfg", nid), []byte(cfg)); err != nil {
			return nil, nil, err
		}
	}

	if err := tw.Close(); err != nil {
		return nil, nil, err
	}
	if err := gz.Close(); err != nil {
		return nil, nil, err
	}
	return buf.Bytes(), ec, nil
}

func sortedKeys(m map[string]string) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

func (m *Manager) maybeApplyStartupConfig(ctx context.Context, sandboxID, nodeID string, spec NodeSpec) {
	if spec.ReuseOverlays || strings.TrimSpace(spec.StartupConfig) == "" {
		return
	}
	if err := m.ApplyStartupConfig(ctx, sandboxID, nodeID); err != nil {
		log.Printf("[netsimd] warning: startup_config on %s/%s failed: %v", sandboxID, nodeID, err)
	} else {
		log.Printf("[netsimd] applied startup_config to %s/%s", sandboxID, nodeID)
	}
}
