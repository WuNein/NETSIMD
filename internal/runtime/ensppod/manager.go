package ensppod

import (
	"context"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"sync"
	"time"

	"netsim/internal/dataplane"
	"netsim/internal/template"
)

// Manager orchestrates elastic shared 5.10.0-ensp Pod VMs (one per sandbox + template pair).
// Pods auto-start on the first eNSP Pro node added to a sandbox (restoring from a baked
// Golden Pod Snapshot in ~2-5s when available!), dynamically scale containers up/down with
// virtio-balloon free-page-reporting, and auto-destroy when their last node is removed.
type Manager struct {
	mu       sync.Mutex
	dataDir  string
	panel    *dataplane.PatchPanel
	pods     map[string]*Pod // key: sandboxID + "/" + podGroup
	inFlight map[string]chan struct{}
	acDisk   string
	apDisk   string
}

func NewManager(dataDir string, panel *dataplane.PatchPanel) *Manager {
	return &Manager{
		dataDir:  dataDir,
		panel:    panel,
		pods:     make(map[string]*Pod),
		inFlight: make(map[string]chan struct{}),
	}
}

// SetWlanDisks registers the huaweiac and huaweiap qcow2 disk paths so both AC and AP
// nodes can share a single unified "huaweiwlan" Pod VM.
func (m *Manager) SetWlanDisks(acDisk, apDisk string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.acDisk = acDisk
	m.apDisk = apDisk
}

func podKey(sandboxID, tplID string) string {
	return sandboxID + "/" + PodGroupID(tplID)
}

// GetOrStartPod returns the shared Pod for (sandboxID, tpl.ID), starting it once
// even if multiple nodes in CreateSandbox request it concurrently!
// When fastBoot is true and a matching Golden Pod Snapshot exists for (tpl.ID, picSlot),
// the Pod restores directly from vmstate in ~2-5 seconds instead of cold-booting.
func (m *Manager) GetOrStartPod(ctx context.Context, sandboxID string, tpl *template.Template, picSlot int, fastBoot bool, exactSnap string) (*Pod, error) {
	if len(tpl.Disks) == 0 {
		return nil, fmt.Errorf("template %s has no disk image", tpl.ID)
	}
	key := podKey(sandboxID, tpl.ID)

	for {
		m.mu.Lock()
		if pod, ok := m.pods[key]; ok {
			m.mu.Unlock()
			return pod, nil
		}
		if waitCh, busy := m.inFlight[key]; busy {
			m.mu.Unlock()
			select {
			case <-waitCh:
				continue
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
		// Claim startup ownership for this (sandboxID, tplID)
		waitCh := make(chan struct{})
		m.inFlight[key] = waitCh
		m.mu.Unlock()

		pod, err := m.startPod(ctx, sandboxID, tpl, picSlot, fastBoot, exactSnap)

		m.mu.Lock()
		if err == nil {
			m.pods[key] = pod
		}
		delete(m.inFlight, key)
		close(waitCh)
		m.mu.Unlock()

		return pod, err
	}
}

func (m *Manager) startPod(ctx context.Context, sandboxID string, tpl *template.Template, picSlot int, fastBoot bool, exactSnap string) (*Pod, error) {
	groupID := PodGroupID(tpl.ID)
	backingDisk := tpl.Disks[0].Path
	extraDisk := ""
	if groupID == "huaweiwlan" {
		m.mu.Lock()
		acD, apD := m.acDisk, m.apDisk
		m.mu.Unlock()
		if acD != "" {
			backingDisk = acD
		}
		if apD != "" {
			extraDisk = apD
		}
	}
	baseOverlay, err := EnsurePodBaseOverlay(ctx, m.dataDir, groupID, backingDisk, extraDisk)
	if err != nil {
		return nil, err
	}
	podID := fmt.Sprintf("%s-%s", sandboxID, groupID)
	workDir := filepath.Join(m.dataDir, "sandboxes", sandboxID, "ensp-pods", groupID)
	pod, err := NewPod(podID, groupID, baseOverlay, workDir, m.panel)
	if err != nil {
		return nil, err
	}

	if fastBoot {
		if meta, snapDir := FindBestSnapshot(m.dataDir, tpl.ID, picSlot, exactSnap); meta != nil {
			log.Printf("[ensp-pod] %s: restoring from Golden Pod Snapshot %q (%d prebaked nodes, slot=%d)...",
				podID, meta.Name, meta.NodeCount, meta.PICSlot)
			if err := pod.StartFromSnapshot(ctx, snapDir, meta); err == nil {
				return pod, nil
			} else {
				log.Printf("[ensp-pod] %s: snapshot %q restore failed (%v), falling back to cold boot", podID, meta.Name, err)
				_ = pod.Stop()
				// Recreate fresh Pod workspace & trunks for cold boot fallback
				pod, err = NewPod(podID, tpl.ID, baseOverlay, workDir, m.panel)
				if err != nil {
					return nil, err
				}
			}
		}
	}

	if err := pod.Start(ctx); err != nil {
		_ = pod.Stop()
		return nil, err
	}
	return pod, nil
}

// BakePodSnapshot boots a temporary shared Pod, brings up `count` clean eNSP Pro containers
// (using waitReadyFn to set Huawei@123, verify linecard GE0/<picSlot>/0, and disable PNP),
// closes all consoles, and writes an immutable Golden Pod Snapshot under <dataDir>/golden-pods/.
func (m *Manager) BakePodSnapshot(
	ctx context.Context,
	tpl *template.Template,
	count int,
	picSlot int,
	force bool,
	waitReadyFn func(ctx context.Context, pod *Pod, alias string, slotIdx uint8, picSlot int) error,
) (*PodSnapshotMeta, error) {
	if count <= 0 {
		return nil, fmt.Errorf("count must be >= 1")
	}
	if len(tpl.Disks) == 0 {
		return nil, fmt.Errorf("template %s has no disk image", tpl.ID)
	}
	name := PodSnapshotName(tpl.ID, count, picSlot)
	dstDir := filepath.Join(GoldenPodsDir(m.dataDir), name)
	if !force {
		if existing, _ := FindBestSnapshot(m.dataDir, tpl.ID, picSlot, name); existing != nil {
			return existing, nil
		}
	}

	t0 := time.Now()
	baseOverlay, err := EnsurePodBaseOverlay(ctx, m.dataDir, tpl.ID, tpl.Disks[0].Path)
	if err != nil {
		return nil, err
	}
	workDir := filepath.Join(m.dataDir, "bake-pods", fmt.Sprintf("%s-%d", name, time.Now().Unix()))
	pod, err := NewPod("bake-"+name, tpl.ID, baseOverlay, workDir, m.panel)
	if err != nil {
		return nil, err
	}
	defer func() {
		_ = pod.Stop()
		_ = os.RemoveAll(workDir)
	}()

	log.Printf("[bake-pod] starting temp Pod for %s (count=%d, pic_slot=%d, maxRAM=%dMB, cpus=%d)...",
		name, count, picSlot, pod.MaxRAMMB, pod.CPUs)
	if err := pod.Start(ctx); err != nil {
		return nil, fmt.Errorf("start bake pod: %w", err)
	}

	prebaked := make([]PrebakedNode, count)
	// Boot containers in smooth waves of up to 3 to keep RAM & CPU spikes controlled
	const waveSize = 3
	for start := 0; start < count; start += waveSize {
		end := start + waveSize
		if end > count {
			end = count
		}
		var wg sync.WaitGroup
		errCh := make(chan error, end-start)
		for idx := start; idx < end; idx++ {
			alias := pod.AllocateAlias()
			slotIdx := uint8(idx)
			wg.Add(1)
			go func(i int, al string, sl uint8) {
				defer wg.Done()
				ifNames, sysMAC, err := pod.CreateNode(ctx, al, sl, picSlot)
				if err != nil {
					errCh <- fmt.Errorf("create %s: %w", al, err)
					return
				}
				if len(ifNames) == 0 {
					ifNames = tpl.InterfaceNames()
				}
				if waitReadyFn != nil {
					if err := waitReadyFn(ctx, pod, al, sl, picSlot); err != nil {
						errCh <- fmt.Errorf("ready %s: %w", al, err)
						return
					}
				}
				prebaked[i] = PrebakedNode{
					Alias:      al,
					SlotIdx:    sl,
					SysMAC:     sysMAC,
					Interfaces: ifNames,
				}
				log.Printf("[bake-pod] %s: container %s (slot=%d, pic_slot=%d) READY!", name, al, sl, picSlot)
			}(idx, alias, slotIdx)
		}
		wg.Wait()
		close(errCh)
		for e := range errCh {
			if e != nil {
				return nil, e
			}
		}
	}

	// Let closed console time_client sessions tear down cleanly inside guest before pausing
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-time.After(2 * time.Second):
	}

	meta := &PodSnapshotMeta{
		Name:          name,
		TemplateID:    tpl.ID,
		NodeCount:     count,
		PICSlot:       picSlot,
		BootSecs:      time.Since(t0).Seconds(),
		PrebakedNodes: prebaked,
	}
	if err := pod.SaveSnapshot(ctx, dstDir, meta); err != nil {
		return nil, fmt.Errorf("save pod snapshot %s: %w", name, err)
	}
	log.Printf("[bake-pod] SUCCESS %s (%d nodes, pic_slot=%d) baked in %.1fs!", name, count, picSlot, time.Since(t0).Seconds())
	return meta, nil
}

func (m *Manager) ListSnapshots() ([]PodSnapshotMeta, error) {
	return ListPodSnapshots(m.dataDir)
}

func (m *Manager) DeleteSnapshot(name string) error {
	return DeletePodSnapshot(m.dataDir, name)
}

// ReleaseIfEmpty stops and removes a Pod if it has zero active nodes left.
func (m *Manager) ReleaseIfEmpty(sandboxID, tplID string, remaining int) {
	if remaining > 0 {
		return
	}
	key := podKey(sandboxID, tplID)
	m.mu.Lock()
	pod, ok := m.pods[key]
	if ok {
		delete(m.pods, key)
	}
	m.mu.Unlock()
	if ok && pod != nil {
		_ = pod.Stop()
	}
}

// DestroySandboxPods stops all shared Pods belonging to a sandbox.
func (m *Manager) DestroySandboxPods(sandboxID string) {
	prefix := sandboxID + "/"
	m.mu.Lock()
	var toStop []*Pod
	for k, pod := range m.pods {
		if len(k) >= len(prefix) && k[:len(prefix)] == prefix {
			toStop = append(toStop, pod)
			delete(m.pods, k)
		}
	}
	m.mu.Unlock()
	for _, pod := range toStop {
		_ = pod.Stop()
	}
}

// SandboxPods returns all active Pods for a sandbox (for pause/resume/stats).
func (m *Manager) SandboxPods(sandboxID string) []*Pod {
	prefix := sandboxID + "/"
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []*Pod
	for k, pod := range m.pods {
		if len(k) >= len(prefix) && k[:len(prefix)] == prefix {
			out = append(out, pod)
		}
	}
	return out
}

// Shutdown stops every active shared Pod cleanly.
func (m *Manager) Shutdown() {
	m.mu.Lock()
	all := make([]*Pod, 0, len(m.pods))
	for k, pod := range m.pods {
		all = append(all, pod)
		delete(m.pods, k)
	}
	m.mu.Unlock()
	for _, pod := range all {
		_ = pod.Stop()
	}
}
