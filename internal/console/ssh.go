package console

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"strings"
	"time"

	"golang.org/x/crypto/ssh"
)

// SSHConfig configures an SSH session to a network device (OOB or in-band).
type SSHConfig struct {
	Addr     string // host:port
	Username string
	Password string
	Timeout  time.Duration
}

// ExecViaSSH opens an interactive SSH PTY shell (compatible with Huawei VRP / Cisco IOS / Linux)
// and executes the given commands using the vendor CLI profile.
func ExecViaSSH(ctx context.Context, cfg SSHConfig, profile *VendorProfile, commands []string, perCmdTimeout time.Duration) ([]CommandResult, error) {
	if cfg.Timeout <= 0 {
		cfg.Timeout = 5 * time.Second
	}
	if perCmdTimeout <= 0 {
		perCmdTimeout = 15 * time.Second
	}

	sshCfg := &ssh.ClientConfig{
		User: cfg.Username,
		Auth: []ssh.AuthMethod{
			ssh.Password(cfg.Password),
			ssh.KeyboardInteractive(func(user, instruction string, questions []string, echos []bool) ([]string, error) {
				ans := make([]string, len(questions))
				for i := range ans {
					ans[i] = cfg.Password
				}
				return ans, nil
			}),
		},
		HostKeyCallback: ssh.InsecureIgnoreHostKey(),
		Timeout:         cfg.Timeout,
		Config: ssh.Config{
			// Legacy network devices (VRP/IOS) often require older KEX/ciphers
			KeyExchanges: []string{
				"curve25519-sha256", "curve25519-sha256@libssh.org",
				"ecdh-sha2-nistp256", "diffie-hellman-group14-sha256",
				"diffie-hellman-group14-sha1", "diffie-hellman-group1-sha1",
			},
			Ciphers: []string{
				"aes128-gcm@openssh.com", "aes128-ctr", "aes256-ctr", "aes128-cbc", "3des-cbc",
			},
		},
	}

	client, err := ssh.Dial("tcp", cfg.Addr, sshCfg)
	if err != nil {
		return nil, fmt.Errorf("ssh dial %s: %w", cfg.Addr, err)
	}
	defer client.Close()

	sess, err := client.NewSession()
	if err != nil {
		return nil, fmt.Errorf("ssh session: %w", err)
	}
	defer sess.Close()

	modes := ssh.TerminalModes{
		ssh.ECHO:          1,
		ssh.TTY_OP_ISPEED: 38400,
		ssh.TTY_OP_OSPEED: 38400,
	}
	if err := sess.RequestPty("vt100", 40, 200, modes); err != nil {
		return nil, fmt.Errorf("ssh pty: %w", err)
	}

	stdin, err := sess.StdinPipe()
	if err != nil {
		return nil, err
	}
	stdout, err := sess.StdoutPipe()
	if err != nil {
		return nil, err
	}
	if err := sess.Shell(); err != nil {
		return nil, fmt.Errorf("ssh shell: %w", err)
	}

	ch := make(chan []byte, 128)
	go func() {
		defer close(ch)
		buf := make([]byte, 4096)
		for {
			n, err := stdout.Read(buf)
			if n > 0 {
				cp := make([]byte, n)
				copy(cp, buf[:n])
				ch <- cp
			}
			if err != nil && err != io.EOF {
				return
			}
			if err == io.EOF {
				return
			}
		}
	}()

	// Wait for initial prompt
	if _, _, err := readUntilPrompt(ctx, ch, stdin, profile, "", 8*time.Second); err != nil {
		return nil, fmt.Errorf("ssh initial prompt: %w", err)
	}
	if profile.DisablePaging != "" {
		_, _, _ = readUntilPrompt(ctx, ch, stdin, profile, profile.DisablePaging, 5*time.Second)
	}

	results := make([]CommandResult, 0, len(commands))
	for _, cmd := range commands {
		t0 := time.Now()
		body, prompt, err := readUntilPrompt(ctx, ch, stdin, profile, cmd, perCmdTimeout)
		res := CommandResult{
			Command:    cmd,
			Output:     strings.TrimSpace(body),
			Prompt:     prompt,
			HasError:   err != nil || (profile.ErrorRe != nil && profile.ErrorRe.MatchString(body)),
			DurationMs: time.Since(t0).Milliseconds(),
		}
		results = append(results, res)
		if err != nil {
			return results, err
		}
	}
	return results, nil
}

func readUntilPrompt(ctx context.Context, ch <-chan []byte, stdin io.Writer, profile *VendorProfile, cmd string, timeout time.Duration) (string, string, error) {
	if cmd != "" {
		if _, err := stdin.Write([]byte(cmd + profile.LineEnding)); err != nil {
			return "", "", err
		}
	}
	var raw bytes.Buffer
	timer := time.NewTimer(timeout)
	defer timer.Stop()

	for {
		select {
		case chunk, ok := <-ch:
			if !ok {
				return cleanTerminal(raw.String()), "", io.EOF
			}
			raw.Write(chunk)
			clean := cleanTerminal(raw.String())
			if profile.MoreRe != nil && profile.MoreRe.MatchString(clean) {
				_, _ = stdin.Write([]byte(" "))
				cleaned := profile.MoreRe.ReplaceAllString(clean, "")
				raw.Reset()
				raw.WriteString(cleaned)
				timer.Reset(timeout)
				continue
			}
			if loc := profile.PromptRe.FindStringIndex(clean); loc != nil && loc[1] == len(clean) {
				if cmd == "" || strings.Contains(clean, "\n") {
					prompt := strings.TrimSpace(clean[loc[0]:loc[1]])
					body := stripEchoedCommand(clean[:loc[0]], cmd)
					return body, prompt, nil
				}
			}
		case <-timer.C:
			return cleanTerminal(raw.String()), "", fmt.Errorf("ssh timeout on %q", cmd)
		case <-ctx.Done():
			return "", "", ctx.Err()
		}
	}
}
