package qemu

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"netsim/internal/template"
)

// NICBinding describes one virtual Ethernet NIC wired to the PatchPanel.
type NICBinding struct {
	Index     int    `json:"index"`
	Name      string `json:"name"`
	MAC       string `json:"mac"`
	PortID    string `json:"port_id"`
	PanelPort int    `json:"panel_port,omitempty"`
	QemuPort  int    `json:"qemu_port,omitempty"`
	PanelSock string `json:"panel_sock,omitempty"` // When set, uses zero-IP/UDP Unix Domain DGRAM!
	QemuSock  string `json:"qemu_sock,omitempty"`
	VhostTap  string `json:"vhost_tap,omitempty"` // When set, uses kernel vhost-net TAP (zero-copy fast path)
}

// DefaultQemuBinary overrides the QEMU x86_64 binary path when set (e.g. /opt/qemu-8.2.1/bin/qemu-system-x86_64 on EVE-NG hosts).
var DefaultQemuBinary string

// PortForward defines a host->guest TCP/UDP port forward on a QEMU OOB SLIRP NIC.
type PortForward struct {
	Proto     string `json:"proto,omitempty"` // "tcp" (default) or "udp"
	HostPort  int    `json:"host_port"`       // host TCP/UDP port (0 = auto-allocated before launch)
	GuestPort int    `json:"guest_port"`      // guest port (e.g. 443, 8443, 80, 22)
}

// InstanceConfig configures a QEMU VM instance.
type InstanceConfig struct {
	ID               string
	Name             string
	WorkDir          string
	Template         *template.Template
	SlotIdx          uint8
	NICs             []NICBinding
	CPUOverride      int    // Optional >0 override for vCPU count
	RAMOverride      int    // Optional >0 override for RAM in MB
	NICModelOverride string // Optional override for template QemuNIC (e.g. "virtio-net-pci")
	CPULimitPct      int    // Optional >0 rootless cgroup v2 CPUQuota % (e.g. 50 = 0.5 core cap)
	CPUPin           string // Optional taskset CPU list (e.g. "0-1", "4,5") to eliminate jitter
	EnableBalloon    bool   // Adds virtio-balloon-pci,free-page-reporting=on to reclaim unused guest RAM
	LowLatencyVirtio bool   // Adds tx=bh,gso=off,guest_tso4=off,guest_tso6=off,host_tso4=off,host_tso6=off
	OOBSSHPort       int    // Optional: if >0, reuses last NIC for user-netdev SSH forwarding
	PortForwards     []PortForward
	VNCPort          int    // Optional: if >=5900, exposes QEMU VNC display on 0.0.0.0:<VNCPort> (replaces -nographic)
	ReuseOverlays    bool   // When true, reuses existing qcow2 overlay disks in WorkDir (for sandbox Stop/Start persistence)
	UUID             string // Optional custom SMBIOS UUID override (e.g. for F5 BIG-IP BAM license)
	QemuBinary       string
	BackingDir       string // Optional override directory containing backing qcow2 disks (e.g. from golden snapshot)
}

// Instance manages a single QEMU/KVM virtual network device.
type Instance struct {
	mu           sync.Mutex
	cfg          InstanceConfig
	cmd          *exec.Cmd
	qmp          *QMPClient
	qmpSock      string
	serialSock   string
	overlayPaths map[string]string // disk filename -> overlay path
	running      bool
	paused       bool
	stderrBuf    bytes.Buffer
}

// NewInstance prepares working directory and CoW overlay disks for a VM instance.
func NewInstance(cfg InstanceConfig) (*Instance, error) {
	if cfg.Template == nil {
		return nil, fmt.Errorf("template is required")
	}
	if !cfg.Template.Ready || len(cfg.Template.Disks) == 0 {
		return nil, fmt.Errorf("template %q has no ready disk images", cfg.Template.ID)
	}
	if cfg.QemuBinary == "" {
		if DefaultQemuBinary != "" {
			cfg.QemuBinary = DefaultQemuBinary
		} else {
			arch := cfg.Template.QemuArch
			if arch == "" {
				arch = "x86_64"
			}
			cfg.QemuBinary = "qemu-system-" + arch
		}
	}
	if err := os.MkdirAll(cfg.WorkDir, 0755); err != nil {
		return nil, fmt.Errorf("mkdir workdir: %w", err)
	}

	inst := &Instance{
		cfg:          cfg,
		qmpSock:      filepath.Join(cfg.WorkDir, "qmp.sock"),
		serialSock:   filepath.Join(cfg.WorkDir, "serial.sock"),
		overlayPaths: make(map[string]string),
	}

	if err := inst.createOverlays(cfg.BackingDir); err != nil {
		return nil, err
	}
	return inst, nil
}

func (i *Instance) createOverlays(backingDir string) error {
	for _, d := range i.cfg.Template.Disks {
		if d.Media == "cdrom" {
			i.overlayPaths[d.FileName] = d.Path
			continue
		}
		backing := d.Path
		if backingDir != "" {
			candidate := filepath.Join(backingDir, d.FileName)
			if _, err := os.Stat(candidate); err == nil {
				backing = candidate
			}
		}
		overlay := filepath.Join(i.cfg.WorkDir, d.FileName)
		if i.cfg.ReuseOverlays {
			if st, err := os.Stat(overlay); err == nil && st.Size() > 0 {
				i.overlayPaths[d.FileName] = overlay
				continue
			}
			return fmt.Errorf("reuse_overlays requested but persisted disk %s is missing", overlay)
		}
		_ = os.Remove(overlay)
		out, err := exec.Command("qemu-img", "create", "-f", "qcow2", "-b", backing, "-F", "qcow2", overlay).CombinedOutput()
		if err != nil {
			return fmt.Errorf("qemu-img create overlay %s -> %s: %v (%s)", backing, overlay, err, string(out))
		}
		i.overlayPaths[d.FileName] = overlay
	}
	return nil
}

func (i *Instance) SerialSock() string          { return i.serialSock }
func (i *Instance) QMPSock() string             { return i.qmpSock }
func (i *Instance) WorkDir() string             { return i.cfg.WorkDir }
func (i *Instance) NICs() []NICBinding          { return i.cfg.NICs }
func (i *Instance) SlotIdx() uint8              { return i.cfg.SlotIdx }
func (i *Instance) VNCPort() int                { return i.cfg.VNCPort }
func (i *Instance) PortForwards() []PortForward { return i.cfg.PortForwards }

func (i *Instance) State() string {
	i.mu.Lock()
	defer i.mu.Unlock()
	if !i.running {
		return "stopped"
	}
	if i.paused {
		return "paused"
	}
	return "running"
}

// RSSMB returns the current host resident memory (RSS) in MB of the QEMU process.
func (i *Instance) RSSMB() int64 {
	i.mu.Lock()
	var pid int
	if i.running && i.cmd != nil && i.cmd.Process != nil {
		pid = i.cmd.Process.Pid
	}
	i.mu.Unlock()
	if pid <= 0 {
		return 0
	}
	// If wrapped by systemd-run/taskset, resolve child qemu PID if present
	if child := findChildQemuPID(pid); child > 0 {
		pid = child
	}
	f, err := os.Open(fmt.Sprintf("/proc/%d/status", pid))
	if err != nil {
		return 0
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := sc.Text()
		if strings.HasPrefix(line, "VmRSS:") {
			fields := strings.Fields(line)
			if len(fields) >= 2 {
				if kb, err := strconv.ParseInt(fields[1], 10, 64); err == nil {
					return kb / 1024
				}
			}
		}
	}
	return 0
}

func findChildQemuPID(parentPID int) int {
	raw, err := os.ReadFile(fmt.Sprintf("/proc/%d/task/%d/children", parentPID, parentPID))
	if err != nil {
		return 0
	}
	for _, f := range strings.Fields(string(raw)) {
		if p, err := strconv.Atoi(f); err == nil && p > 0 {
			return p
		}
	}
	return 0
}

// Start launches QEMU. If incomingStatePath is non-empty, QEMU starts with
// `-incoming defer`, loads the mapped-ram VMState file, and optionally stays paused
// (for Frozen Warm Pool) or immediately resumes.
func (i *Instance) Start(ctx context.Context, incomingStatePath string, startPaused bool) error {
	i.mu.Lock()
	defer i.mu.Unlock()
	if i.running {
		return nil
	}

	_ = os.Remove(i.qmpSock)
	_ = os.Remove(i.serialSock)
	for _, nic := range i.cfg.NICs {
		if nic.QemuSock != "" {
			_ = os.Remove(nic.QemuSock)
		}
	}

	args := i.buildArgs(incomingStatePath != "")
	execBin := i.cfg.QemuBinary
	execArgs := args

	// Optional vCPU pinning via taskset (eliminates scheduler jitter for 15ms BFD!)
	if i.cfg.CPUPin != "" {
		if tsPath, err := exec.LookPath("taskset"); err == nil {
			execArgs = append([]string{"-c", i.cfg.CPUPin, execBin}, execArgs...)
			execBin = tsPath
		}
	}

	// Optional rootless cgroup v2 CPU quota via systemd-run (caps NE8000 spin-loop CPU!)
	if i.cfg.CPULimitPct > 0 {
		if srPath, err := exec.LookPath("systemd-run"); err == nil {
			prefix := []string{"--quiet", "--scope", "-p", fmt.Sprintf("CPUQuota=%d%%", i.cfg.CPULimitPct)}
			if os.Geteuid() != 0 {
				prefix = append([]string{"--user"}, prefix...)
			}
			execArgs = append(prefix, append([]string{execBin}, execArgs...)...)
			execBin = srPath
		}
	}

	cmd := exec.Command(execBin, execArgs...)
	i.stderrBuf.Reset()
	cmd.Stderr = &i.stderrBuf
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}

	if err := cmd.Start(); err != nil {
		return fmt.Errorf("start qemu (%s): %w", i.cfg.QemuBinary, err)
	}
	i.cmd = cmd

	// Monitor exit in background
	go func(c *exec.Cmd) {
		_ = c.Wait()
		i.mu.Lock()
		if i.cmd == c {
			i.running = false
			i.paused = false
		}
		i.mu.Unlock()
	}(cmd)

	qmp, err := DialQMP(ctx, i.qmpSock)
	if err != nil {
		_ = i.killLocked()
		return fmt.Errorf("connect qmp: %w (stderr: %s)", err, strings.TrimSpace(i.stderrBuf.String()))
	}
	i.qmp = qmp
	i.running = true

	if incomingStatePath != "" {
		if err := qmp.LoadStateFromFile(ctx, incomingStatePath, true); err != nil {
			_ = i.killLocked()
			return fmt.Errorf("load vmstate %s: %w", incomingStatePath, err)
		}
		if startPaused {
			i.paused = true
		} else {
			if err := qmp.Cont(); err != nil {
				_ = i.killLocked()
				return fmt.Errorf("qmp cont after restore: %w", err)
			}
			i.paused = false
		}
	} else if startPaused {
		if err := qmp.Stop(); err != nil {
			return fmt.Errorf("qmp stop: %w", err)
		}
		i.paused = true
	}

	return nil
}

func (i *Instance) Pause() error {
	i.mu.Lock()
	defer i.mu.Unlock()
	if !i.running || i.qmp == nil {
		return fmt.Errorf("instance not running")
	}
	if i.paused {
		return nil
	}
	if err := i.qmp.Stop(); err != nil {
		return err
	}
	i.paused = true
	return nil
}

func (i *Instance) Resume() error {
	i.mu.Lock()
	defer i.mu.Unlock()
	if !i.running || i.qmp == nil {
		return fmt.Errorf("instance not running")
	}
	if !i.paused {
		return nil
	}
	if err := i.qmp.Cont(); err != nil {
		return err
	}
	i.paused = false
	return nil
}

// SetLink toggles the virtual NIC carrier up/down inside the guest OS via QMP.
func (i *Instance) SetLink(nicIdx int, up bool) error {
	i.mu.Lock()
	defer i.mu.Unlock()
	if !i.running || i.qmp == nil {
		return nil
	}
	return i.qmp.SetLink(fmt.Sprintf("net%d", nicIdx), up)
}

// SaveSnapshot freezes the VM, writes mapped-ram vmstate and copies the current
// CoW overlay disks into dstDir, then restores the previous pause/run state.
func (i *Instance) SaveSnapshot(ctx context.Context, dstDir string) error {
	i.mu.Lock()
	defer i.mu.Unlock()
	if !i.running || i.qmp == nil {
		return fmt.Errorf("instance not running")
	}
	if err := os.MkdirAll(dstDir, 0755); err != nil {
		return err
	}

	wasPaused := i.paused
	if !wasPaused {
		if err := i.qmp.Stop(); err != nil {
			return fmt.Errorf("pause before snapshot: %w", err)
		}
		i.paused = true
	}

	// Copy overlay disks while VM is stopped (crash-consistent + clean qcow2 metadata)
	for _, d := range i.cfg.Template.Disks {
		if d.Media == "cdrom" {
			continue
		}
		src := i.overlayPaths[d.FileName]
		dst := filepath.Join(dstDir, d.FileName)
		if err := copyFile(src, dst); err != nil {
			return fmt.Errorf("copy disk %s: %w", d.FileName, err)
		}
	}

	statePath := filepath.Join(dstDir, "vmstate")
	if err := i.qmp.SaveStateToFile(ctx, statePath, true); err != nil {
		return fmt.Errorf("save vmstate: %w", err)
	}

	if !wasPaused {
		if err := i.qmp.Cont(); err != nil {
			return fmt.Errorf("resume after snapshot: %w", err)
		}
		i.paused = false
	}
	return nil
}

// RestoreSnapshot stops the running VM, resets its CoW overlays to back onto srcDir's
// frozen disks, and restarts QEMU loading srcDir/vmstate.
func (i *Instance) RestoreSnapshot(ctx context.Context, srcDir string, startPaused bool) error {
	if err := i.Stop(); err != nil {
		return err
	}
	i.mu.Lock()
	err := i.createOverlays(srcDir)
	i.mu.Unlock()
	if err != nil {
		return err
	}
	return i.Start(ctx, filepath.Join(srcDir, "vmstate"), startPaused)
}

func (i *Instance) Stop() error {
	i.mu.Lock()
	defer i.mu.Unlock()
	return i.killLocked()
}

func (i *Instance) killLocked() error {
	if i.qmp != nil {
		_ = i.qmp.Quit()
		_ = i.qmp.Close()
		i.qmp = nil
		time.Sleep(100 * time.Millisecond)
	}
	if i.cmd != nil && i.cmd.Process != nil {
		if child := findChildQemuPID(i.cmd.Process.Pid); child > 0 {
			_ = syscall.Kill(child, syscall.SIGKILL)
		}
		// Kill entire process group
		_ = syscall.Kill(-i.cmd.Process.Pid, syscall.SIGKILL)
		_ = syscall.Kill(i.cmd.Process.Pid, syscall.SIGKILL)
		time.Sleep(50 * time.Millisecond)
		i.cmd = nil
	}
	i.running = false
	i.paused = false
	if len(i.cfg.NICs) > 0 && i.cfg.NICs[0].QemuSock != "" {
		_ = os.RemoveAll(filepath.Dir(i.cfg.NICs[0].QemuSock))
	}
	return nil
}

func (i *Instance) buildArgs(incoming bool) []string {
	tpl := i.cfg.Template
	// Deterministic per-(template, slot) SMBIOS UUID: required by Huawei NE8000 / S6730H / AirEngine
	// (/sys/class/dmi/id/product_uuid) and ensures unique device identity per slot!
	// For AirEngine AP (huaweiap), pick a deterministic UUID whose sha256[:8]%255+1 lands in 1..127
	// so `simwifinl setup-ap-signal` per-AP dBm RSSI attenuation works on 100% of APs!
	slotUUID := fmt.Sprintf("52540000-00%02x-4000-8000-00000000%02x%02x", tpl.TemplateIdx, tpl.TemplateIdx, i.cfg.SlotIdx)
	if i.cfg.UUID != "" {
		slotUUID = i.cfg.UUID
	} else if strings.Contains(strings.ToLower(tpl.ID), "huaweiap") {
		for salt := 0; salt < 256; salt++ {
			cand := fmt.Sprintf("52540000-00%02x-4000-8000-000000%02x%02x%02x", tpl.TemplateIdx, salt, tpl.TemplateIdx, i.cfg.SlotIdx)
			sum := sha256.Sum256([]byte(strings.ToUpper(cand)))
			apID := 1 + (int(binary.BigEndian.Uint32(sum[:4])) % 255)
			if apID >= 1 && apID <= 127 {
				slotUUID = cand
				break
			}
		}
	}
	cpuCnt := tpl.CPU
	if i.cfg.CPUOverride > 0 {
		cpuCnt = i.cfg.CPUOverride
	}
	ramMB := tpl.RAM
	if i.cfg.RAMOverride > 0 {
		ramMB = i.cfg.RAMOverride
	}
	args := []string{
		"-name", i.cfg.Name,
		"-uuid", slotUUID,
		"-smp", fmt.Sprintf("%d", cpuCnt),
		"-m", fmt.Sprintf("%d", ramMB),
		"-no-user-config",
		"-nodefaults",
		"-rtc", "base=utc,driftfix=slew",
	}
	if i.cfg.VNCPort >= 5900 {
		args = append(args, "-display", "none", "-vnc", fmt.Sprintf("0.0.0.0:%d", i.cfg.VNCPort-5900))
	} else {
		args = append(args, "-nographic")
	}

	// Parse EVE-NG qemu_options selectively (preserving -machine, -cpu, -vga, etc.,
	// while stripping conflicting -serial / -monitor / -nographic / -no-user-config / -nodefaults)
	hasMachine := false
	hasCPU := false
	hasVGA := false
	serialID := "serial0"
	opts := strings.Fields(tpl.QemuOptions)
	for idx := 0; idx < len(opts); idx++ {
		tok := opts[idx]
		switch tok {
		case "-vga":
			hasVGA = true
			args = append(args, tok)
			if idx+1 < len(opts) {
				args = append(args, opts[idx+1])
				idx++
			}
			continue
		case "-serial":
			// A null UART before the console reserves its guest COM number.
			if idx+1 < len(opts) && opts[idx+1] == "null" {
				args = append(args, "-serial", "null")
				serialID = "netsimconsole"
			}
			idx++
			continue
		case "-monitor", "-qmp":
			idx++ // skip value
			continue
		case "-nographic", "-no-user-config", "-nodefaults":
			continue
		case "-rtc":
			idx++
			continue
		case "-machine":
			hasMachine = true
			if idx+1 < len(opts) {
				mach := opts[idx+1]
				// F5 BIG-IP VE DossierValidator checks SMBIOS 2.x (32-bit entry point) big-endian UUID
				// consistency between /sys/class/dmi/id/product_uuid and dmidecode. QEMU 8.x defaults to
				// smbios-entry-point-type=64 (SMBIOS 3.0) which byte-swaps the first 3 UUID fields and
				// triggers "Dossier error: 16" / "License validation error 298".
				if strings.Contains(strings.ToLower(tpl.ID), "bigip") {
					if strings.Contains(mach, "type=pc") {
						mach = strings.Replace(mach, "type=pc", "type=pc-i440fx-2.12", 1)
					}
					if !strings.Contains(mach, "smbios-entry-point-type") {
						mach += ",smbios-entry-point-type=32"
					}
				}
				args = append(args, "-machine", mach)
				idx++
			}
			continue
		case "-cpu":
			hasCPU = true
			if idx+1 < len(opts) {
				cpuVal := opts[idx+1]
				// Ensure stable KVM cpu flags (matching EVE-NG runtime safety for NE8000/VRP)
				if cpuVal == "host" {
					cpuVal = "host,vmx=off,svm=off"
				}
				args = append(args, "-cpu", cpuVal)
				idx++
			}
			continue
		default:
			args = append(args, tok)
		}
	}
	if !hasMachine {
		args = append(args, "-machine", "type=pc,accel=kvm,mem-merge=on")
	}
	if !hasCPU {
		args = append(args, "-cpu", "host,vmx=off,svm=off")
	}
	if i.cfg.VNCPort >= 5900 && !hasVGA {
		args = append(args, "-vga", "std")
	}
	// Memory reclamation for Linux-based appliances (NE8000/S6730H/VyOS/vEOS):
	// Guest kernel automatically punches out free RAM pages back to host OS!
	if i.cfg.EnableBalloon && !strings.Contains(strings.ToLower(tpl.ID), "bigip") {
		args = append(args, "-device", "virtio-balloon-pci,free-page-reporting=on,deflate-on-oom=on")
	}

	// Attach overlay disks
	for _, d := range tpl.Disks {
		path := i.overlayPaths[d.FileName]
		switch d.Bus {
		case "virtio":
			args = append(args, "-drive", fmt.Sprintf("file=%s,if=virtio,bus=0,unit=%d,cache=writeback", path, d.Index))
		case "ide":
			if d.Media == "cdrom" {
				args = append(args, "-drive", fmt.Sprintf("file=%s,if=ide,index=%d,media=cdrom,readonly=on", path, d.Index))
			} else {
				args = append(args, "-drive", fmt.Sprintf("file=%s,if=ide,index=%d,media=disk,cache=writeback", path, d.Index))
			}
		case "sata":
			args = append(args, "-drive", fmt.Sprintf("file=%s,if=none,id=sata%d,cache=writeback", path, d.Index),
				"-device", "ahci,id=ahci0",
				"-device", fmt.Sprintf("ide-hd,drive=sata%d,bus=ahci0.%d", d.Index, d.Index))
		default:
			args = append(args, "-drive", fmt.Sprintf("file=%s,if=ide,index=%d,media=disk,cache=writeback", path, d.Index))
		}
	}

	// Serial console + QMP control sockets
	args = append(args,
		"-chardev", fmt.Sprintf("socket,id=%s,path=%s,server=on,wait=off", serialID, i.serialSock),
		"-serial", "chardev:"+serialID,
		"-qmp", fmt.Sprintf("unix:%s,server=on,wait=off", i.qmpSock),
	)

	// Virtual Ethernet NICs connected to our Go PatchPanel via rootless -netdev dgram.
	// Note: Many vendor images (e.g. Huawei NE8000) strictly assert exact NIC count,
	// so OOB SSH (if requested) reuses the last NIC instead of adding an extra PCI device.
	nicModel := tpl.QemuNIC
	if i.cfg.NICModelOverride != "" {
		nicModel = i.cfg.NICModelOverride
	}
	if nicModel == "" {
		nicModel = "e1000"
	}
	nicExtra := ""
	if nicModel == "virtio-net-pci" {
		if i.cfg.LowLatencyVirtio {
			// Immediate BH transmit + disable GSO/TSO packet batching -> lowest RTT & BFD jitter!
			nicExtra = ",ioeventfd=on,tx=bh,gso=off,guest_tso4=off,guest_tso6=off,host_tso4=off,host_tso6=off"
		} else {
			nicExtra = ",ioeventfd=on"
		}
	}
	for idx, nic := range i.cfg.NICs {
		extra := nicExtra
		if tpl.PCIMode == "multifunction" {
			extra += fmt.Sprintf(",addr=0x%x.%d", 4+idx/8, idx%8)
			if idx%8 == 0 {
				extra += ",multifunction=on"
			}
		}
		netID := fmt.Sprintf("net%d", nic.Index)
		if nic.VhostTap != "" {
			vhostExtra := ""
			if nicModel == "virtio-net-pci" {
				vhostExtra = ",ioeventfd=on,rx_queue_size=1024"
				if tpl.PCIMode == "multifunction" {
					vhostExtra += fmt.Sprintf(",addr=0x%x.%d", 4+idx/8, idx%8)
					if idx%8 == 0 {
						vhostExtra += ",multifunction=on"
					}
				}
			} else {
				vhostExtra = extra
			}
			args = append(args,
				"-netdev", fmt.Sprintf("tap,id=%s,ifname=%s,script=no,downscript=no,vhost=on", netID, nic.VhostTap),
				"-device", fmt.Sprintf("%s,netdev=%s,mac=%s%s", nicModel, netID, nic.MAC, vhostExtra),
			)
			continue
		}
		hasOOB := i.cfg.OOBSSHPort > 0 || len(i.cfg.PortForwards) > 0
		if hasOOB && idx == len(i.cfg.NICs)-1 {
			netdevSpec := fmt.Sprintf("user,id=%s", netID)
			if i.cfg.OOBSSHPort > 0 {
				netdevSpec += fmt.Sprintf(",hostfwd=tcp:0.0.0.0:%d-:22", i.cfg.OOBSSHPort)
			}
			for _, pf := range i.cfg.PortForwards {
				proto := pf.Proto
				if proto == "" {
					proto = "tcp"
				}
				netdevSpec += fmt.Sprintf(",hostfwd=%s:0.0.0.0:%d-:%d", proto, pf.HostPort, pf.GuestPort)
			}
			args = append(args,
				"-netdev", netdevSpec,
				"-device", fmt.Sprintf("%s,netdev=%s,mac=%s%s", nicModel, netID, nic.MAC, extra),
			)
			continue
		}
		if nic.PanelSock != "" && nic.QemuSock != "" {
			// Rootless Unix Domain DGRAM: skips entire kernel IPv4/UDP/loopback stack!
			args = append(args,
				"-netdev", fmt.Sprintf("dgram,id=%s,local.type=unix,local.path=%s,remote.type=unix,remote.path=%s",
					netID, nic.QemuSock, nic.PanelSock),
				"-device", fmt.Sprintf("%s,netdev=%s,mac=%s%s", nicModel, netID, nic.MAC, extra),
			)
		} else {
			args = append(args,
				"-netdev", fmt.Sprintf("dgram,id=%s,local.type=inet,local.host=127.0.0.1,local.port=%d,remote.type=inet,remote.host=127.0.0.1,remote.port=%d",
					netID, nic.QemuPort, nic.PanelPort),
				"-device", fmt.Sprintf("%s,netdev=%s,mac=%s%s", nicModel, netID, nic.MAC, extra),
			)
		}
	}

	if incoming {
		args = append(args, "-incoming", "defer")
	}

	return args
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
		out.Close()
		return err
	}
	return out.Close()
}
