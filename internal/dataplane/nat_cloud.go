package dataplane

import (
	"encoding/json"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
)

// NatForwardEntry represents an active host->guest TCP/UDP port forward inside a nat_cloud node.
type NatForwardEntry struct {
	ID        int    `json:"id"`
	Proto     string `json:"proto"`
	HostAddr  string `json:"host_addr"`
	HostPort  int    `json:"host_port"`
	GuestAddr string `json:"guest_addr"`
	GuestPort int    `json:"guest_port"`
}

// NatCloudPort implements a 100% rootless Internet NAT gateway + DHCP + DNS + live port-forwarder
// backed by `slirp4netns --netns-type=tapfd` over an in-process UNIX SOCK_DGRAM socketpair.
// Zero root privileges, zero host network interfaces, zero impact on the host's internet NIC.
type NatCloudPort struct {
	id        string
	cidr      string
	gateway   string
	dns       string
	dhcpStart string
	mtu       int
	apiSock   string
	workDir   string

	cmd     *exec.Cmd
	hostFD  int
	slirpFD int

	mu        sync.Mutex
	onFrame   func(portID string, frame []byte)
	closed    atomic.Bool
	closeOnce sync.Once
	rxPkts    atomic.Uint64
	rxBytes   atomic.Uint64
	txPkts    atomic.Uint64
	txBytes   atomic.Uint64
}

func deriveSlirpAddresses(cidr string) (normCIDR, gw, dns, dhcpStart string, err error) {
	if strings.TrimSpace(cidr) == "" {
		cidr = "10.0.2.0/24"
	}
	ip, ipNet, err := net.ParseCIDR(cidr)
	if err != nil {
		return "", "", "", "", fmt.Errorf("invalid nat_cloud cidr %q: %w", cidr, err)
	}
	v4 := ipNet.IP.To4()
	if v4 == nil {
		return "", "", "", "", fmt.Errorf("nat_cloud cidr %q must be IPv4", cidr)
	}
	_ = ip
	ones, _ := ipNet.Mask.Size()
	if ones > 28 {
		return "", "", "", "", fmt.Errorf("nat_cloud cidr %q prefix length must be <= /28", cidr)
	}
	mk := func(last byte) string {
		b := make(net.IP, 4)
		copy(b, v4)
		b[3] |= last
		return b.String()
	}
	return ipNet.String(), mk(2), mk(3), mk(15), nil
}

// NewNatCloudPort spawns a rootless slirp4netns instance wired directly to a UNIX SOCK_DGRAM socketpair.
func NewNatCloudPort(id, cidr string, mtu int, workDir string) (*NatCloudPort, error) {
	bin, err := exec.LookPath("slirp4netns")
	if err != nil {
		return nil, fmt.Errorf("slirp4netns not found in PATH (required for rootless nat_cloud): %w", err)
	}
	normCIDR, gw, dns, dhcpStart, err := deriveSlirpAddresses(cidr)
	if err != nil {
		return nil, err
	}
	if mtu <= 0 {
		mtu = 1500
	}
	if workDir == "" {
		workDir, err = os.MkdirTemp("", "netsim-nat-*")
		if err != nil {
			return nil, err
		}
	} else if err := os.MkdirAll(workDir, 0755); err != nil {
		return nil, err
	}

	fds, err := syscall.Socketpair(syscall.AF_UNIX, syscall.SOCK_DGRAM, 0)
	if err != nil {
		return nil, fmt.Errorf("socketpair for nat_cloud: %w", err)
	}
	// Enlarge socket buffers for bursty TCP/HTTP downloads
	_ = syscall.SetsockoptInt(fds[0], syscall.SOL_SOCKET, syscall.SO_RCVBUF, 2*1024*1024)
	_ = syscall.SetsockoptInt(fds[0], syscall.SOL_SOCKET, syscall.SO_SNDBUF, 2*1024*1024)
	_ = syscall.SetsockoptInt(fds[1], syscall.SOL_SOCKET, syscall.SO_RCVBUF, 2*1024*1024)
	_ = syscall.SetsockoptInt(fds[1], syscall.SOL_SOCKET, syscall.SO_SNDBUF, 2*1024*1024)

	apiSock := filepath.Join(workDir, "slirp-api.sock")
	_ = os.Remove(apiSock)

	slirpFile := os.NewFile(uintptr(fds[1]), "slirp-tapfd")
	cmd := exec.Command(bin,
		"--netns-type=tapfd",
		"--cidr="+normCIDR,
		"--mtu="+strconv.Itoa(mtu),
		"--api-socket="+apiSock,
		"3", // ExtraFiles[0] is always FD 3 in child process
	)
	cmd.ExtraFiles = []*os.File{slirpFile}
	if err := cmd.Start(); err != nil {
		_ = slirpFile.Close()
		_ = syscall.Close(fds[0])
		return nil, fmt.Errorf("start slirp4netns: %w", err)
	}
	// Child inherited FD 3; parent can close its duplicate of fds[1]
	_ = slirpFile.Close()

	// Wait briefly for API socket to become ready
	ready := false
	for i := 0; i < 40; i++ {
		if _, stErr := os.Stat(apiSock); stErr == nil {
			ready = true
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if !ready {
		_ = cmd.Process.Kill()
		_, _ = cmd.Process.Wait()
		_ = syscall.Close(fds[0])
		return nil, fmt.Errorf("slirp4netns API socket did not appear at %s", apiSock)
	}

	p := &NatCloudPort{
		id:        id,
		cidr:      normCIDR,
		gateway:   gw,
		dns:       dns,
		dhcpStart: dhcpStart,
		mtu:       mtu,
		apiSock:   apiSock,
		workDir:   workDir,
		cmd:       cmd,
		hostFD:    fds[0],
		slirpFD:   fds[1],
	}
	go p.readLoop()
	return p, nil
}

func (p *NatCloudPort) ID() string     { return p.id }
func (p *NatCloudPort) Kind() PortKind { return PortKindNatCloud }

func (p *NatCloudPort) Meta() map[string]string {
	return map[string]string{
		"kind":       "nat_cloud",
		"cidr":       p.cidr,
		"gateway":    p.gateway,
		"dns":        p.dns,
		"dhcp_start": p.dhcpStart,
		"mtu":        strconv.Itoa(p.mtu),
	}
}

func (p *NatCloudPort) SetHandler(fn func(portID string, frame []byte)) {
	p.mu.Lock()
	p.onFrame = fn
	p.mu.Unlock()
}

func (p *NatCloudPort) readLoop() {
	buf := make([]byte, 16384)
	for !p.closed.Load() {
		n, _, err := syscall.Recvfrom(p.hostFD, buf, 0)
		if err != nil {
			if err == syscall.EINTR {
				continue
			}
			if p.closed.Load() {
				return
			}
			return
		}
		if n < 14 {
			continue
		}
		frameLen := n
		if frameLen < 60 {
			for i := n; i < 60; i++ {
				buf[i] = 0
			}
			frameLen = 60
		}
		p.rxPkts.Add(1)
		p.rxBytes.Add(uint64(frameLen))
		frame := make([]byte, frameLen)
		copy(frame, buf[:frameLen])
		p.mu.Lock()
		h := p.onFrame
		p.mu.Unlock()
		if h != nil {
			h(p.id, frame)
		}
	}
}

func (p *NatCloudPort) Send(frame []byte) error {
	if p.closed.Load() || len(frame) < 14 {
		return nil
	}
	if err := syscall.Sendto(p.hostFD, frame, 0, nil); err != nil {
		return err
	}
	p.txPkts.Add(1)
	p.txBytes.Add(uint64(len(frame)))
	return nil
}

func (p *NatCloudPort) callAPI(req map[string]any) ([]byte, error) {
	conn, err := net.DialTimeout("unix", p.apiSock, 2*time.Second)
	if err != nil {
		return nil, fmt.Errorf("dial slirp4netns api: %w", err)
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(3 * time.Second))
	data, err := json.Marshal(req)
	if err != nil {
		return nil, err
	}
	if _, err := conn.Write(data); err != nil {
		return nil, err
	}
	if uc, ok := conn.(*net.UnixConn); ok {
		_ = uc.CloseWrite()
	}
	resp, err := io.ReadAll(conn)
	if err != nil {
		return nil, err
	}
	return resp, nil
}

// AddForward creates a live host->guest TCP/UDP port forward inside this nat_cloud.
func (p *NatCloudPort) AddForward(proto, hostAddr string, hostPort int, guestAddr string, guestPort int) (*NatForwardEntry, error) {
	if proto == "" {
		proto = "tcp"
	}
	if hostAddr == "" {
		hostAddr = "0.0.0.0"
	}
	if guestAddr == "" {
		guestAddr = p.dhcpStart
	}
	if guestPort <= 0 || guestPort > 65535 {
		return nil, fmt.Errorf("invalid guest_port %d", guestPort)
	}
	if hostPort == 0 {
		ln, err := net.Listen("tcp", "0.0.0.0:0")
		if err != nil {
			return nil, fmt.Errorf("reserve host port: %w", err)
		}
		hostPort = ln.Addr().(*net.TCPAddr).Port
		_ = ln.Close()
	}
	raw, err := p.callAPI(map[string]any{
		"execute": "add_hostfwd",
		"arguments": map[string]any{
			"proto":      proto,
			"host_addr":  hostAddr,
			"host_port":  hostPort,
			"guest_addr": guestAddr,
			"guest_port": guestPort,
		},
	})
	if err != nil {
		return nil, err
	}
	var out struct {
		Return *struct {
			ID int `json:"id"`
		} `json:"return"`
		Error *struct {
			Desc string `json:"desc"`
		} `json:"error"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, fmt.Errorf("decode slirp add_hostfwd response %q: %w", string(raw), err)
	}
	if out.Error != nil {
		return nil, fmt.Errorf("slirp add_hostfwd error: %s", out.Error.Desc)
	}
	if out.Return == nil {
		return nil, fmt.Errorf("unexpected slirp add_hostfwd response: %s", string(raw))
	}
	return &NatForwardEntry{
		ID:        out.Return.ID,
		Proto:     proto,
		HostAddr:  hostAddr,
		HostPort:  hostPort,
		GuestAddr: guestAddr,
		GuestPort: guestPort,
	}, nil
}

// RemoveForward removes an active host->guest port forward by its slirp4netns ID.
func (p *NatCloudPort) RemoveForward(id int) error {
	raw, err := p.callAPI(map[string]any{
		"execute":   "remove_hostfwd",
		"arguments": map[string]any{"id": id},
	})
	if err != nil {
		return err
	}
	if strings.Contains(string(raw), `"error"`) {
		return fmt.Errorf("slirp remove_hostfwd: %s", string(raw))
	}
	return nil
}

// ListForwards returns all active host->guest port forwards on this nat_cloud.
func (p *NatCloudPort) ListForwards() ([]NatForwardEntry, error) {
	raw, err := p.callAPI(map[string]any{"execute": "list_hostfwd"})
	if err != nil {
		return nil, err
	}
	var out struct {
		Entries []NatForwardEntry `json:"entries"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, err
	}
	return out.Entries, nil
}

func (p *NatCloudPort) Close() error {
	p.closeOnce.Do(func() {
		p.closed.Store(true)
		_ = syscall.Shutdown(p.hostFD, syscall.SHUT_RDWR)
		_ = syscall.Close(p.hostFD)
		if p.cmd != nil && p.cmd.Process != nil {
			_ = p.cmd.Process.Signal(syscall.SIGTERM)
			done := make(chan struct{})
			go func() {
				_ = p.cmd.Wait()
				close(done)
			}()
			select {
			case <-done:
			case <-time.After(1 * time.Second):
				_ = p.cmd.Process.Kill()
				<-done
			}
		}
		_ = os.Remove(p.apiSock)
	})
	return nil
}
