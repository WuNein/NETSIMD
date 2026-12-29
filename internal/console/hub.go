package console

import (
	"bytes"
	"context"
	"fmt"
	"net"
	"regexp"
	"sync"
	"sync/atomic"
	"time"
)

// Hub manages a single persistent connection to a QEMU Unix serial socket,
// provides a ring buffer transcript, exposes a multi-client Telnet server,
// and serializes programmatic CLI commands.
type Hub struct {
	mu          sync.Mutex
	cmdMu       sync.Mutex
	sockPath    string
	dialFn      func() (net.Conn, error)
	serialConn  net.Conn
	telnetLn    net.Listener
	telnetPort  int
	closed      atomic.Bool

	// Ring buffer (up to 256 KB)
	ringMu sync.RWMutex
	ring   []byte

	// Subscribers (Telnet clients, WS clients, active Expect readers)
	subMu sync.RWMutex
	subs  map[uint64]chan []byte
	nextID uint64
}

const maxRingSize = 256 * 1024

// TelnetBindAddr controls the bind IP for managed Telnet console servers (default 0.0.0.0 so remote workers are reachable).
var TelnetBindAddr = "0.0.0.0"

// NewHub creates a ConsoleHub bound to a TCP port and begins
// connecting to serialSockPath (reconnecting transparently across VM restarts).
func NewHub(serialSockPath string) (*Hub, error) {
	return NewHubDialer(func() (net.Conn, error) {
		return net.DialTimeout("unix", serialSockPath, 500*time.Millisecond)
	})
}

// NewHubDialer creates a ConsoleHub backed by an arbitrary stream dialer
// (e.g. a QEMU serial socket OR an ensp-pod TCP-multiplexed PTY console stream).
func NewHubDialer(dialFn func() (net.Conn, error)) (*Hub, error) {
	ln, err := net.Listen("tcp", TelnetBindAddr+":0")
	if err != nil {
		return nil, fmt.Errorf("listen telnet: %w", err)
	}
	port := ln.Addr().(*net.TCPAddr).Port

	h := &Hub{
		dialFn:     dialFn,
		telnetLn:   ln,
		telnetPort: port,
		subs:       make(map[uint64]chan []byte),
	}
	go h.serialLoop()
	go h.telnetAcceptLoop()
	return h, nil
}

func (h *Hub) TelnetPort() int    { return h.telnetPort }
func (h *Hub) TelnetAddr() string { return fmt.Sprintf("127.0.0.1:%d", h.telnetPort) }

// Reconnect drops the current serial socket connection so serialLoop immediately
// reconnects (used after QEMU snapshot restore restarts the process).
func (h *Hub) Reconnect() {
	h.mu.Lock()
	if h.serialConn != nil {
		_ = h.serialConn.Close()
		h.serialConn = nil
	}
	h.mu.Unlock()
}

// Write sends raw bytes to the VM serial port.
func (h *Hub) Write(data []byte) error {
	h.mu.Lock()
	conn := h.serialConn
	h.mu.Unlock()
	if conn == nil {
		// Wait briefly for reconnect
		deadline := time.Now().Add(3 * time.Second)
		for time.Now().Before(deadline) {
			h.mu.Lock()
			conn = h.serialConn
			h.mu.Unlock()
			if conn != nil {
				break
			}
			time.Sleep(50 * time.Millisecond)
		}
		if conn == nil {
			return fmt.Errorf("serial console not connected")
		}
	}
	_, err := conn.Write(data)
	return err
}

// Subscribe registers a live byte stream subscriber and returns (id, channel, unsubscribeFn).
func (h *Hub) Subscribe() (<-chan []byte, func()) {
	ch := make(chan []byte, 2048)
	h.subMu.Lock()
	h.nextID++
	id := h.nextID
	h.subs[id] = ch
	h.subMu.Unlock()

	return ch, func() {
		h.subMu.Lock()
		delete(h.subs, id)
		h.subMu.Unlock()
	}
}

// RecentLog returns the trailing console transcript (up to maxBytes).
func (h *Hub) RecentLog(maxBytes int) string {
	h.ringMu.RLock()
	defer h.ringMu.RUnlock()
	if maxBytes <= 0 || maxBytes >= len(h.ring) {
		return string(h.ring)
	}
	return string(h.ring[len(h.ring)-maxBytes:])
}

func (h *Hub) appendAndBroadcast(chunk []byte) {
	h.ringMu.Lock()
	h.ring = append(h.ring, chunk...)
	if len(h.ring) > maxRingSize {
		h.ring = append([]byte(nil), h.ring[len(h.ring)-maxRingSize:]...)
	}
	h.ringMu.Unlock()

	h.subMu.RLock()
	for _, ch := range h.subs {
		cp := make([]byte, len(chunk))
		copy(cp, chunk)
		select {
		case ch <- cp:
		default:
			// Slow consumer: drop oldest to keep live stream fresh
			select {
			case <-ch:
			default:
			}
			select {
			case ch <- cp:
			default:
			}
		}
	}
	h.subMu.RUnlock()
}

func (h *Hub) serialLoop() {
	buf := make([]byte, 16384)
	for !h.closed.Load() {
		conn, err := h.dialFn()
		if err != nil {
			time.Sleep(150 * time.Millisecond)
			continue
		}
		h.mu.Lock()
		h.serialConn = conn
		h.mu.Unlock()

		for !h.closed.Load() {
			n, err := conn.Read(buf)
			if n > 0 {
				h.appendAndBroadcast(buf[:n])
			}
			if err != nil {
				break
			}
		}

		h.mu.Lock()
		if h.serialConn == conn {
			h.serialConn = nil
		}
		h.mu.Unlock()
		_ = conn.Close()
		time.Sleep(100 * time.Millisecond)
	}
}

func (h *Hub) telnetAcceptLoop() {
	for !h.closed.Load() {
		conn, err := h.telnetLn.Accept()
		if err != nil {
			if h.closed.Load() {
				return
			}
			continue
		}
		go h.serveTelnetClient(conn)
	}
}

func (h *Hub) serveTelnetClient(conn net.Conn) {
	defer conn.Close()

	// Negotiate character-at-a-time mode (IAC WILL ECHO, IAC WILL SGA)
	_, _ = conn.Write([]byte{255, 251, 1, 255, 251, 3})

	// Send a small tail of recent console output so attaching user immediately sees prompt
	if tail := h.RecentLog(2048); len(tail) > 0 {
		_, _ = conn.Write([]byte(tail))
	}

	ch, unsub := h.Subscribe()
	defer unsub()

	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			select {
			case data, ok := <-ch:
				if !ok {
					return
				}
				if _, err := conn.Write(data); err != nil {
					return
				}
			case <-done:
				return
			}
		}
	}()

	buf := make([]byte, 1024)
	for !h.closed.Load() {
		n, err := conn.Read(buf)
		if err != nil {
			return
		}
		cleaned := stripTelnetIAC(buf[:n])
		if len(cleaned) > 0 {
			_ = h.Write(cleaned)
		}
	}
}

// stripTelnetIAC filters Telnet IAC (0xFF) negotiation sequences from client input.
func stripTelnetIAC(in []byte) []byte {
	out := make([]byte, 0, len(in))
	for i := 0; i < len(in); i++ {
		b := in[i]
		if b == 255 { // IAC
			if i+1 >= len(in) {
				break
			}
			cmd := in[i+1]
			switch cmd {
			case 255: // Escaped 0xFF
				out = append(out, 255)
				i++
			case 251, 252, 253, 254: // WILL/WONT/DO/DONT + option byte
				i += 2
			case 250: // SB ... IAC SE
				i += 2
				for i+1 < len(in) {
					if in[i] == 255 && in[i+1] == 240 {
						i++
						break
					}
					i++
				}
			default:
				i++
			}
			continue
		}
		// Convert NUL after CR (telnet CR-NUL) cleanly
		if b == 0 && len(out) > 0 && out[len(out)-1] == '\r' {
			continue
		}
		out = append(out, b)
	}
	return out
}

// RawExpect sends optional input and waits until expectRegex matches or timeout expires.
func (h *Hub) RawExpect(ctx context.Context, input string, expectRegex string, timeout time.Duration) (string, bool, error) {
	h.cmdMu.Lock()
	defer h.cmdMu.Unlock()

	if timeout <= 0 {
		timeout = 10 * time.Second
	}
	var re *regexp.Regexp
	var err error
	if expectRegex != "" {
		re, err = regexp.Compile(expectRegex)
		if err != nil {
			return "", false, fmt.Errorf("invalid expect regex %q: %w", expectRegex, err)
		}
	}

	ch, unsub := h.Subscribe()
	defer unsub()

	if input != "" {
		if err := h.Write([]byte(input)); err != nil {
			return "", false, err
		}
	}

	var buf bytes.Buffer
	timer := time.NewTimer(timeout)
	defer timer.Stop()

	for {
		select {
		case chunk := <-ch:
			buf.Write(chunk)
			if re != nil && re.Match(buf.Bytes()) {
				return buf.String(), true, nil
			}
		case <-timer.C:
			return buf.String(), false, nil
		case <-ctx.Done():
			return buf.String(), false, ctx.Err()
		}
	}
}

func (h *Hub) Close() error {
	if h.closed.Swap(true) {
		return nil
	}
	_ = h.telnetLn.Close()
	h.mu.Lock()
	if h.serialConn != nil {
		_ = h.serialConn.Close()
		h.serialConn = nil
	}
	h.mu.Unlock()
	return nil
}
