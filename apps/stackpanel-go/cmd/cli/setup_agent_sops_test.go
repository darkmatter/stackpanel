package cmd

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/darkmatter/stackpanel/stackpanel-go/internal/tui"
)

func TestDetectLocalSOPSKeysReadsOnlyPublicKeyNeverPrivateKey(t *testing.T) {
	home := t.TempDir()
	root := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	t.Setenv("SOPS_AGE_KEY_FILE", "")

	ageDir := filepath.Join(home, ".config", "sops", "age")
	if err := os.MkdirAll(ageDir, 0o700); err != nil {
		t.Fatal(err)
	}
	const fakePub = "age1ql3z7hjy54pw3hyww5ayyfg7zqgvc7w3j2elw8zmrj2kg5sfn9aqmcac8p"
	const fakePriv = "AGE-SECRET-KEY-1QQQQQQQQQQQQQQQQQQQQQQQQQQQQQQQQQQQQQQQQQQQQQQQQQQQQQQQQQQ"
	if err := os.WriteFile(
		filepath.Join(ageDir, "keys.txt"),
		[]byte("# created: 2026-01-01\n# public key: "+fakePub+"\n"+fakePriv+"\n"),
		0o600,
	); err != nil {
		t.Fatal(err)
	}

	keys := detectLocalSOPSKeys(root)
	if len(keys) != 1 {
		t.Fatalf("expected 1 detected key, got %+v", keys)
	}
	if keys[0].publicKey != fakePub {
		t.Fatalf("publicKey = %q, want %q", keys[0].publicKey, fakePub)
	}
	if strings.Contains(keys[0].label, "SECRET") || strings.Contains(keys[0].publicKey, "SECRET") {
		t.Fatalf("private key leaked into detected key: %+v", keys[0])
	}
}

func TestSOPSWalkthroughNonInteractiveDefaultsAndConstraint(t *testing.T) {
	home := t.TempDir()
	root := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USER", "alice")
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	t.Setenv("STACKPANEL_USER_CONFIG", filepath.Join(home, "config.yaml"))
	t.Setenv("SOPS_AGE_KEY_FILE", "")

	ageDir := filepath.Join(home, ".config", "sops", "age")
	if err := os.MkdirAll(ageDir, 0o700); err != nil {
		t.Fatal(err)
	}
	const fakePub = "age1ql3z7hjy54pw3hyww5ayyfg7zqgvc7w3j2elw8zmrj2kg5sfn9aqmcac8p"
	const fakePriv = "AGE-SECRET-KEY-1QQQQQQQQQQQQQQQQQQQQQQQQQQQQQQQQQQQQQQQQQQQQQQQQQQQQQQQQQQ"
	if err := os.WriteFile(
		filepath.Join(ageDir, "keys.txt"),
		[]byte("# public key: "+fakePub+"\n"+fakePriv+"\n"),
		0o600,
	); err != nil {
		t.Fatal(err)
	}

	state := &setupManifest{
		Version: 1,
		Root:    root,
		Stage:   "inspection",
		path:    setupStatePath(root),
	}
	var out bytes.Buffer
	ui := tui.NewSetupUI(context.Background(), false, &out)
	defer ui.Close()

	if err := runSetupSOPSWalkthrough(context.Background(), root, ui, state); err != nil {
		t.Fatal(err)
	}
	if state.SOPS == nil || state.SOPS.Skipped {
		t.Fatalf("expected SOPS enabled with detected key, got %+v", state.SOPS)
	}
	if state.SOPS.PublicKey != fakePub || state.SOPS.RecipientName != "alice" {
		t.Fatalf("unexpected SOPS config: %+v", state.SOPS)
	}
	if !strings.Contains(state.Request.Constraints, fakePub) || !strings.Contains(state.Request.Constraints, "dev, prod") {
		t.Fatalf("constraints missing SOPS details: %q", state.Request.Constraints)
	}
	if strings.Contains(state.Request.Constraints, fakePriv) {
		t.Fatal("private key leaked into agent constraints")
	}
}

func TestSOPSWalkthroughKeepsExistingSopsYamlByDefault(t *testing.T) {
	home := t.TempDir()
	root := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("STACKPANEL_USER_CONFIG", filepath.Join(home, "config.yaml"))
	if err := os.WriteFile(filepath.Join(root, ".sops.yaml"), []byte("creation_rules: []\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	state := &setupManifest{
		Version: 1,
		Root:    root,
		Stage:   "inspection",
		path:    setupStatePath(root),
	}
	var out bytes.Buffer
	ui := tui.NewSetupUI(context.Background(), false, &out)
	defer ui.Close()

	if err := runSetupSOPSWalkthrough(context.Background(), root, ui, state); err != nil {
		t.Fatal(err)
	}
	if state.SOPS == nil || !state.SOPS.Skipped || !state.SOPS.KeepExisting {
		t.Fatalf("expected KeepExisting=true when .sops.yaml exists, got %+v", state.SOPS)
	}
	if !strings.Contains(state.Request.Constraints, "keep existing .sops.yaml") {
		t.Fatalf("missing keep-existing constraint: %q", state.Request.Constraints)
	}
}
