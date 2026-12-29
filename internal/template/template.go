package template

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"gopkg.in/yaml.v3"
)

// Template represents a device template compatible with EVE-NG YAML templates
// as well as built-in container verification host templates.
type Template struct {
	PCIMode     string   `json:"pci_mode,omitempty" yaml:"pci_mode"`
	ID          string   `json:"id" yaml:"-"`
	Type        string   `json:"type" yaml:"type"` // "qemu" or "container"
	Name        string   `json:"name" yaml:"name"`
	Description string   `json:"description" yaml:"description"`
	Vendor      string   `json:"vendor" yaml:"vendor"` // huawei_vrp5, huawei_vrp8, cisco_ios, linux, etc.
	Icon        string   `json:"icon" yaml:"icon"`
	CPU         int      `json:"cpu" yaml:"cpu"`
	RAM         int      `json:"ram" yaml:"ram"`
	Ethernet    int      `json:"ethernet" yaml:"ethernet"`
	EthName     []string `json:"eth_name,omitempty" yaml:"eth_name"`
	EthFormat   string   `json:"eth_format,omitempty" yaml:"eth_format"`
	Console     string   `json:"console" yaml:"console"`
	QemuArch    string   `json:"qemu_arch,omitempty" yaml:"qemu_arch"`
	QemuVersion string   `json:"qemu_version,omitempty" yaml:"qemu_version"`
	QemuNIC     string   `json:"qemu_nic,omitempty" yaml:"qemu_nic"`
	QemuOptions string   `json:"qemu_options,omitempty" yaml:"qemu_options"`

	// Resolved image metadata
	ImageName   string     `json:"image_name,omitempty" yaml:"-"`
	ImageDir    string     `json:"image_dir,omitempty" yaml:"-"`
	Disks       []DiskSpec `json:"disks,omitempty" yaml:"-"`
	DockerImage string     `json:"docker_image,omitempty" yaml:"docker_image"`
	Ready       bool       `json:"ready" yaml:"-"`
	TemplateIdx uint8      `json:"template_idx" yaml:"-"`
}

// DiskSpec describes a single disk image attached to a QEMU VM.
type DiskSpec struct {
	FileName string `json:"file_name"`
	Path     string `json:"path"`
	Bus      string `json:"bus"`   // ide, virtio, sata, scsi, cdrom
	Index    int    `json:"index"` // 0, 1, ...
	Media    string `json:"media"` // disk, cdrom
}

// InterfaceNames returns the resolved default list of interface names for this template.
func (t *Template) InterfaceNames() []string {
	return t.InterfaceNamesForCount(t.Ethernet)
}

// InterfaceNamesForCount resolves interface names for a custom port count.
func (t *Template) InterfaceNamesForCount(count int) []string {
	if count <= 0 {
		count = t.Ethernet
	}
	if count <= 0 {
		count = 4
	}
	names := make([]string, count)
	for i := 0; i < count; i++ {
		if i < len(t.EthName) && t.EthName[i] != "" {
			names[i] = t.EthName[i]
			continue
		}
		if t.EthFormat != "" {
			s := strings.ReplaceAll(t.EthFormat, "{0}", strconv.Itoa(i))
			s = strings.ReplaceAll(s, "{1}", strconv.Itoa(i+1))
			names[i] = s
			continue
		}
		names[i] = fmt.Sprintf("eth%d", i)
	}
	return names
}

// FixedNICCount returns true for chassis appliance images whose guest_start.py
// strictly asserts an exact NIC count (e.g. Huawei NE8000=11, S6730H=11, AirEngine).
func (t *Template) FixedNICCount() bool {
	s := strings.ToLower(t.ID)
	return strings.Contains(s, "ne8000") || strings.Contains(s, "s6700") ||
		strings.Contains(s, "s6730") || strings.Contains(s, "huaweiac") || strings.Contains(s, "huaweiap")
}

// IsENSPPro returns true for Huawei eNSP Pro 5.10.0-ensp Docker appliance images
// that can run N containers densely inside a single shared elastic KVM Pod VM.
// Note: AirEngine5773-21 (huaweiap) wraps an ARM QEMU runtime (not Docker), so it uses the qemu driver.
func (t *Template) IsENSPPro() bool {
	s := strings.ToLower(t.ID)
	return t.Type == "qemu" && t.Ready && len(t.Disks) > 0 && t.FixedNICCount() && !strings.Contains(s, "huaweiap")
}

// InterfaceIndex resolves an interface name (e.g. "GE0/0/0" or "eth0" or "0") to its 0-based index.
func (t *Template) InterfaceIndex(name string) (int, error) {
	if idx, err := strconv.Atoi(name); err == nil && idx >= 0 && idx < t.Ethernet {
		return idx, nil
	}
	names := t.InterfaceNames()
	for i, n := range names {
		if strings.EqualFold(n, name) {
			return i, nil
		}
	}
	return -1, fmt.Errorf("interface %q not found in template %q (valid: %v)", name, t.ID, names)
}

// DeterministicMAC returns a unique, locally-administered unicast MAC address
// for a given template index, slot index, and NIC index.
// Format: 52:54:00:<tplIdx>:<slotIdx>:<nicIdx>
func DeterministicMAC(tplIdx, slotIdx, nicIdx uint8) string {
	return fmt.Sprintf("52:54:00:%02x:%02x:%02x", tplIdx, slotIdx, nicIdx)
}

// Registry loads and stores EVE-NG templates and built-in container templates.
type Registry struct {
	templatesDir string
	qemuDir      string
	templates    map[string]*Template
}

// NewRegistry initializes a registry scanning EVE-NG style templatesDir & qemuDir.
func NewRegistry(templatesDir, qemuDir string) (*Registry, error) {
	r := &Registry{
		templatesDir: templatesDir,
		qemuDir:      qemuDir,
		templates:    make(map[string]*Template),
	}
	if err := r.Reload(); err != nil {
		return nil, err
	}
	return r, nil
}

// Reload re-scans templates and image directories.
func (r *Registry) Reload() error {
	loaded := make(map[string]*Template)

	// 1. Register built-in lightweight Linux container verification templates
	loaded["alpine-host"] = &Template{
		ID:          "alpine-host",
		Type:        "container",
		Name:        "AlpineHost",
		Description: "Lightweight Alpine Linux verification host (ping/ip/socat/nc)",
		Vendor:      "linux",
		CPU:         1,
		RAM:         64,
		Ethernet:    4,
		EthFormat:   "eth{0}",
		Console:     "exec",
		DockerImage: "m.daocloud.io/docker.io/alpine/socat:latest",
		Ready:       true,
	}
	loaded["ubuntu-host"] = &Template{
		ID:          "ubuntu-host",
		Type:        "container",
		Name:        "UbuntuHost",
		Description: "Lightweight Ubuntu Linux verification host",
		Vendor:      "linux",
		CPU:         1,
		RAM:         128,
		Ethernet:    4,
		EthFormat:   "eth{0}",
		Console:     "exec",
		DockerImage: "m.daocloud.io/docker.io/library/ubuntu:latest",
		Ready:       true,
	}

	// 2. Load EVE-NG YAML templates
	if r.templatesDir != "" {
		entries, err := os.ReadDir(r.templatesDir)
		if err != nil && !os.IsNotExist(err) {
			return fmt.Errorf("read templates dir %s: %w", r.templatesDir, err)
		}
		for _, ent := range entries {
			if ent.IsDir() || (!strings.HasSuffix(ent.Name(), ".yml") && !strings.HasSuffix(ent.Name(), ".yaml")) {
				continue
			}
			fullPath := filepath.Join(r.templatesDir, ent.Name())
			raw, err := os.ReadFile(fullPath)
			if err != nil {
				continue
			}
			var tpl Template
			if err := yaml.Unmarshal(raw, &tpl); err != nil {
				continue
			}
			id := strings.TrimSuffix(strings.TrimSuffix(ent.Name(), ".yml"), ".yaml")
			tpl.ID = id
			if tpl.Type == "" {
				tpl.Type = "qemu"
			}
			if tpl.CPU <= 0 {
				tpl.CPU = 1
			}
			if tpl.RAM <= 0 {
				tpl.RAM = 512
			}
			if tpl.Type == "qemu" && tpl.QemuArch == "" {
				tpl.QemuArch = "x86_64"
			}
			if tpl.Type == "qemu" && tpl.QemuNIC == "" {
				tpl.QemuNIC = "e1000"
			}
			if tpl.Vendor == "" {
				tpl.Vendor = inferVendor(id, tpl.Name, tpl.Description)
			}
			if tpl.Type == "container" {
				// Match the built-in hosts. Image pulling happens at launch.
				tpl.Ready = strings.TrimSpace(tpl.DockerImage) != ""
			} else {
				r.attachQemuImage(&tpl)
			}
			loaded[id] = &tpl
		}
	}

	// Assign deterministic TemplateIdx in sorted ID order (1..254)
	ids := make([]string, 0, len(loaded))
	for id := range loaded {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for i, id := range ids {
		loaded[id].TemplateIdx = uint8((i % 250) + 1)
	}

	r.templates = loaded
	return nil
}

func (r *Registry) attachQemuImage(tpl *Template) {
	if r.qemuDir == "" || tpl.Type != "qemu" {
		return
	}
	entries, err := os.ReadDir(r.qemuDir)
	if err != nil {
		return
	}
	prefix := strings.ToLower(tpl.ID) + "-"
	for _, ent := range entries {
		if !ent.IsDir() {
			continue
		}
		dirName := ent.Name()
		if strings.HasPrefix(strings.ToLower(dirName), prefix) || strings.EqualFold(dirName, tpl.ID) {
			imgDir := filepath.Join(r.qemuDir, dirName)
			disks := discoverDisks(imgDir)
			if len(disks) > 0 {
				tpl.ImageName = dirName
				tpl.ImageDir = imgDir
				tpl.Disks = disks
				tpl.Ready = true
				return
			}
		}
	}
}

func discoverDisks(imgDir string) []DiskSpec {
	entries, err := os.ReadDir(imgDir)
	if err != nil {
		return nil
	}
	var disks []DiskSpec
	for _, ent := range entries {
		if ent.IsDir() {
			continue
		}
		name := ent.Name()
		lower := strings.ToLower(name)
		full := filepath.Join(imgDir, name)
		switch {
		case strings.HasPrefix(lower, "hd") && strings.HasSuffix(lower, ".qcow2"):
			idx := letterToIndex(lower[2])
			disks = append(disks, DiskSpec{FileName: name, Path: full, Bus: "ide", Index: idx, Media: "disk"})
		case strings.HasPrefix(lower, "virtio") && strings.HasSuffix(lower, ".qcow2"):
			idx := letterToIndex(lower[6])
			disks = append(disks, DiskSpec{FileName: name, Path: full, Bus: "virtio", Index: idx, Media: "disk"})
		case strings.HasPrefix(lower, "sata") && strings.HasSuffix(lower, ".qcow2"):
			idx := letterToIndex(lower[4])
			disks = append(disks, DiskSpec{FileName: name, Path: full, Bus: "sata", Index: idx, Media: "disk"})
		case strings.HasPrefix(lower, "scsi") && strings.HasSuffix(lower, ".qcow2"):
			idx := letterToIndex(lower[4])
			disks = append(disks, DiskSpec{FileName: name, Path: full, Bus: "scsi", Index: idx, Media: "disk"})
		case lower == "cdrom.iso":
			disks = append(disks, DiskSpec{FileName: name, Path: full, Bus: "ide", Index: 2, Media: "cdrom"})
		}
	}
	sort.Slice(disks, func(i, j int) bool {
		if disks[i].Media != disks[j].Media {
			return disks[i].Media == "disk"
		}
		return disks[i].Index < disks[j].Index
	})
	return disks
}

func letterToIndex(ch byte) int {
	if ch >= 'a' && ch <= 'z' {
		return int(ch - 'a')
	}
	return 0
}

func inferVendor(id, name, desc string) string {
	s := strings.ToLower(id + " " + name + " " + desc)
	switch {
	case strings.Contains(s, "ne8000") || strings.Contains(s, "ne40") || strings.Contains(s, "ne5k") ||
		strings.Contains(s, "ne9k") || strings.Contains(s, "ce12800") || strings.Contains(s, "ce6800") ||
		strings.Contains(s, "s6730") || strings.Contains(s, "s6700") || strings.Contains(s, "airengine"):
		return "huawei_vrp8"
	case strings.Contains(s, "huawei"):
		return "huawei_vrp5"
	case strings.Contains(s, "h3c"):
		return "h3c_comware"
	case strings.Contains(s, "nxos"):
		return "cisco_nxos"
	case strings.Contains(s, "csr") || strings.Contains(s, "vios") || strings.Contains(s, "cisco") || strings.Contains(s, "iol"):
		return "cisco_ios"
	case strings.Contains(s, "veos") || strings.Contains(s, "arista"):
		return "arista_eos"
	case strings.Contains(s, "vyos"):
		return "vyos"
	default:
		return "linux"
	}
}

// Get retrieves a template by ID (or case-insensitive alias like "ar2200" -> "huaweiar2200").
func (r *Registry) Get(id string) (*Template, bool) {
	if tpl, ok := r.templates[id]; ok {
		return tpl, true
	}
	lower := strings.ToLower(id)
	for k, tpl := range r.templates {
		if strings.ToLower(k) == lower || strings.ToLower(tpl.Name) == lower || strings.HasSuffix(strings.ToLower(k), lower) {
			return tpl, true
		}
	}
	return nil, false
}

// List returns all templates sorted by ID.
func (r *Registry) List() []*Template {
	res := make([]*Template, 0, len(r.templates))
	for _, tpl := range r.templates {
		res = append(res, tpl)
	}
	sort.Slice(res, func(i, j int) bool { return res[i].ID < res[j].ID })
	return res
}
