package service

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
)

const SystemdUnitName = "stackpanel-agent.service"

type systemdManager struct {
	home   string
	runCmd func(name string, args ...string) ([]byte, error)
}

func newSystemdManager(home string) *systemdManager {
	return &systemdManager{
		home: home,
		runCmd: func(name string, args ...string) ([]byte, error) {
			return exec.Command(name, args...).CombinedOutput()
		},
	}
}

func (m *systemdManager) Backend() string { return "systemd-user" }

func (m *systemdManager) ServicePath() string {
	configHome := strings.TrimSpace(os.Getenv("XDG_CONFIG_HOME"))
	if configHome == "" {
		configHome = filepath.Join(m.home, ".config")
	}
	return filepath.Join(configHome, "systemd", "user", SystemdUnitName)
}

// RenderSystemdUnit produces the Linux systemd --user service unit for the global agent.
func RenderSystemdUnit(home, execPath string, opts InstallOptions) (string, error) {
	if home == "" {
		return "", fmt.Errorf("home directory is required")
	}
	if execPath == "" {
		return "", fmt.Errorf("executable path is required")
	}
	parts := append([]string{systemdQuoteArg(execPath)}, agentArgs(opts)...)
	return fmt.Sprintf(`[Unit]
Description=Stackpanel Agent
After=network.target

[Service]
Type=simple
ExecStart=%s
WorkingDirectory=%%h
Restart=on-failure
RestartSec=3
Environment=STACKPANEL_DATA_DIR=%%h/.stack
Environment=STACKPANEL_SERVICE_MANAGED_BY=systemd-user
Environment=PATH=%s

[Install]
WantedBy=default.target
`,
		strings.Join(parts, " "),
		ServiceEnvPath(home),
	), nil
}

func systemdQuoteArg(arg string) string {
	if !strings.ContainsAny(arg, " \t\"'\\") {
		return arg
	}
	escaped := strings.ReplaceAll(arg, "\\", "\\\\")
	escaped = strings.ReplaceAll(escaped, "\"", "\\\"")
	return "\"" + escaped + "\""
}

func (m *systemdManager) Install(opts InstallOptions) error {
	unitPath := m.ServicePath()
	if !opts.Force {
		if _, err := os.Stat(unitPath); err == nil {
			return fmt.Errorf("systemd user service already installed at %s (pass --force to overwrite)", unitPath)
		}
	}
	res, err := ResolveExecutable(opts.ExecPath)
	if err != nil {
		return err
	}
	content, err := RenderSystemdUnit(m.home, res.Path, opts)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(unitPath), 0o755); err != nil {
		return fmt.Errorf("create systemd user directory: %w", err)
	}
	if err := os.WriteFile(unitPath, []byte(content), 0o644); err != nil {
		return fmt.Errorf("write systemd unit: %w", err)
	}
	if out, err := m.runCmd("systemctl", "--user", "daemon-reload"); err != nil {
		return fmt.Errorf("systemctl --user daemon-reload failed: %s (%w)", strings.TrimSpace(string(out)), err)
	}
	if out, err := m.runCmd("systemctl", "--user", "enable", "--now", SystemdUnitName); err != nil {
		return fmt.Errorf("systemctl --user enable --now failed: %s (%w)", strings.TrimSpace(string(out)), err)
	}
	// If unit was already active with old config, restart to pick up the new unit.
	_, _ = m.runCmd("systemctl", "--user", "restart", SystemdUnitName)
	return nil
}

func (m *systemdManager) Uninstall() error {
	_, _ = m.runCmd("systemctl", "--user", "disable", "--now", SystemdUnitName)
	unitPath := m.ServicePath()
	if err := os.Remove(unitPath); err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("remove systemd unit: %w", err)
	}
	_, _ = m.runCmd("systemctl", "--user", "daemon-reload")
	return nil
}

func (m *systemdManager) Start() error {
	if out, err := m.runCmd("systemctl", "--user", "start", SystemdUnitName); err != nil {
		return fmt.Errorf("systemctl --user start failed: %s (%w)", strings.TrimSpace(string(out)), err)
	}
	return nil
}

func (m *systemdManager) Stop() error {
	if out, err := m.runCmd("systemctl", "--user", "stop", SystemdUnitName); err != nil {
		return fmt.Errorf("systemctl --user stop failed: %s (%w)", strings.TrimSpace(string(out)), err)
	}
	return nil
}

func (m *systemdManager) Restart() error {
	if out, err := m.runCmd("systemctl", "--user", "restart", SystemdUnitName); err != nil {
		return fmt.Errorf("systemctl --user restart failed: %s (%w)", strings.TrimSpace(string(out)), err)
	}
	return nil
}

func (m *systemdManager) Status() (*Status, error) {
	unitPath := m.ServicePath()
	st := &Status{
		Backend:     m.Backend(),
		ServicePath: unitPath,
	}
	if _, err := os.Stat(unitPath); err == nil {
		st.Installed = true
	}
	out, err := m.runCmd("systemctl", "--user", "is-active", SystemdUnitName)
	state := strings.TrimSpace(string(out))
	st.Detail = state
	st.Running = err == nil && state == "active"
	return st, nil
}

func (m *systemdManager) Logs(opts LogOptions) error {
	out := opts.Out
	if out == nil {
		out = os.Stdout
	}
	lines := opts.Lines
	if lines <= 0 {
		lines = 50
	}
	args := []string{"--user", "-u", SystemdUnitName, "-n", strconv.Itoa(lines), "--no-pager"}
	if opts.Follow {
		args = append(args, "-f")
	}
	cmd := exec.Command("journalctl", args...)
	cmd.Stdout = out
	cmd.Stderr = out
	return cmd.Run()
}
