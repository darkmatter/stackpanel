package userconfig

import (
	"path/filepath"
	"testing"
)

func TestManagerReloadsExternalProjectAdditions(t *testing.T) {
	cfgPath := filepath.Join(t.TempDir(), "config.yaml")
	t.Setenv("STACKPANEL_USER_CONFIG", cfgPath)

	daemonMgr, err := NewManager()
	if err != nil {
		t.Fatal(err)
	}
	if got := len(daemonMgr.ListProjects()); got != 0 {
		t.Fatalf("expected 0 initial projects, got %d", got)
	}

	// Simulate another process (such as `stack setup`) registering a new repo.
	cliMgr, err := NewManager()
	if err != nil {
		t.Fatal(err)
	}
	repoPath := filepath.Join(t.TempDir(), "demo-repo")
	added, err := cliMgr.AddProject(repoPath, "demo-repo")
	if err != nil {
		t.Fatal(err)
	}

	// The long-running daemon's manager must pick up the new project without restarting.
	found := daemonMgr.GetProjectByID(added.ID)
	if found == nil || found.Path != added.Path {
		t.Fatalf("daemon manager did not see externally added project %q: got %+v", added.ID, found)
	}
	if list := daemonMgr.ListProjects(); len(list) != 1 || list[0].ID != added.ID {
		t.Fatalf("ListProjects did not reload externally added project: %+v", list)
	}
}
