package qemu

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"net"
	"sync"
	"time"
)

// QMPClient speaks QEMU Machine Protocol over a Unix domain socket.
type QMPClient struct {
	mu     sync.Mutex
	conn   net.Conn
	reader *bufio.Reader
	closed bool
}

// DialQMP connects to a QMP Unix socket and negotiates capabilities.
func DialQMP(ctx context.Context, sockPath string) (*QMPClient, error) {
	var conn net.Conn
	var err error
	deadline := time.Now().Add(10 * time.Second)
	if d, ok := ctx.Deadline(); ok && d.Before(deadline) {
		deadline = d
	}

	for time.Now().Before(deadline) {
		conn, err = net.DialTimeout("unix", sockPath, 500*time.Millisecond)
		if err == nil {
			break
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(50 * time.Millisecond):
		}
	}
	if err != nil {
		return nil, fmt.Errorf("dial qmp %s: %w", sockPath, err)
	}

	c := &QMPClient{
		conn:   conn,
		reader: bufio.NewReader(conn),
	}

	// Read QMP greeting
	_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	if _, err := c.reader.ReadBytes('\n'); err != nil {
		conn.Close()
		return nil, fmt.Errorf("read qmp greeting: %w", err)
	}
	_ = conn.SetReadDeadline(time.Time{})

	// Negotiate capabilities
	if _, err := c.Execute("qmp_capabilities", nil); err != nil {
		conn.Close()
		return nil, fmt.Errorf("qmp_capabilities: %w", err)
	}
	return c, nil
}

// Execute sends a single QMP command and waits for its return/error response,
// transparently discarding asynchronous QMP events along the way.
func (c *QMPClient) Execute(command string, args map[string]any) (json.RawMessage, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return nil, fmt.Errorf("qmp client closed")
	}

	req := map[string]any{"execute": command}
	if args != nil {
		req["arguments"] = args
	}
	payload, err := json.Marshal(req)
	if err != nil {
		return nil, err
	}
	payload = append(payload, '\n')

	_ = c.conn.SetDeadline(time.Now().Add(30 * time.Second))
	defer func() { _ = c.conn.SetDeadline(time.Time{}) }()

	if _, err := c.conn.Write(payload); err != nil {
		return nil, fmt.Errorf("qmp write %s: %w", command, err)
	}

	for {
		line, err := c.reader.ReadBytes('\n')
		if err != nil {
			return nil, fmt.Errorf("qmp read %s: %w", command, err)
		}
		var env struct {
			Return json.RawMessage `json:"return"`
			Error  *struct {
				Class string `json:"class"`
				Desc  string `json:"desc"`
			} `json:"error"`
			Event string `json:"event"`
		}
		if err := json.Unmarshal(line, &env); err != nil {
			continue
		}
		if env.Event != "" {
			// Skip async event (STOP, RESUME, MIGRATION, etc.)
			continue
		}
		if env.Error != nil {
			return nil, fmt.Errorf("qmp %s error (%s): %s", command, env.Error.Class, env.Error.Desc)
		}
		return env.Return, nil
	}
}

func (c *QMPClient) Stop() error {
	_, err := c.Execute("stop", nil)
	return err
}

func (c *QMPClient) Cont() error {
	_, err := c.Execute("cont", nil)
	return err
}

func (c *QMPClient) Quit() error {
	_, err := c.Execute("quit", nil)
	return err
}

func (c *QMPClient) QueryStatus() (string, error) {
	raw, err := c.Execute("query-status", nil)
	if err != nil {
		return "", err
	}
	var st struct {
		Status  string `json:"status"`
		Running bool   `json:"running"`
	}
	if err := json.Unmarshal(raw, &st); err != nil {
		return "", err
	}
	return st.Status, nil
}

func (c *QMPClient) SetLink(netdevID string, up bool) error {
	_, err := c.Execute("set_link", map[string]any{
		"name": netdevID,
		"up":   up,
	})
	return err
}

func (c *QMPClient) setMappedRAM(enabled bool) error {
	_, err := c.Execute("migrate-set-capabilities", map[string]any{
		"capabilities": []map[string]any{
			{"capability": "mapped-ram", "state": enabled},
		},
	})
	return err
}

func (c *QMPClient) setMaxMigrationBandwidth() {
	// Uncap QEMU's default 128 MiB/s migration throttle so file: / mapped-ram
	// snapshots save and restore at full NVMe / RAM speed (3-6 GB/s)!
	_, _ = c.Execute("migrate-set-parameters", map[string]any{
		"max-bandwidth": int64(100) * 1024 * 1024 * 1024,
	})
}

// SaveStateToFile migrates VM RAM + device state into statePath.
func (c *QMPClient) SaveStateToFile(ctx context.Context, statePath string, useMappedRAM bool) error {
	c.setMaxMigrationBandwidth()
	if useMappedRAM {
		_ = c.setMappedRAM(true)
	}
	uri := "file:" + statePath
	if _, err := c.Execute("migrate", map[string]any{"uri": uri}); err != nil {
		// Fallback to exec:cat if file: URI is unsupported
		if _, err2 := c.Execute("migrate", map[string]any{"uri": "exec:cat > " + statePath}); err2 != nil {
			return fmt.Errorf("migrate failed (%v; fallback: %v)", err, err2)
		}
	}
	return c.waitMigration(ctx)
}

// LoadStateFromFile loads VM RAM + device state into a VM started with `-incoming defer`.
func (c *QMPClient) LoadStateFromFile(ctx context.Context, statePath string, useMappedRAM bool) error {
	c.setMaxMigrationBandwidth()
	if useMappedRAM {
		_ = c.setMappedRAM(true)
	}
	uri := "file:" + statePath
	if _, err := c.Execute("migrate-incoming", map[string]any{"uri": uri}); err != nil {
		if _, err2 := c.Execute("migrate-incoming", map[string]any{"uri": "exec:cat " + statePath}); err2 != nil {
			return fmt.Errorf("migrate-incoming %s failed (%v; fallback: %v)", statePath, err, err2)
		}
	}
	return c.waitMigration(ctx)
}

func (c *QMPClient) waitMigration(ctx context.Context) error {
	for {
		raw, err := c.Execute("query-migrate", nil)
		if err != nil {
			return err
		}
		var st struct {
			Status    string `json:"status"`
			ErrorDesc string `json:"error-desc"`
		}
		if err := json.Unmarshal(raw, &st); err != nil {
			return err
		}
		switch st.Status {
		case "completed":
			return nil
		case "failed", "cancelled":
			return fmt.Errorf("migration %s: %s", st.Status, st.ErrorDesc)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(30 * time.Millisecond):
		}
	}
}

func (c *QMPClient) Close() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return nil
	}
	c.closed = true
	return c.conn.Close()
}
