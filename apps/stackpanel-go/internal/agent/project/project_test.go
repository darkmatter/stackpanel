package project

import (
	"os"
	"path/filepath"
	"testing"
)

func TestFlakeOnlyProjectRecognition(t *testing.T) {
	root := t.TempDir()
	for _, folder := range []string{".stack-unknown", ".stackpanel"} {
		if err := os.Mkdir(filepath.Join(root, folder), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root, folder, "config.nix"), []byte("{}"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for _, tc := range []struct {
		flake string
		want  bool
	}{
		{`{ outputs = { self }: import ./.stack-unknown/config.nix; }`, false},
		{`{ outputs = { self }: import ./.stackpanel/config.nix; }`, false},
		{`{ inputs.stackpanel.url = "path:../framework"; outputs = _: {}; }`, true},
		{`{ outputs = inputs: inputs.stackpanel.lib.mkFlake { inherit inputs; }; }`, true},
		{`{ outputs = { self }: { stackpanelConfig.name = "example"; }; }`, true},
	} {
		file := filepath.Join(root, "flake.nix")
		if err := os.WriteFile(file, []byte(tc.flake), 0o644); err != nil {
			t.Fatal(err)
		}
		if got, _ := checkFlakeForStackpanelWithOptions(file, ValidationOptions{SkipNixEval: true}); got != tc.want {
			t.Errorf("recognized %s: got %v, want %v", tc.flake, got, tc.want)
		}
	}
}

func TestQuickValidateAcceptsStackConfigNestedGitAndJJ(t *testing.T) {
	// Use a directory outside /tmp and /var so isSuspiciousPath does not trigger.
	home, err := os.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}
	base, err := os.MkdirTemp(home, ".stackpanel-quickvalidate-*")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(base) })

	// Plain directory with no markers must still return ErrNotGitRepo.
	plain := filepath.Join(base, "plain")
	if err := os.MkdirAll(plain, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := QuickValidate(plain); err != ErrNotGitRepo {
		t.Fatalf("plain dir: got %v, want ErrNotGitRepo", err)
	}

	// Directory with .stack/config.nix (even without .git) is usable.
	stackOnly := filepath.Join(base, "stack-only")
	if err := os.MkdirAll(filepath.Join(stackOnly, ".stack"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(stackOnly, ".stack", "config.nix"), []byte("{ enable = true; }\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := QuickValidate(stackOnly); err != nil {
		t.Fatalf("stack-only dir should pass QuickValidate: %v", err)
	}

	// Nested subdirectory inside an enclosing git repository is usable.
	mono := filepath.Join(base, "monorepo")
	nested := filepath.Join(mono, "figment")
	if err := os.MkdirAll(filepath.Join(mono, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(nested, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := QuickValidate(nested); err != nil {
		t.Fatalf("nested git dir should pass QuickValidate: %v", err)
	}

	// Jujutsu (.jj) repo without colocated .git is usable.
	jjRepo := filepath.Join(base, "jj-repo")
	if err := os.MkdirAll(filepath.Join(jjRepo, ".jj"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := QuickValidate(jjRepo); err != nil {
		t.Fatalf("jj repo should pass QuickValidate: %v", err)
	}
}
