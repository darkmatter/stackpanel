package service

import (
	"bytes"
	"encoding/xml"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
)

const LaunchdLabel = "io.stackpanel.agent"

type launchdManager struct {
	home    string
	runCmd  func(name string, args ...string) ([]byte, error)
	uidFunc func() string
}

func newLaunchdManager(home string) *launchdManager {
	return &launchdManager{
		home: home,
		runCmd: func(name string, args ...string) ([]byte, error) {
			bin := name
			if name == "launchctl" {
				if _, err := exec.LookPath("launchctl"); err != nil {
					if _, statErr := os.Stat("/bin/launchctl"); statErr == nil {
						bin = "/bin/launchctl"
					}
				}
			}
			return exec.Command(bin, args...).CombinedOutput()
		},
		uidFunc: currentUID,
	}
}

func (m *launchdManager) Backend() string { return "launchd" }

func (m *launchdManager) ServicePath() string {
	return filepath.Join(m.home, "Library", "LaunchAgents", LaunchdLabel+".plist")
}

func (m *launchdManager) logDir() string {
	return filepath.Join(m.home, "Library", "Logs", "stackpanel")
}

func (m *launchdManager) stdoutLogPath() string {
	return filepath.Join(m.logDir(), "agent.log")
}

func (m *launchdManager) stderrLogPath() string {
	return filepath.Join(m.logDir(), "agent.err.log")
}

func (m *launchdManager) domain() string {
	return "gui/" + m.uidFunc()
}

func (m *launchdManager) serviceTarget() string {
	return m.domain() + "/" + LaunchdLabel
}

// RenderLaunchdPlist produces the macOS LaunchAgent plist for the global agent.
func RenderLaunchdPlist(home, execPath string, opts InstallOptions) (string, error) {
	if home == "" {
		return "", fmt.Errorf("home directory is required")
	}
	if execPath == "" {
		return "", fmt.Errorf("executable path is required")
	}
	progArgs := append([]string{execPath}, agentArgs(opts)...)
	var argsBuf strings.Builder
	for _, arg := range progArgs {
		argsBuf.WriteString("    <string>")
		argsBuf.WriteString(xmlEscape(arg))
		argsBuf.WriteString("</string>\n")
	}
	logDir := filepath.Join(home, "Library", "Logs", "stackpanel")
	return fmt.Sprintf(`<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
  <key>Label</key>
  <string>%s</string>

  <key>ProgramArguments</key>
  <array>
%s  </array>

  <key>WorkingDirectory</key>
  <string>%s</string>

  <key>EnvironmentVariables</key>
  <dict>
    <key>PATH</key>
    <string>%s</string>
    <key>STACKPANEL_DATA_DIR</key>
    <string>%s</string>
    <key>STACKPANEL_SERVICE_MANAGED_BY</key>
    <string>launchd</string>
  </dict>

  <key>RunAtLoad</key>
  <true/>

  <key>KeepAlive</key>
  <true/>

  <key>StandardOutPath</key>
  <string>%s</string>

  <key>StandardErrorPath</key>
  <string>%s</string>
</dict>
</plist>
`,
		xmlEscape(LaunchdLabel),
		argsBuf.String(),
		xmlEscape(home),
		xmlEscape(ServiceEnvPath(home)),
		xmlEscape(filepath.Join(home, ".stack")),
		xmlEscape(filepath.Join(logDir, "agent.log")),
		xmlEscape(filepath.Join(logDir, "agent.err.log")),
	), nil
}

func xmlEscape(s string) string {
	var b bytes.Buffer
	_ = xml.EscapeText(&b, []byte(s))
	return b.String()
}

func (m *launchdManager) Install(opts InstallOptions) error {
	plistPath := m.ServicePath()
	if !opts.Force {
		if _, err := os.Stat(plistPath); err == nil {
			return fmt.Errorf("launchd service already installed at %s (pass --force to overwrite)", plistPath)
		}
	}
	res, err := ResolveExecutable(opts.ExecPath)
	if err != nil {
		return err
	}
	content, err := RenderLaunchdPlist(m.home, res.Path, opts)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(plistPath), 0o755); err != nil {
		return fmt.Errorf("create LaunchAgents directory: %w", err)
	}
	if err := os.MkdirAll(m.logDir(), 0o755); err != nil {
		return fmt.Errorf("create log directory: %w", err)
	}
	// Unload any previously registered instance before replacing the plist.
	_, _ = m.runCmd("launchctl", "bootout", m.domain(), plistPath)

	if err := os.WriteFile(plistPath, []byte(content), 0o644); err != nil {
		return fmt.Errorf("write launchd plist: %w", err)
	}
	if out, err := m.runCmd("launchctl", "bootstrap", m.domain(), plistPath); err != nil {
		// Fall back to legacy load -w only if bootstrap fails on older macOS.
		if legacyOut, legacyErr := m.runCmd("launchctl", "load", "-w", plistPath); legacyErr != nil {
			return fmt.Errorf("launchctl bootstrap failed: %s (%w); legacy load failed: %s", strings.TrimSpace(string(out)), err, strings.TrimSpace(string(legacyOut)))
		}
		return nil
	}
	_, _ = m.runCmd("launchctl", "enable", m.serviceTarget())
	if out, err := m.runCmd("launchctl", "kickstart", "-k", m.serviceTarget()); err != nil {
		return fmt.Errorf("launchctl kickstart failed: %s (%w)", strings.TrimSpace(string(out)), err)
	}
	return nil
}

func (m *launchdManager) Uninstall() error {
	plistPath := m.ServicePath()
	_, _ = m.runCmd("launchctl", "bootout", m.domain(), plistPath)
	_, _ = m.runCmd("launchctl", "unload", "-w", plistPath)
	if err := os.Remove(plistPath); err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("remove launchd plist: %w", err)
	}
	return nil
}

func (m *launchdManager) Start() error {
	plistPath := m.ServicePath()
	if _, err := os.Stat(plistPath); err != nil {
		return fmt.Errorf("service not installed at %s; run 'stack agent service install'", plistPath)
	}
	if _, err := m.runCmd("launchctl", "print", m.serviceTarget()); err != nil {
		if out, err := m.runCmd("launchctl", "bootstrap", m.domain(), plistPath); err != nil {
			return fmt.Errorf("launchctl bootstrap failed: %s (%w)", strings.TrimSpace(string(out)), err)
		}
	}
	if out, err := m.runCmd("launchctl", "kickstart", "-k", m.serviceTarget()); err != nil {
		return fmt.Errorf("launchctl kickstart failed: %s (%w)", strings.TrimSpace(string(out)), err)
	}
	return nil
}

func (m *launchdManager) Stop() error {
	plistPath := m.ServicePath()
	if out, err := m.runCmd("launchctl", "bootout", m.domain(), plistPath); err != nil {
		if !strings.Contains(string(out), "Could not find") && !strings.Contains(string(out), "No such process") {
			return fmt.Errorf("launchctl bootout failed: %s (%w)", strings.TrimSpace(string(out)), err)
		}
	}
	return nil
}

func (m *launchdManager) Restart() error {
	plistPath := m.ServicePath()
	if _, err := os.Stat(plistPath); err != nil {
		return fmt.Errorf("service not installed at %s; run 'stack agent service install'", plistPath)
	}
	if out, err := m.runCmd("launchctl", "kickstart", "-k", m.serviceTarget()); err != nil {
		return m.Start()
	} else {
		_ = out
	}
	return nil
}

func (m *launchdManager) Status() (*Status, error) {
	plistPath := m.ServicePath()
	st := &Status{
		Backend:     m.Backend(),
		ServicePath: plistPath,
	}
	if _, err := os.Stat(plistPath); err == nil {
		st.Installed = true
	}
	out, err := m.runCmd("launchctl", "print", m.serviceTarget())
	if err == nil {
		text := string(out)
		st.Running = strings.Contains(text, "state = running") || strings.Contains(text, "pid = ")
		st.Detail = firstMatchingLine(text, "state = ")
	}
	return st, nil
}

func (m *launchdManager) Logs(opts LogOptions) error {
	out := opts.Out
	if out == nil {
		out = os.Stdout
	}
	lines := opts.Lines
	if lines <= 0 {
		lines = 50
	}
	args := []string{"-n", strconv.Itoa(lines)}
	if opts.Follow {
		args = append(args, "-f")
	}
	var files []string
	for _, p := range []string{m.stdoutLogPath(), m.stderrLogPath()} {
		if _, err := os.Stat(p); err == nil {
			files = append(files, p)
		}
	}
	if len(files) == 0 {
		fmt.Fprintf(out, "No log files found yet in %s\n", m.logDir())
		return nil
	}
	args = append(args, files...)
	cmd := exec.Command("tail", args...)
	cmd.Stdout = out
	cmd.Stderr = out
	return cmd.Run()
}

func firstMatchingLine(text, needle string) string {
	for _, line := range strings.Split(text, "\n") {
		if strings.Contains(line, needle) {
			return strings.TrimSpace(line)
		}
	}
	return ""
}
