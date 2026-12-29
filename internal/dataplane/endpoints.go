package dataplane

import (
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"sync"
	"sync/atomic"
	"syscall"
	"unsafe"
)

// UDPPort connects either a local QEMU `-netdev dgram` NIC or a remote host's
// UDP tunnel endpoint into the PatchPanel.
type UDPPort struct {
	id         string
	kind       PortKind
	conn       *net.UDPConn
	localAddr  *net.UDPAddr
	remoteAddr atomic.Pointer[net.UDPAddr]
	handler    atomic.Pointer[func(string, []byte)]
	closed     atomic.Bool
	meta       map[string]string
}

var framePool = sync.Pool{
	New: func() any {
		b := make([]byte, 16384)
		return &b
	},
}

// NewQemuUDPPort allocates a local UDP port for the PatchPanel side and a second
// free UDP port for the QEMU NIC side, returning the UDPPort plus both port numbers.
func NewQemuUDPPort(id string) (*UDPPort, int, int, error) {
	// Bind panel-side UDP socket on 127.0.0.1:0
	panelConn, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 0})
	if err != nil {
		return nil, 0, 0, fmt.Errorf("bind panel udp: %w", err)
	}
	panelPort := panelConn.LocalAddr().(*net.UDPAddr).Port

	// Probe an ephemeral port for QEMU local.port
	probeConn, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 0})
	if err != nil {
		panelConn.Close()
		return nil, 0, 0, fmt.Errorf("alloc qemu udp port: %w", err)
	}
	qemuPort := probeConn.LocalAddr().(*net.UDPAddr).Port
	probeConn.Close()

	// Increase socket buffers for bursty L2 traffic
	_ = panelConn.SetReadBuffer(4 * 1024 * 1024)
	_ = panelConn.SetWriteBuffer(4 * 1024 * 1024)

	p := &UDPPort{
		id:        id,
		kind:      PortKindQemuUDP,
		conn:      panelConn,
		localAddr: panelConn.LocalAddr().(*net.UDPAddr),
		meta: map[string]string{
			"panel_addr": fmt.Sprintf("127.0.0.1:%d", panelPort),
			"qemu_addr":  fmt.Sprintf("127.0.0.1:%d", qemuPort),
		},
	}
	p.remoteAddr.Store(&net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: qemuPort})
	go p.readLoop()
	return p, panelPort, qemuPort, nil
}

// NewRemoteUDPPort binds a UDP endpoint (e.g. "0.0.0.0:0" or fixed port) that
// tunnels raw L2 frames to another machine's sandbox or GNS3 uBridge UDP NIO.
func NewRemoteUDPPort(id, listenAddr, peerAddr string) (*UDPPort, error) {
	if listenAddr == "" {
		listenAddr = "0.0.0.0:0"
	}
	laddr, err := net.ResolveUDPAddr("udp4", listenAddr)
	if err != nil {
		return nil, fmt.Errorf("resolve listen addr %q: %w", listenAddr, err)
	}
	conn, err := net.ListenUDP("udp4", laddr)
	if err != nil {
		return nil, fmt.Errorf("listen udp %q: %w", listenAddr, err)
	}
	_ = conn.SetReadBuffer(4 * 1024 * 1024)
	_ = conn.SetWriteBuffer(4 * 1024 * 1024)

	p := &UDPPort{
		id:        id,
		kind:      PortKindRemoteUDP,
		conn:      conn,
		localAddr: conn.LocalAddr().(*net.UDPAddr),
		meta: map[string]string{
			"listen_addr": conn.LocalAddr().String(),
			"peer_addr":   peerAddr,
		},
	}
	if peerAddr != "" {
		raddr, err := net.ResolveUDPAddr("udp4", peerAddr)
		if err != nil {
			conn.Close()
			return nil, fmt.Errorf("resolve peer addr %q: %w", peerAddr, err)
		}
		p.remoteAddr.Store(raddr)
	}
	go p.readLoop()
	return p, nil
}

func (p *UDPPort) ID() string              { return p.id }
func (p *UDPPort) Kind() PortKind          { return p.kind }
func (p *UDPPort) LocalAddr() string       { return p.localAddr.String() }
func (p *UDPPort) Meta() map[string]string { return p.meta }

// SetPeer updates the remote UDP destination address dynamically (used for cross-host L2 tunnel handshake).
func (p *UDPPort) SetPeer(peerAddr string) error {
	raddr, err := net.ResolveUDPAddr("udp4", peerAddr)
	if err != nil {
		return err
	}
	p.remoteAddr.Store(raddr)
	p.meta["peer_addr"] = peerAddr
	return nil
}

func (p *UDPPort) SetHandler(fn func(string, []byte)) {
	p.handler.Store(&fn)
}

func (p *UDPPort) Send(frame []byte) error {
	if p.closed.Load() {
		return errors.New("port closed")
	}
	dst := p.remoteAddr.Load()
	if dst == nil {
		return nil
	}
	_, err := p.conn.WriteToUDP(frame, dst)
	return err
}

func (p *UDPPort) readLoop() {
	bufPtr := framePool.Get().(*[]byte)
	defer framePool.Put(bufPtr)
	buf := *bufPtr
	for {
		n, src, err := p.conn.ReadFromUDP(buf)
		if err != nil {
			if p.closed.Load() {
				return
			}
			continue
		}
		if n < 14 {
			continue
		}
		// Auto-learn peer address on remote_udp if peer was dynamic
		if p.kind == PortKindRemoteUDP && p.remoteAddr.Load() == nil && src != nil {
			cp := *src
			p.remoteAddr.Store(&cp)
		}
		// Zero-allocation synchronous delivery on the fast path (eliminates GC STW jitter for BFD!).
		// Delayed/impairment paths copy the slice only when scheduling a timer.
		if fnPtr := p.handler.Load(); fnPtr != nil && *fnPtr != nil {
			(*fnPtr)(p.id, buf[:n])
		}
	}
}

func (p *UDPPort) Close() error {
	if p.closed.Swap(true) {
		return nil
	}
	return p.conn.Close()
}

// UnixDgramPort connects a container's netsim-nic-agent (inside --network none)
// to the host PatchPanel via a pair of Unix domain datagram sockets.
type UnixDgramPort struct {
	id         string
	conn       *net.UnixConn
	panelPath  string
	peerAddr   atomic.Pointer[net.UnixAddr]
	handler    atomic.Pointer[func(string, []byte)]
	closed     atomic.Bool
	meta       map[string]string
}

func NewUnixDgramPort(id, panelSockPath, peerSockPath string) (*UnixDgramPort, error) {
	_ = os.Remove(panelSockPath)
	laddr := &net.UnixAddr{Name: panelSockPath, Net: "unixgram"}
	conn, err := net.ListenUnixgram("unixgram", laddr)
	if err != nil {
		return nil, fmt.Errorf("listen unixgram %s: %w", panelSockPath, err)
	}
	_ = os.Chmod(panelSockPath, 0666)
	_ = conn.SetReadBuffer(4 * 1024 * 1024)
	_ = conn.SetWriteBuffer(4 * 1024 * 1024)

	p := &UnixDgramPort{
		id:        id,
		conn:      conn,
		panelPath: panelSockPath,
		meta: map[string]string{
			"panel_sock": panelSockPath,
			"peer_sock":  peerSockPath,
		},
	}
	if peerSockPath != "" {
		p.peerAddr.Store(&net.UnixAddr{Name: peerSockPath, Net: "unixgram"})
	}
	go p.readLoop()
	return p, nil
}

func (p *UnixDgramPort) ID() string              { return p.id }
func (p *UnixDgramPort) Kind() PortKind          { return PortKindUnixDgram }
func (p *UnixDgramPort) Meta() map[string]string { return p.meta }
func (p *UnixDgramPort) SetHandler(fn func(string, []byte)) {
	p.handler.Store(&fn)
}

func (p *UnixDgramPort) Send(frame []byte) error {
	if p.closed.Load() {
		return errors.New("port closed")
	}
	dst := p.peerAddr.Load()
	if dst == nil {
		return nil
	}
	_, err := p.conn.WriteToUnix(frame, dst)
	return err
}

func (p *UnixDgramPort) readLoop() {
	bufPtr := framePool.Get().(*[]byte)
	defer framePool.Put(bufPtr)
	buf := *bufPtr
	for {
		n, src, err := p.conn.ReadFromUnix(buf)
		if err != nil {
			if p.closed.Load() {
				return
			}
			continue
		}
		if n < 14 {
			continue
		}
		if p.peerAddr.Load() == nil && src != nil && src.Name != "" {
			cp := *src
			p.peerAddr.Store(&cp)
		}
		if fnPtr := p.handler.Load(); fnPtr != nil && *fnPtr != nil {
			(*fnPtr)(p.id, buf[:n])
		}
	}
}

func (p *UnixDgramPort) Close() error {
	if p.closed.Swap(true) {
		return nil
	}
	err := p.conn.Close()
	_ = os.Remove(p.panelPath)
	return err
}

// TapBridgePort opens a Linux TAP interface (requires CAP_NET_ADMIN or a
// pre-owned persistent TAP) and optionally attaches it to a host Linux bridge
// (e.g. br0 / pnet0) so sandbox nodes can bridge directly to physical networks.
type TapBridgePort struct {
	id         string
	tapName    string
	bridgeName string
	file       *os.File
	handler    atomic.Pointer[func(string, []byte)]
	closed     atomic.Bool
	mu         sync.Mutex
	meta       map[string]string
}

type ifReq struct {
	Name  [16]byte
	Flags uint16
	pad   [22]byte
}

const (
	iffTap  = 0x0002
	iffNoPi = 0x1000
	tunSetIff = 0x400454ca
)

func NewTapBridgePort(id, tapName, bridgeName string) (*TapBridgePort, error) {
	if len(tapName) == 0 || len(tapName) >= 16 {
		return nil, fmt.Errorf("invalid tap name %q (must be 1..15 chars)", tapName)
	}
	// Open raw fd and attach TUNSETIFF BEFORE wrapping in os.File so Go's netpoller
	// registers epoll on the bound TAP queue (avoids blocked reads on 2nd+ TAPs).
	fd, err := syscall.Open("/dev/net/tun", syscall.O_RDWR|syscall.O_CLOEXEC, 0)
	if err != nil {
		return nil, fmt.Errorf("open /dev/net/tun: %w", err)
	}
	var req ifReq
	copy(req.Name[:], tapName)
	req.Flags = iffTap | iffNoPi
	_, _, errno := syscall.Syscall(syscall.SYS_IOCTL, uintptr(fd), uintptr(tunSetIff), uintptr(unsafe.Pointer(&req)))
	if errno != 0 {
		_ = syscall.Close(fd)
		return nil, fmt.Errorf("TUNSETIFF %s failed (requires CAP_NET_ADMIN or pre-created user TAP): %w", tapName, errno)
	}
	if err := syscall.SetNonblock(fd, true); err != nil {
		_ = syscall.Close(fd)
		return nil, fmt.Errorf("set nonblock %s: %w", tapName, err)
	}
	f := os.NewFile(uintptr(fd), "/dev/net/tun")
	if f == nil {
		_ = syscall.Close(fd)
		return nil, fmt.Errorf("wrap tap fd %s", tapName)
	}

	// Bring TAP up (best effort if non-root using pre-configured TAP)
	if out, err := exec.Command("ip", "link", "set", tapName, "up").CombinedOutput(); err != nil {
		// Only fail if bridge attachment was explicitly requested and fails too
		if bridgeName != "" {
			f.Close()
			return nil, fmt.Errorf("ip link set %s up: %v (%s)", tapName, err, string(out))
		}
	}
	if bridgeName != "" {
		if out, err := exec.Command("ip", "link", "set", tapName, "master", bridgeName).CombinedOutput(); err != nil {
			f.Close()
			return nil, fmt.Errorf("attach %s to bridge %s: %v (%s)", tapName, bridgeName, err, string(out))
		}
	}

	p := &TapBridgePort{
		id:         id,
		tapName:    tapName,
		bridgeName: bridgeName,
		file:       f,
		meta: map[string]string{
			"tap":    tapName,
			"bridge": bridgeName,
		},
	}
	go p.readLoop()
	return p, nil
}

func (p *TapBridgePort) ID() string              { return p.id }
func (p *TapBridgePort) Kind() PortKind          { return PortKindTapBridge }
func (p *TapBridgePort) Meta() map[string]string { return p.meta }
func (p *TapBridgePort) SetHandler(fn func(string, []byte)) {
	p.handler.Store(&fn)
}

func (p *TapBridgePort) Send(frame []byte) error {
	if p.closed.Load() {
		return errors.New("tap port closed")
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	_, err := p.file.Write(frame)
	return err
}

func (p *TapBridgePort) readLoop() {
	bufPtr := framePool.Get().(*[]byte)
	defer framePool.Put(bufPtr)
	buf := *bufPtr
	for {
		n, err := p.file.Read(buf)
		if err != nil {
			if p.closed.Load() {
				return
			}
			continue
		}
		if n < 14 {
			continue
		}
		// Pad sub-60B frames (e.g. 56B VLAN-stripped ARP from hardware NICs) to
		// standard 60B Ethernet minimum so emulated NICs like QEMU e1000 accept them.
		if n < 60 {
			clear(buf[n:60])
			n = 60
		}
		if fnPtr := p.handler.Load(); fnPtr != nil && *fnPtr != nil {
			(*fnPtr)(p.id, buf[:n])
		}
	}
}

func (p *TapBridgePort) Close() error {
	if p.closed.Swap(true) {
		return nil
	}
	return p.file.Close()
}
