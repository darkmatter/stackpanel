package service

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRenderLaunchdPlist(t *testing.T) {
	plist, err := RenderLaunchdPlist("/Users/alice", "/Users/alice/.nix-profile/bin/stack", InstallOptions{
		Port:   9876,
		Remote: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"<string>io.stackpanel.agent</string>",
		"<string>/Users/alice/.nix-profile/bin/stack</string>",
		"<string>agent</string>",
		"<string>--remote</string>",
		"<key>WorkingDirectory</key>\n  <string>/Users/alice</string>",
		"<key>RunAtLoad</key>\n  <true/>",
		"<key>KeepAlive</key>\n  <true/>",
		"/Users/alice/Library/Logs/stackpanel/agent.log",
	} {
		if !strings.Contains(plist, want) {
			t.Fatalf("plist missing %q:\n%s", want, plist)
		}
	}
	if strings.Contains(plist, "--port") {
		t.Fatalf("default port should not emit redundant --port flag:\n%s", plist)
	}
}

func TestRenderSystemdUnit(t *testing.T) {
	unit, err := RenderSystemdUnit("/home/alice", "/home/alice/.nix-profile/bin/stack", InstallOptions{
		Port: 9999,
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"ExecStart=/home/alice/.nix-profile/bin/stack agent --port 9999",
		"WorkingDirectory=%h",
		"Restart=on-failure",
		"Environment=STACKPANEL_DATA_DIR=%h/.stack",
		"WantedBy=default.target",
	} {
		if !strings.Contains(unit, want) {
			t.Fatalf("unit missing %q:\n%s", want, unit)
		}
	}
}

func TestResolveExecutablePrefersStablePathOverNixStore(t *testing.T) {
	res, err := resolveExecutableWith(
		"",
		func(name string) (string, error) {
			if name == "stack" {
				return "/home/alice/.nix-profile/bin/stack", nil
			}
			return "", errors.New("not found")
		},
		func() (string, error) { return "/nix/store/abc-stack/bin/stack", nil },
	)
	if err != nil {
		t.Fatal(err)
	}
	if res.Path != "/home/alice/.nix-profile/bin/stack" || res.GCProne {
		t.Fatalf("expected stable PATH binary without GC warning, got %+v", res)
	}

	// Falls back to /nix/store with GCProne warning when nothing stable is on PATH.
	res, err = resolveExecutableWith(
		"",
		func(string) (string, error) { return "", errors.New("not found") },
		func() (string, error) { return "/nix/store/abc-stack/bin/stack", nil },
	)
	if err != nil {
		t.Fatal(err)
	}
	if res.Path != "/nix/store/abc-stack/bin/stack" || !res.GCProne {
		t.Fatalf("expected /nix/store fallback with GCProne=true, got %+v", res)
	}
}

func TestLoadOrCreateIdentityPersistsAcrossRestarts(t *testing.T) {
	path := filepath.Join(t.TempDir(), "agent", "identity.json")
	id1, key1, err := LoadOrCreateIdentity(path)
	if err != nil {
		t.Fatal(err)
	}
	if id1 == "" || len(key1) != 32 {
		t.Fatalf("invalid generated identity: id=%q keylen=%d", id1, len(key1))
	}
	stat, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if stat.Mode().Perm() != 0o600 {
		t.Fatalf("identity file permissions = %o, want 0600", stat.Mode().Perm())
	}

	id2, key2, err := LoadOrCreateIdentity(path)
	if err != nil {
		t.Fatal(err)
	}
	if id1 != id2 || string(key1) != string(key2) {
		t.Fatalf("identity changed across reload: %q vs %q", id1, id2)
	}
}

func TestRuntimeLockPreventsDuplicateInstance(t *testing.T) {
	t.Setenv("STACKPANEL_AGENT_STATE_DIR", t.TempDir())
	lock1, ok, existing, err := AcquireRuntimeLock(9876, "http://127.0.0.1:9876", "direct")
	if err != nil || !ok || existing != nil {
		t.Fatalf("first lock failed: ok=%v existing=%+v err=%v", ok, existing, err)
	}
	defer lock1.Release()

	lock2, ok2, existing2, err := AcquireRuntimeLock(9876, "http://127.0.0.1:9876", "direct")
	if err != nil || ok2 || lock2 != nil {
		t.Fatalf("second lock should not be acquired: ok=%v err=%v", ok2, err)
	}
	if existing2 == nil || existing2.Endpoint != "http://127.0.0.1:9876" {
		t.Fatalf("expected existing runtime info, got %+v", existing2)
	}

	lock1.Release()
	lock3, ok3, _, err := AcquireRuntimeLock(9876, "http://127.0.0.1:9876", "direct")
	if err != nil || !ok3 {
		t.Fatalf("lock after release failed: ok=%v err=%v", ok3, err)
	}
	lock3.Release()
}
