package service

import (
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/gofrs/flock"
)

// StateDir returns the user-level state directory for the global Stackpanel agent.
// Precedence: STACKPANEL_AGENT_STATE_DIR > XDG_STATE_HOME/stackpanel/agent > ~/.local/state/stackpanel/agent.
func StateDir() string {
	if dir := strings.TrimSpace(os.Getenv("STACKPANEL_AGENT_STATE_DIR")); dir != "" {
		return dir
	}
	if xdg := strings.TrimSpace(os.Getenv("XDG_STATE_HOME")); xdg != "" {
		return filepath.Join(xdg, "stackpanel", "agent")
	}
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		home = "."
	}
	return filepath.Join(home, ".local", "state", "stackpanel", "agent")
}

// IdentityPath returns the path where the global agent persists its JWT signing
// key and agent ID so browser pairing survives service restarts.
func IdentityPath() string {
	return filepath.Join(StateDir(), "identity.json")
}

// RuntimePath returns the runtime metadata file path for the given agent port.
func RuntimePath(port int) string {
	if port == 0 || port == 9876 {
		return filepath.Join(StateDir(), "runtime.json")
	}
	return filepath.Join(StateDir(), fmt.Sprintf("runtime-%d.json", port))
}

// LockPath returns the single-instance lock file path for the given agent port.
func LockPath(port int) string {
	if port == 0 || port == 9876 {
		return filepath.Join(StateDir(), "agent.lock")
	}
	return filepath.Join(StateDir(), fmt.Sprintf("agent-%d.lock", port))
}

// PersistedIdentity stores the stable agent ID and HMAC signing key on disk.
type PersistedIdentity struct {
	AgentID    string    `json:"agentId"`
	SigningKey string    `json:"signingKey"`
	CreatedAt  time.Time `json:"createdAt"`
}

// LoadOrCreateIdentity loads a persisted agent identity from path, or creates
// and atomically saves a new one (mode 0600 in a 0700 directory) if missing.
func LoadOrCreateIdentity(path string) (agentID string, signingKey []byte, err error) {
	if data, readErr := os.ReadFile(path); readErr == nil {
		var id PersistedIdentity
		if jsonErr := json.Unmarshal(data, &id); jsonErr == nil && id.AgentID != "" && id.SigningKey != "" {
			if key, decErr := base64.RawURLEncoding.DecodeString(id.SigningKey); decErr == nil && len(key) >= 32 {
				return id.AgentID, key, nil
			}
		}
	} else if !os.IsNotExist(readErr) {
		return "", nil, fmt.Errorf("read agent identity %s: %w", path, readErr)
	}

	signingKey = make([]byte, 32)
	if _, err := rand.Read(signingKey); err != nil {
		return "", nil, fmt.Errorf("generate signing key: %w", err)
	}
	agentIDBytes := make([]byte, 16)
	if _, err := rand.Read(agentIDBytes); err != nil {
		return "", nil, fmt.Errorf("generate agent ID: %w", err)
	}
	agentID = base64.RawURLEncoding.EncodeToString(agentIDBytes)

	payload := PersistedIdentity{
		AgentID:    agentID,
		SigningKey: base64.RawURLEncoding.EncodeToString(signingKey),
		CreatedAt:  time.Now().UTC(),
	}
	if err := writeJSONAtomic(path, payload); err != nil {
		return "", nil, err
	}
	return agentID, signingKey, nil
}

// RuntimeInfo records metadata about the currently active agent instance.
type RuntimeInfo struct {
	PID       int       `json:"pid"`
	Port      int       `json:"port"`
	Endpoint  string    `json:"endpoint"`
	ManagedBy string    `json:"managedBy"`
	StartedAt time.Time `json:"startedAt"`
}

// RuntimeLock represents ownership of the single-instance agent lock for a port.
type RuntimeLock struct {
	lock        *flock.Flock
	runtimePath string
}

// AcquireRuntimeLock attempts a non-blocking exclusive lock for the given port.
// If another live process holds the lock, acquired is false and existing contains
// its RuntimeInfo (if readable).
func AcquireRuntimeLock(port int, endpoint, managedBy string) (*RuntimeLock, bool, *RuntimeInfo, error) {
	dir := StateDir()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, false, nil, fmt.Errorf("create agent state dir: %w", err)
	}
	fl := flock.New(LockPath(port))
	locked, err := fl.TryLock()
	if err != nil {
		return nil, false, nil, fmt.Errorf("acquire agent lock: %w", err)
	}
	if !locked {
		existing, _ := ReadRuntimeInfo(port)
		return nil, false, existing, nil
	}

	if managedBy == "" {
		managedBy = DetectManagedBy()
	}
	info := RuntimeInfo{
		PID:       os.Getpid(),
		Port:      port,
		Endpoint:  endpoint,
		ManagedBy: managedBy,
		StartedAt: time.Now().UTC(),
	}
	rtPath := RuntimePath(port)
	if err := writeJSONAtomic(rtPath, info); err != nil {
		_ = fl.Unlock()
		return nil, false, nil, err
	}
	return &RuntimeLock{lock: fl, runtimePath: rtPath}, true, nil, nil
}

// Release removes the runtime metadata file and releases the file lock.
func (r *RuntimeLock) Release() {
	if r == nil {
		return
	}
	_ = os.Remove(r.runtimePath)
	if r.lock != nil {
		_ = r.lock.Unlock()
	}
}

// ReadRuntimeInfo reads the active agent's runtime metadata for the given port.
func ReadRuntimeInfo(port int) (*RuntimeInfo, error) {
	data, err := os.ReadFile(RuntimePath(port))
	if err != nil {
		return nil, err
	}
	var info RuntimeInfo
	if err := json.Unmarshal(data, &info); err != nil {
		return nil, err
	}
	return &info, nil
}

// DetectManagedBy guesses whether the current process is running under launchd,
// systemd --user, or directly in a shell.
func DetectManagedBy() string {
	if os.Getenv("STACKPANEL_SERVICE_MANAGED_BY") != "" {
		return os.Getenv("STACKPANEL_SERVICE_MANAGED_BY")
	}
	if os.Getenv("INVOCATION_ID") != "" {
		return "systemd-user"
	}
	if os.Getenv("XPC_SERVICE_NAME") != "" && os.Getenv("XPC_SERVICE_NAME") != "0" {
		return "launchd"
	}
	return "direct"
}

func writeJSONAtomic(path string, v any) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return fmt.Errorf("create directory for %s: %w", path, err)
	}
	data, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')
	tmp, err := os.CreateTemp(filepath.Dir(path), ".tmp-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)
	if err := tmp.Chmod(0o600); err != nil {
		tmp.Close()
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmpName, path)
}

func currentUID() string {
	return strconv.Itoa(os.Getuid())
}
