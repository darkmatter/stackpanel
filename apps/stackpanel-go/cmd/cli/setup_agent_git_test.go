package cmd

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"testing"
)

func TestSetupExposesNixInputsWithoutStagingContents(t *testing.T) {
	root := setupGitFixture(t)
	before := setupGitTestRun(t, root, "diff", "--cached", "--binary")
	writeSetupGitFile(t, root, ".git/info/exclude", "local.env\n")
	included := []string{"flake.lock", ".stack/config.nix", ".stack/reconcile.json", ":[literal].nix", "app/src.go"}
	excluded := []string{"local.env", ".stack/gen/generated.nix", ".stack/keys/new.nix", "packages/gen/env/generated.nix"}
	for _, path := range append(append([]string{}, included...), excluded...) {
		writeSetupGitFile(t, root, path, "input contents\n")
	}
	for range 2 {
		if err := exposeSetupNixInputs(context.Background(), root); err != nil {
			t.Fatal(err)
		}
	}
	for _, path := range included {
		if len(setupGitTestRun(t, root, "ls-files", "--", path)) == 0 {
			t.Errorf("Nix input not visible: %s", path)
		}
	}
	for _, path := range excluded {
		if len(setupGitTestRun(t, root, "ls-files", "--", path)) != 0 {
			t.Errorf("ignored or generated input became visible: %s", path)
		}
	}
	if after := setupGitTestRun(t, root, "diff", "--cached", "--binary"); !bytes.Equal(before, after) {
		t.Fatal("Nix input visibility changed staged contents")
	}
}

func TestSetupNixInputsWithoutGit(t *testing.T) {
	root := t.TempDir()
	writeSetupGitFile(t, root, "flake.nix", "{}")
	if err := exposeSetupNixInputs(context.Background(), root); err != nil {
		t.Fatal(err)
	}
}

func setupGitFixture(t *testing.T) string {
	t.Helper()
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	root := t.TempDir()
	setupGitTestRun(t, root, "init", "-q")
	setupGitTestRun(t, root, "config", "user.name", "Stackpanel Test")
	setupGitTestRun(t, root, "config", "user.email", "test@example.invalid")
	for _, path := range []string{"clean.txt", "staged.txt", "unstaged.txt"} {
		writeSetupGitFile(t, root, path, "committed\n")
	}
	writeSetupGitFile(t, root, ".gitignore", ".stack/gen/\n.stack/profile/\n.stack/state/\n.stack/keys/\n")
	setupGitTestRun(t, root, "add", ".")
	setupGitTestRun(t, root, "commit", "-qm", "fixture")
	writeSetupGitFile(t, root, "staged.txt", "staged user edit\n")
	setupGitTestRun(t, root, "add", "staged.txt")
	writeSetupGitFile(t, root, "staged.txt", "staged user edit\nadditional unstaged edit\n")
	writeSetupGitFile(t, root, "unstaged.txt", "unstaged user edit\n")
	writeSetupGitFile(t, root, "notes [do not touch].txt", "existing untracked content\n")
	return root
}

func setupGitTestRun(t *testing.T, root string, args ...string) []byte {
	t.Helper()
	data, err := setupGitCommand(context.Background(), root, args...)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func writeSetupGitFile(t *testing.T, root, path, content string) {
	t.Helper()
	file := filepath.Join(root, path)
	if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}
