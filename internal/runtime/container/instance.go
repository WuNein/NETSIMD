package container

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// NICSpec describes a virtual NIC bridged into the container via netsim-nic-agent.
type NICSpec struct {
	Index         int
	Name          string
	MAC           string
	PortID        string
	PanelSockName string // filename inside sockDir
	PeerSockName  string // filename inside sockDir
}

// Config configures a lightweight Docker Linux verification host node.
type Config struct {
	ID            string
	Name          string
	DockerImage   string
	SockDir       string // Host directory mounted into /run/netsim
	NicAgentPath  string // Path to static linux/amd64 netsim-nic-agent binary
	NICs          []NICSpec
}

// Instance manages a lightweight `--network none` Docker verification container.
type Instance struct {
	mu            sync.Mutex
	cfg           Config
	containerName string
	running       bool
	paused        bool
}

func NewInstance(cfg Config) (*Instance, error) {
	if cfg.DockerImage == "" {
		cfg.DockerImage = "m.daocloud.io/docker.io/alpine/socat:latest"
	}
	if err := os.MkdirAll(cfg.SockDir, 0777); err != nil {
		return nil, fmt.Errorf("mkdir sockdir: %w", err)
	}
	_ = os.Chmod(cfg.SockDir, 0777)
	safeName := strings.NewReplacer("/", "-", ":", "-", " ", "-").Replace("netsim-" + cfg.ID)
	return &Instance{
		cfg:           cfg,
		containerName: safeName,
	}, nil
}

func (i *Instance) Start(ctx context.Context) error {
	i.mu.Lock()
	defer i.mu.Unlock()
	if i.running {
		return nil
	}

	// Clean any stale container with the same name
	_ = exec.Command("docker", "rm", "-f", i.containerName).Run()

	var nicSpecs []string
	for _, n := range i.cfg.NICs {
		nicSpecs = append(nicSpecs, fmt.Sprintf("%s|%s|/run/netsim/%s|/run/netsim/%s",
			n.Name, n.MAC, n.PeerSockName, n.PanelSockName))
	}

	args := []string{
		"run", "-d", "--rm",
		"--name", i.containerName,
		"--hostname", i.cfg.Name,
		"--network", "none",
		"--cap-add", "NET_ADMIN",
		"--device", "/dev/net/tun:/dev/net/tun",
		"-v", fmt.Sprintf("%s:/run/netsim", i.cfg.SockDir),
		"-v", fmt.Sprintf("%s:/usr/local/bin/netsim-nic-agent:ro", i.cfg.NicAgentPath),
		"--entrypoint", "/usr/local/bin/netsim-nic-agent",
		i.cfg.DockerImage,
		"-nics", strings.Join(nicSpecs, ","),
	}

	out, err := exec.CommandContext(ctx, "docker", args...).CombinedOutput()
	if err != nil {
		return fmt.Errorf("docker run %s: %v (%s)", i.containerName, err, string(out))
	}
	i.running = true
	i.paused = false

	// Briefly wait for eth0 to appear inside container
	time.Sleep(250 * time.Millisecond)
	return nil
}

// Exec runs a shell command inside the container and returns combined stdout+stderr.
func (i *Instance) Exec(ctx context.Context, command string) (string, error) {
	i.mu.Lock()
	running := i.running
	name := i.containerName
	i.mu.Unlock()
	if !running {
		return "", fmt.Errorf("container %s not running", name)
	}
	cmd := exec.CommandContext(ctx, "docker", "exec", name, "sh", "-c", command)
	var buf bytes.Buffer
	cmd.Stdout = &buf
	cmd.Stderr = &buf
	err := cmd.Run()
	return buf.String(), err
}

// SetLink brings an interface up or down inside the container's netns.
func (i *Instance) SetLink(ifName string, up bool) error {
	state := "down"
	if up {
		state = "up"
	}
	_, err := i.Exec(context.Background(), fmt.Sprintf("ip link set dev %s %s", ifName, state))
	return err
}

func (i *Instance) Pause() error {
	i.mu.Lock()
	defer i.mu.Unlock()
	if !i.running || i.paused {
		return nil
	}
	if out, err := exec.Command("docker", "pause", i.containerName).CombinedOutput(); err != nil {
		return fmt.Errorf("docker pause: %v (%s)", err, string(out))
	}
	i.paused = true
	return nil
}

func (i *Instance) Resume() error {
	i.mu.Lock()
	defer i.mu.Unlock()
	if !i.running || !i.paused {
		return nil
	}
	if out, err := exec.Command("docker", "unpause", i.containerName).CombinedOutput(); err != nil {
		return fmt.Errorf("docker unpause: %v (%s)", err, string(out))
	}
	i.paused = false
	return nil
}

func (i *Instance) Stop() error {
	i.mu.Lock()
	defer i.mu.Unlock()
	if !i.running {
		return nil
	}
	_ = exec.Command("docker", "rm", "-f", i.containerName).Run()
	i.running = false
	i.paused = false
	// Clean peer sockets
	for _, n := range i.cfg.NICs {
		_ = os.Remove(filepath.Join(i.cfg.SockDir, n.PeerSockName))
	}
	return nil
}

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
