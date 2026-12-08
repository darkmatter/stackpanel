// Package service manages the single global per-user Stackpanel agent daemon
// via launchd (macOS) or systemd --user (Linux).
package service

import (
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
)

// InstallOptions configures how the global agent service is installed.
type InstallOptions struct {
	ExecPath string
	Port     int
	Remote   bool
	Force    bool
}

// LogOptions configures how service logs are read.
type LogOptions struct {
	Follow bool
	Lines  int
	Out    io.Writer
}

// Status summarizes the state of the global agent service.
type Status struct {
	Backend     string `json:"backend"`
	Installed   bool   `json:"installed"`
	Running     bool   `json:"running"`
	ServicePath string `json:"service_path"`
	ExecPath    string `json:"exec_path,omitempty"`
	Detail      string `json:"detail,omitempty"`
}

// Manager controls the OS user-level service for the global Stackpanel agent.
type Manager interface {
	Backend() string
	ServicePath() string
	Install(opts InstallOptions) error
	Uninstall() error
	Start() error
	Stop() error
	Restart() error
	Status() (*Status, error)
	Logs(opts LogOptions) error
}

// NewManager returns the platform-appropriate user service manager.
func NewManager() (Manager, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return nil, fmt.Errorf("resolve home directory: %w", err)
	}
	switch runtime.GOOS {
	case "darwin":
		return newLaunchdManager(home), nil
	case "linux":
		return newSystemdManager(home), nil
	default:
		return nil, fmt.Errorf("global agent service is not supported on %s", runtime.GOOS)
	}
}

// ExecutableResolution describes the binary path chosen for the installed service.
type ExecutableResolution struct {
	Path    string
	GCProne bool
}

// ResolveExecutable selects a stable executable path for the service definition.
// Order: explicit --exec, stable PATH lookup ("stack", then "stackpanel"),
// then os.Executable() as a fallback (flagged as GCProne if in /nix/store).
func ResolveExecutable(explicit string) (ExecutableResolution, error) {
	return resolveExecutableWith(explicit, exec.LookPath, os.Executable)
}

func resolveExecutableWith(
	explicit string,
	lookPath func(string) (string, error),
	selfExec func() (string, error),
) (ExecutableResolution, error) {
	if p := strings.TrimSpace(explicit); p != "" {
		abs, err := filepath.Abs(p)
		if err != nil {
			return ExecutableResolution{}, fmt.Errorf("resolve executable %q: %w", p, err)
		}
		return ExecutableResolution{
			Path:    abs,
			GCProne: isGCProneNixStorePath(abs),
		}, nil
	}

	// Prefer stable symlink paths on PATH (e.g. ~/.nix-profile/bin/stack or
	// /run/current-system/sw/bin/stack) over raw /nix/store paths that can be
	// garbage-collected after upgrades.
	var nixStoreCandidate string
	for _, name := range []string{"stack", "stackpanel"} {
		found, err := lookPath(name)
		if err != nil || found == "" {
			continue
		}
		abs, err := filepath.Abs(found)
		if err != nil {
			continue
		}
		if !isGCProneNixStorePath(abs) {
			return ExecutableResolution{Path: abs, GCProne: false}, nil
		}
		if nixStoreCandidate == "" {
			nixStoreCandidate = abs
		}
	}

	if selfExec != nil {
		if self, err := selfExec(); err == nil && self != "" {
			abs, err := filepath.Abs(self)
			if err == nil {
				if !isGCProneNixStorePath(abs) {
					return ExecutableResolution{Path: abs, GCProne: false}, nil
				}
				if nixStoreCandidate == "" {
					nixStoreCandidate = abs
				}
			}
		}
	}

	if nixStoreCandidate != "" {
		return ExecutableResolution{Path: nixStoreCandidate, GCProne: true}, nil
	}

	return ExecutableResolution{}, fmt.Errorf("could not locate stack executable; pass --exec /path/to/stack")
}

func isGCProneNixStorePath(path string) bool {
	return strings.HasPrefix(filepath.Clean(path), "/nix/store/")
}

// ServiceEnvPath constructs a login-safe PATH for the background service so
// Nix, Homebrew, and standard system tools are reachable outside an interactive shell.
func ServiceEnvPath(home string) string {
	candidates := []string{
		filepath.Join(home, ".nix-profile", "bin"),
		"/etc/profiles/per-user/" + os.Getenv("USER") + "/bin",
		"/run/current-system/sw/bin",
		"/nix/var/nix/profiles/default/bin",
		"/opt/homebrew/bin",
		"/usr/local/bin",
		"/usr/bin",
		"/bin",
		"/usr/sbin",
		"/sbin",
	}
	seen := make(map[string]bool, len(candidates))
	var out []string
	for _, dir := range candidates {
		if dir == "" || strings.Contains(dir, "//") || seen[dir] {
			continue
		}
		seen[dir] = true
		out = append(out, dir)
	}
	return strings.Join(out, ":")
}

func agentArgs(opts InstallOptions) []string {
	args := []string{"agent"}
	if opts.Port != 0 && opts.Port != 9876 {
		args = append(args, "--port", fmt.Sprintf("%d", opts.Port))
	}
	if opts.Remote {
		args = append(args, "--remote")
	}
	return args
}
