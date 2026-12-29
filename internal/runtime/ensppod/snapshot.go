package ensppod

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"netsim/internal/runtime/qemu"
)

// PrebakedNode describes one eNSP Pro container already booted and ready inside a Golden Pod Snapshot.
type PrebakedNode struct {
	Alias      string   `json:"alias"`
	SlotIdx    uint8    `json:"slot_idx"`
	SysMAC     string   `json:"sys_mac"`
	Interfaces []string `json:"interfaces"`
}

// PodSnapshotMeta stores hardware + prebaked container metadata for an ensp-pod Golden Snapshot.
type PodSnapshotMeta struct {
	Name          string         `json:"name"`
	TemplateID    string         `json:"template_id"`
	NodeCount     int            `json:"node_count"`
	PICSlot       int            `json:"pic_slot"`
	MaxRAMMB      int            `json:"max_ram_mb"`
	CPUs          int            `json:"cpus"`
	BaseOverlay   string         `json:"base_overlay"`
	AgentSHA256   string         `json:"agent_sha256"`
	CreatedAt     time.Time      `json:"created_at"`
	BootSecs      float64        `json:"boot_secs"`
	PrebakedNodes []PrebakedNode `json:"prebaked_nodes"`
	DiskBytes     int64          `json:"disk_bytes,omitempty"`
	StateBytes    int64          `json:"state_bytes,omitempty"`
	Worker        string         `json:"worker,omitempty"`
}

// PodSnapshotName returns the canonical snapshot directory name, e.g. "huaweine8000-n4-slot5".
func PodSnapshotName(tplID string, count, picSlot int) string {
	return fmt.Sprintf("%s-n%d-slot%d", tplID, count, picSlot)
}

func GoldenPodsDir(dataDir string) string {
	return filepath.Join(dataDir, "golden-pods")
}

func currentAgentSHA256() string {
	sum := sha256.Sum256([]byte(podAgentScript))
	return hex.EncodeToString(sum[:8])
}

// ListPodSnapshots returns all valid baked Pod snapshots stored under <dataDir>/golden-pods.
func ListPodSnapshots(dataDir string) ([]PodSnapshotMeta, error) {
	dir := GoldenPodsDir(dataDir)
	entries, err := os.ReadDir(dir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	var out []PodSnapshotMeta
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		snapDir := filepath.Join(dir, e.Name())
		metaPath := filepath.Join(snapDir, "meta.json")
		raw, err := os.ReadFile(metaPath)
		if err != nil {
			continue
		}
		var m PodSnapshotMeta
		if err := json.Unmarshal(raw, &m); err != nil {
			continue
		}
		// Ensure both pod.qcow2 and vmstate exist
		dst, err1 := os.Stat(filepath.Join(snapDir, "pod.qcow2"))
		sst, err2 := os.Stat(filepath.Join(snapDir, "vmstate"))
		if err1 != nil || err2 != nil {
			continue
		}
		m.DiskBytes = dst.Size()
		m.StateBytes = sst.Size()
		if m.Name == "" {
			m.Name = e.Name()
		}
		out = append(out, m)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].TemplateID != out[j].TemplateID {
			return out[i].TemplateID < out[j].TemplateID
		}
		if out[i].PICSlot != out[j].PICSlot {
			return out[i].PICSlot < out[j].PICSlot
		}
		return out[i].NodeCount > out[j].NodeCount
	})
	return out, nil
}

// FindBestSnapshot locates a matching baked Pod snapshot for (tplID, picSlot).
// If exactName is non-empty, only that snapshot name is matched; otherwise the largest
// compatible snapshot (preferring >= minNodes if minNodes > 0) is chosen.
func FindBestSnapshot(dataDir, tplID string, picSlot int, exactName string) (*PodSnapshotMeta, string) {
	all, err := ListPodSnapshots(dataDir)
	if err != nil || len(all) == 0 {
		return nil, ""
	}
	for i := range all {
		m := &all[i]
		if exactName != "" {
			if m.Name == exactName {
				return m, filepath.Join(GoldenPodsDir(dataDir), m.Name)
			}
			continue
		}
		if m.TemplateID == tplID && m.PICSlot == picSlot {
			return m, filepath.Join(GoldenPodsDir(dataDir), m.Name)
		}
	}
	return nil, ""
}

// DeletePodSnapshot removes a baked Pod snapshot directory safely.
func DeletePodSnapshot(dataDir, name string) error {
	clean := filepath.Base(strings.TrimSpace(name))
	if clean == "" || clean == "." || clean == ".." {
		return fmt.Errorf("invalid snapshot name %q", name)
	}
	dir := filepath.Join(GoldenPodsDir(dataDir), clean)
	if _, err := os.Stat(dir); err != nil {
		return fmt.Errorf("pod snapshot %q not found", clean)
	}
	return os.RemoveAll(dir)
}

// SaveSnapshot pauses the Pod VM, copies its CoW overlay + agent disk, saves full
// QEMU RAM/device state via mapped-ram into dstDir/vmstate, and writes meta.json atomically.
func (p *Pod) SaveSnapshot(ctx context.Context, dstDir string, meta *PodSnapshotMeta) error {
	p.mu.Lock()
	if !p.running || p.qmp == nil {
		p.mu.Unlock()
		return fmt.Errorf("pod %s is not running", p.ID)
	}
	wasPaused := p.paused
	qmp := p.qmp
	overlayDisk := p.OverlayDisk
	agentDisk := p.AgentDisk
	p.mu.Unlock()

	tmpDir := dstDir + ".tmp"
	_ = os.RemoveAll(tmpDir)
	if err := os.MkdirAll(tmpDir, 0755); err != nil {
		return err
	}
	cleanupTmp := true
	defer func() {
		if cleanupTmp {
			_ = os.RemoveAll(tmpDir)
		}
	}()

	if !wasPaused {
		if err := qmp.Stop(); err != nil {
			return fmt.Errorf("pause pod before snapshot: %w", err)
		}
		p.mu.Lock()
		p.paused = true
		p.mu.Unlock()
	}

	t0 := time.Now()
	if err := copyFile(overlayDisk, filepath.Join(tmpDir, "pod.qcow2")); err != nil {
		return fmt.Errorf("copy pod overlay disk: %w", err)
	}
	if err := copyFile(agentDisk, filepath.Join(tmpDir, "agent.raw")); err != nil {
		return fmt.Errorf("copy pod agent disk: %w", err)
	}
	statePath := filepath.Join(tmpDir, "vmstate")
	if err := qmp.SaveStateToFile(ctx, statePath, true); err != nil {
		return fmt.Errorf("save pod vmstate: %w", err)
	}
	log.Printf("[ensp-pod] %s: saved snapshot vmstate + disk in %.1fs", p.ID, time.Since(t0).Seconds())

	meta.MaxRAMMB = p.MaxRAMMB
	meta.CPUs = p.CPUs
	meta.BaseOverlay = p.BaseOverlay
	meta.AgentSHA256 = currentAgentSHA256()
	meta.CreatedAt = time.Now()
	if raw, err := json.MarshalIndent(meta, "", "  "); err != nil {
		return err
	} else if err := os.WriteFile(filepath.Join(tmpDir, "meta.json"), raw, 0644); err != nil {
		return err
	}

	// Atomically replace target snapshot directory
	_ = os.RemoveAll(dstDir)
	if err := os.MkdirAll(filepath.Dir(dstDir), 0755); err != nil {
		return err
	}
	if err := os.Rename(tmpDir, dstDir); err != nil {
		return err
	}
	cleanupTmp = false

	if !wasPaused {
		if err := qmp.Cont(); err != nil {
			return fmt.Errorf("resume pod after snapshot: %w", err)
		}
		p.mu.Lock()
		p.paused = false
		p.mu.Unlock()
	}
	return nil
}

// StartFromSnapshot restores a shared Pod VM directly from a baked Golden Pod Snapshot
// in ~2-5 seconds (zero Linux/Docker/VRPv8 cold boot!).
func (p *Pod) StartFromSnapshot(ctx context.Context, snapDir string, meta *PodSnapshotMeta) error {
	p.mu.Lock()
	if p.running {
		p.mu.Unlock()
		return nil
	}
	// Hardware RAM/vCPU MUST match the saved vmstate exactly!
	p.MaxRAMMB = meta.MaxRAMMB
	p.CPUs = meta.CPUs
	p.mu.Unlock()

	t0 := time.Now()
	snapDisk := filepath.Join(snapDir, "pod.qcow2")
	snapAgent := filepath.Join(snapDir, "agent.raw")
	snapState := filepath.Join(snapDir, "vmstate")

	// Create instant ephemeral CoW overlay backed by immutable snapshot pod.qcow2
	_ = os.Remove(p.OverlayDisk)
	if out, err := exec.CommandContext(ctx, "qemu-img", "create", "-f", "qcow2",
		"-b", snapDisk, "-F", "qcow2", p.OverlayDisk).CombinedOutput(); err != nil {
		return fmt.Errorf("create snapshot overlay disk: %v (%s)", err, string(out))
	}
	if err := copyFile(snapAgent, p.AgentDisk); err != nil {
		return fmt.Errorf("copy snapshot agent disk: %w", err)
	}

	args := p.buildQemuArgs(true)
	cmd := exec.Command(qemuBinary(), args...)
	logFile, _ := os.Create(filepath.Join(p.WorkDir, "qemu.log"))
	if logFile != nil {
		cmd.Stdout = logFile
		cmd.Stderr = logFile
	}
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("start snapshot ensp-pod qemu: %w", err)
	}

	p.mu.Lock()
	p.cmd = cmd
	p.running = true
	p.paused = true
	p.mu.Unlock()

	qmpClient, err := qemu.DialQMP(ctx, p.QMPSock)
	if err != nil {
		_ = p.Stop()
		return fmt.Errorf("connect snapshot pod QMP: %w", err)
	}
	p.mu.Lock()
	p.qmp = qmpClient
	p.mu.Unlock()

	if err := qmpClient.LoadStateFromFile(ctx, snapState, true); err != nil {
		_ = p.Stop()
		return fmt.Errorf("load pod vmstate %s: %w", snapState, err)
	}
	if err := qmpClient.Cont(); err != nil {
		_ = p.Stop()
		return fmt.Errorf("resume restored pod: %w", err)
	}

	p.mu.Lock()
	p.paused = false
	p.fromSnapshot = meta.Name
	p.snapPICSlot = meta.PICSlot
	p.prebaked = append([]PrebakedNode(nil), meta.PrebakedNodes...)
	p.nodeSeq = len(meta.PrebakedNodes)
	p.mu.Unlock()

	// Verify pod_agent is immediately responsive inside the restored VM
	deadline := time.Now().Add(20 * time.Second)
	for time.Now().Before(deadline) {
		var resp struct {
			Status string `json:"status"`
		}
		hctx, hcancel := context.WithTimeout(ctx, 2*time.Second)
		err := p.doJSON(hctx, "GET", "/health", nil, &resp)
		hcancel()
		if err == nil && resp.Status == "ok" {
			log.Printf("[ensp-pod] %s: RESTORED from snapshot %q (%d prebaked nodes, slot=%d) in %.2fs (hostRSS=%dMB)!",
				p.ID, meta.Name, len(meta.PrebakedNodes), meta.PICSlot, time.Since(t0).Seconds(), p.HostRSSMB())
			return nil
		}
		select {
		case <-ctx.Done():
			_ = p.Stop()
			return ctx.Err()
		case <-time.After(100 * time.Millisecond):
		}
	}
	_ = p.Stop()
	return fmt.Errorf("restored pod agent /health timeout on port %d", p.AgentPort)
}

// ClaimPrebakedNode pops the next ready prebaked container from a snapshot-restored Pod.
// Returns (node, true) if one is available for picSlot; otherwise (nil, false) so caller
// seamlessly falls back to elastic dynamic container creation.
func (p *Pod) ClaimPrebakedNode(picSlot int) (*PrebakedNode, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if len(p.prebaked) == 0 || p.snapPICSlot != picSlot {
		return nil, false
	}
	n := p.prebaked[0]
	p.prebaked = p.prebaked[1:]
	p.activeNodes[n.Alias] = true
	return &n, true
}

func (p *Pod) FromSnapshot() string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.fromSnapshot
}

func copyFile(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.Create(dst)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		_ = out.Close()
		return err
	}
	return out.Close()
}
