package console

import (
	"bytes"
	"context"
	"fmt"
	"regexp"
	"strings"
	"time"
)

// VendorProfile defines CLI regexes and behavior for a network OS family.
type VendorProfile struct {
	Name           string
	PromptRe       *regexp.Regexp
	BootPromptRe   *regexp.Regexp // Stricter prompt regex for initial boot detection (avoids Linux boot [OK]/[0-7] false matches)
	MoreRe         *regexp.Regexp
	ConfirmRe      *regexp.Regexp
	ErrorRe        *regexp.Regexp
	PressKeyRe     *regexp.Regexp
	DisablePaging  string
	DisableMonitor string
	ConfigEnterCmd string
	ConfigExitCmd  string
	CommitCmd      string // Non-empty for VRPv8 (NE8000/CE/S6730) / VyOS / IOS-XR
	GetConfigCmd   string
	LineEnding     string
}

var (
	ansiRe   = regexp.MustCompile(`\x1b\[[0-9;?]*[a-zA-Z]|\x1b\][^\x07]*\x07|\x1b[=>]`)
	bsRe     = regexp.MustCompile(`.\x08`)
	syslogRe = regexp.MustCompile(`(?m)^(?:\s*(?:Info:|Warning:|Jan|Feb|Mar|Apr|May|Jun|Jul|Aug|Sep|Oct|Nov|Dec|\*[A-Z][a-z]{2}|%[A-Z0-9_-]+).*\n?)`)
)

func ProfileForVendor(vendor string) *VendorProfile {
	switch strings.ToLower(vendor) {
	case "huawei_vrp8":
		return &VendorProfile{
			Name:           "huawei_vrp8",
			PromptRe:       regexp.MustCompile(`(?m)(?:<[~*]?[A-Za-z][A-Za-z0-9_.\-/:&+@#]*>|\[[~*]?[A-Za-z][A-Za-z0-9_.\-/:&+@#]*\])\s*$`),
			BootPromptRe:   regexp.MustCompile(`(?m)<[~*]?[A-Za-z][A-Za-z0-9_.\-/:&+@#]*>\s*$`),
			MoreRe:         regexp.MustCompile(`----\s*More\s*----`),
			ConfirmRe:      regexp.MustCompile(`(?i)(?:\[Y/N\]|\(y/n\)|\[Y\(yes\)/N\(no\)(?:/C\(cancel\))?\])\s*:?\s*$`),
			ErrorRe:        regexp.MustCompile(`(?i)(?:^|\n)\s*Error:`),
			PressKeyRe:     regexp.MustCompile(`(?i)Press any key|Please press ENTER|continue\?\s*\[Y/N\]`),
			DisablePaging:  "screen-length 0 temporary",
			DisableMonitor: "undo terminal monitor",
			ConfigEnterCmd: "system-view",
			ConfigExitCmd:  "return",
			CommitCmd:      "commit",
			GetConfigCmd:   "display current-configuration",
			LineEnding:     "\r\n",
		}
	case "huawei_vrp5", "huawei":
		return &VendorProfile{
			Name:           "huawei_vrp5",
			PromptRe:       regexp.MustCompile(`(?m)(?:<[A-Za-z][A-Za-z0-9_.\-/&+@#]*>|\[[A-Za-z][A-Za-z0-9_.\-/&+@#]*\])\s*$`),
			BootPromptRe:   regexp.MustCompile(`(?m)<[A-Za-z][A-Za-z0-9_.\-/&+@#]*>\s*$`),
			MoreRe:         regexp.MustCompile(`----\s*More\s*----`),
			ConfirmRe:      regexp.MustCompile(`(?i)(?:\[Y/N\]|\(y/n\)|\[Y\(yes\)/N\(no\)(?:/C\(cancel\))?\])\s*:?\s*$`),
			ErrorRe:        regexp.MustCompile(`(?i)(?:^|\n)\s*Error:`),
			PressKeyRe:     regexp.MustCompile(`(?i)Press any key|Please press ENTER`),
			DisablePaging:  "screen-length 0 temporary",
			DisableMonitor: "undo terminal monitor",
			ConfigEnterCmd: "system-view",
			ConfigExitCmd:  "return",
			CommitCmd:      "",
			GetConfigCmd:   "display current-configuration",
			LineEnding:     "\r\n",
		}
	case "cisco_ios", "cisco_nxos", "arista_eos":
		return &VendorProfile{
			Name:           vendor,
			PromptRe:       regexp.MustCompile(`(?m)[A-Za-z][A-Za-z0-9_.\-/()]*[>#]\s*$`),
			BootPromptRe:   regexp.MustCompile(`(?m)[A-Za-z][A-Za-z0-9_.\-/()]*[>#]\s*$`),
			MoreRe:         regexp.MustCompile(`--More--`),
			ConfirmRe:      regexp.MustCompile(`(?i)\[confirm\]\s*$|\[yes/no\]\s*:?\s*$`),
			ErrorRe:        regexp.MustCompile(`(?i)(?:^|\n)\s*%\s*(?:Invalid|Incomplete|Ambiguous|Error)`),
			PressKeyRe:     regexp.MustCompile(`(?i)Press RETURN|initial configuration dialog`),
			DisablePaging:  "terminal length 0",
			DisableMonitor: "terminal no monitor",
			ConfigEnterCmd: "configure terminal",
			ConfigExitCmd:  "end",
			GetConfigCmd:   "show running-config",
			LineEnding:     "\r\n",
		}
	case "h3c_comware":
		return &VendorProfile{
			Name:           "h3c_comware",
			BootPromptRe:   regexp.MustCompile(`(?m)^<[A-Za-z0-9_.\-/]+>\s*$`),
			PromptRe:       regexp.MustCompile(`(?m)(?:<[A-Za-z0-9_.\-/]+>|\[[A-Za-z0-9_.\-/]+\])\s*$`),
			MoreRe:         regexp.MustCompile(`----\s*More\s*----`),
			ConfirmRe:      regexp.MustCompile(`(?i)\[Y/N\]\s*:?\s*$`),
			ErrorRe:        regexp.MustCompile(`(?i)(?:^|\n)\s*%\s*`),
			PressKeyRe:     regexp.MustCompile(`(?i)Press ENTER`),
			DisablePaging:  "screen-length disable",
			ConfigEnterCmd: "system-view",
			ConfigExitCmd:  "return",
			GetConfigCmd:   "display current-configuration",
			LineEnding:     "\r\n",
		}
	default: // linux / vyos
		return &VendorProfile{
			Name:           "linux",
			PromptRe:       regexp.MustCompile(`(?m)[#$]\s*$`),
			MoreRe:         regexp.MustCompile(`--More--`),
			ConfirmRe:      regexp.MustCompile(`(?i)\[y/N\]\s*$`),
			ErrorRe:        regexp.MustCompile(`(?i)command not found|No such file`),
			PressKeyRe:     regexp.MustCompile(`(?i)login:`),
			DisablePaging:  "",
			ConfigEnterCmd: "",
			ConfigExitCmd:  "",
			GetConfigCmd:   "ip addr && ip route",
			LineEnding:     "\n",
		}
	}
}

// CommandResult is the structured execution result of a single CLI command.
type CommandResult struct {
	Command    string `json:"command"`
	Output     string `json:"output"`
	Prompt     string `json:"prompt"`
	HasError   bool   `json:"has_error"`
	DurationMs int64  `json:"duration_ms"`
}

// WaitReady blocks until the device finishes booting and responds with an active CLI prompt,
// then optionally disables terminal paging.
func (h *Hub) WaitReady(ctx context.Context, profile *VendorProfile, timeout time.Duration) (string, error) {
	if timeout <= 0 {
		timeout = 180 * time.Second
	}
	deadline := time.Now().Add(timeout)
	bootRe := profile.BootPromptRe
	if bootRe == nil {
		bootRe = profile.PromptRe
	}

	// Quick check: maybe already at prompt (e.g. after fast snapshot restore!)
	if prompt, ok := h.probePromptRe(ctx, profile, bootRe, 1500*time.Millisecond); ok {
		h.initSession(ctx, profile)
		return prompt, nil
	}

	ch, unsub := h.Subscribe()
	defer unsub()

	var acc bytes.Buffer
	pokeTicker := time.NewTicker(4 * time.Second)
	defer pokeTicker.Stop()

	for time.Now().Before(deadline) {
		select {
		case chunk := <-ch:
			acc.Write(chunk)
			clean := cleanTerminal(acc.String())
			if len(clean) > 4096 {
				clean = clean[len(clean)-4096:]
			}
			// Check for real boot prompt (e.g. <HUAWEI>)
			if m := bootRe.FindString(clean); m != "" {
				if p, ok := h.probePromptRe(ctx, profile, bootRe, 3*time.Second); ok {
					h.initSession(ctx, profile)
					return p, nil
				}
			}
			// Comware DHCP auto-configuration repeats this prompt on Enter.
			if profile.Name == "h3c_comware" && strings.Contains(strings.ToLower(clean), "press ctrl_c or ctrl_d to break") {
				_ = h.Write([]byte("\x03" + profile.LineEnding))
				acc.Reset()
				continue
			}
			// Handle first-boot password initialization wizard (e.g. Huawei VRPv8 NE8000 / S6730H / USG)
			lowerClean := strings.ToLower(clean)
			if strings.Contains(lowerClean, "confirm password:") || strings.Contains(lowerClean, "enter password:") {
				_ = h.Write([]byte("Huawei@123" + profile.LineEnding))
				acc.Reset()
				continue
			}
			// Handle "Press any key to get started", Cisco initial config dialog, or password change prompt
			if profile.PressKeyRe != nil && profile.PressKeyRe.MatchString(clean) {
				if strings.Contains(lowerClean, "initial configuration dialog") {
					_ = h.Write([]byte("no" + profile.LineEnding))
				} else if strings.Contains(lowerClean, "continue? [y/n]") {
					_ = h.Write([]byte("n" + profile.LineEnding))
				} else {
					_ = h.Write([]byte(profile.LineEnding))
				}
				acc.Reset()
			}
		case <-pokeTicker.C:
			_ = h.Write([]byte(profile.LineEnding))
		case <-ctx.Done():
			return "", ctx.Err()
		}
	}
	return "", fmt.Errorf("timeout waiting for %s CLI prompt (recent tail: %q)", profile.Name, tailString(cleanTerminal(h.RecentLog(1024)), 300))
}

func (h *Hub) probePromptRe(ctx context.Context, profile *VendorProfile, re *regexp.Regexp, wait time.Duration) (string, bool) {
	h.cmdMu.Lock()
	defer h.cmdMu.Unlock()

	ch, unsub := h.Subscribe()
	defer unsub()

	if err := h.Write([]byte(profile.LineEnding)); err != nil {
		return "", false
	}

	var buf bytes.Buffer
	timer := time.NewTimer(wait)
	defer timer.Stop()
	for {
		select {
		case chunk := <-ch:
			buf.Write(chunk)
			clean := cleanTerminal(buf.String())
			if m := re.FindString(clean); m != "" {
				return strings.TrimSpace(m), true
			}
		case <-timer.C:
			return "", false
		case <-ctx.Done():
			return "", false
		}
	}
}

// ExecCommands runs one or more CLI commands synchronously over the managed ConsoleHub.
func (h *Hub) ExecCommands(ctx context.Context, profile *VendorProfile, commands []string, perCmdTimeout time.Duration) ([]CommandResult, error) {
	h.cmdMu.Lock()
	defer h.cmdMu.Unlock()

	if perCmdTimeout <= 0 {
		perCmdTimeout = 15 * time.Second
	}

	results := make([]CommandResult, 0, len(commands))
	for _, cmd := range commands {
		res, err := h.execSingleLocked(ctx, profile, cmd, perCmdTimeout)
		results = append(results, res)
		if err != nil {
			return results, err
		}
	}
	return results, nil
}

func (h *Hub) initSession(ctx context.Context, profile *VendorProfile) {
	var initCmds []string
	if profile.Name == "cisco_ios" || profile.Name == "arista_eos" {
		initCmds = append(initCmds, "enable")
	}
	if profile.DisablePaging != "" {
		initCmds = append(initCmds, profile.DisablePaging)
	}
	if profile.DisableMonitor != "" {
		initCmds = append(initCmds, profile.DisableMonitor)
	}
	if len(initCmds) > 0 {
		_, _ = h.ExecCommands(ctx, profile, initCmds, 5*time.Second)
	}
}

// PushConfig enters configuration mode, pushes config lines, optionally commits (VRPv8),
// and returns to user view.
func (h *Hub) PushConfig(ctx context.Context, profile *VendorProfile, lines []string, commit bool, timeout time.Duration) ([]CommandResult, error) {
	seq := make([]string, 0, len(lines)+5)
	if profile.DisableMonitor != "" {
		seq = append(seq, profile.DisableMonitor)
	}
	if profile.DisablePaging != "" {
		seq = append(seq, profile.DisablePaging)
	}
	if profile.ConfigEnterCmd != "" {
		seq = append(seq, profile.ConfigEnterCmd)
	}
	for _, l := range lines {
		trimmed := strings.TrimSpace(l)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") || strings.HasPrefix(trimmed, "!") {
			continue
		}
		seq = append(seq, trimmed)
	}
	if commit && profile.CommitCmd != "" {
		seq = append(seq, profile.CommitCmd)
	}
	if profile.ConfigExitCmd != "" {
		seq = append(seq, profile.ConfigExitCmd)
	}
	return h.ExecCommands(ctx, profile, seq, timeout)
}

func (h *Hub) execSingleLocked(ctx context.Context, profile *VendorProfile, cmd string, timeout time.Duration) (CommandResult, error) {
	t0 := time.Now()
	ch, unsub := h.Subscribe()
	defer unsub()

	// Drain any stale buffered bytes briefly (e.g. trailing async syslog)
	time.Sleep(30 * time.Millisecond)
drain:
	for {
		select {
		case <-ch:
		default:
			break drain
		}
	}

	if err := h.Write([]byte(cmd + profile.LineEnding)); err != nil {
		return CommandResult{Command: cmd, HasError: true}, err
	}

	var raw bytes.Buffer
	timer := time.NewTimer(timeout)
	defer timer.Stop()

	for {
		select {
		case chunk := <-ch:
			raw.Write(chunk)
			clean := cleanTerminal(raw.String())

			// Auto-page on ---- More ----
			if profile.MoreRe != nil && profile.MoreRe.MatchString(clean) {
				_ = h.Write([]byte(" "))
				// Clear the More marker from raw buffer so we don't re-trigger
				cleaned := profile.MoreRe.ReplaceAllString(clean, "")
				raw.Reset()
				raw.WriteString(cleaned)
				timer.Reset(timeout)
				continue
			}

			// Handle interactive [Y/N] confirmation prompts gracefully (default Y for config actions)
			if profile.ConfirmRe != nil && profile.ConfirmRe.MatchString(clean) {
				_ = h.Write([]byte("Y" + profile.LineEnding))
				timer.Reset(timeout)
				continue
			}

			// Check for CLI prompt at the end of output
			// Make sure we got past the echoed command itself (at least a newline)
			if strings.Contains(clean, "\n") {
				if locs := profile.PromptRe.FindAllStringIndex(clean, -1); len(locs) > 0 {
					loc := locs[len(locs)-1]
					if loc[1] == len(clean) {
						prompt := strings.TrimSpace(clean[loc[0]:loc[1]])
						body := clean[:loc[0]]
						body = stripEchoedCommand(body, cmd)
						return CommandResult{
							Command:    cmd,
							Output:     strings.TrimSpace(body),
							Prompt:     prompt,
							HasError:   profile.ErrorRe != nil && profile.ErrorRe.MatchString(body),
							DurationMs: time.Since(t0).Milliseconds(),
						}, nil
					}
				}
			}

		case <-timer.C:
			clean := cleanTerminal(raw.String())
			return CommandResult{
				Command:    cmd,
				Output:     strings.TrimSpace(stripEchoedCommand(clean, cmd)),
				HasError:   true,
				DurationMs: time.Since(t0).Milliseconds(),
			}, fmt.Errorf("command %q timed out after %v", cmd, timeout)

		case <-ctx.Done():
			return CommandResult{Command: cmd, HasError: true}, ctx.Err()
		}
	}
}

func cleanTerminal(s string) string {
	s = strings.ReplaceAll(s, "\r\n", "\n")
	s = strings.ReplaceAll(s, "\r", "\n")
	s = ansiRe.ReplaceAllString(s, "")
	for strings.Contains(s, "\x08") {
		next := bsRe.ReplaceAllString(s, "")
		if next == s {
			s = strings.ReplaceAll(s, "\x08", "")
			break
		}
		s = next
	}
	return s
}

func stripEchoedCommand(body, cmd string) string {
	lines := strings.Split(body, "\n")
	if len(lines) > 0 && strings.Contains(lines[0], strings.TrimSpace(cmd)) {
		lines = lines[1:]
	}
	return strings.Join(lines, "\n")
}

func tailString(s string, max int) string {
	if len(s) <= max {
		return s
	}
	return s[len(s)-max:]
}
