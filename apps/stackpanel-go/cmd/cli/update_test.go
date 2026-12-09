package cmd

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/charmbracelet/lipgloss"
	"github.com/muesli/termenv"

	"github.com/darkmatter/stackpanel/stackpanel-go/internal/update"
)

type cliFakeRunner struct {
	profileJSON string
	onRun       func(dir, name string, args ...string) error
}

func (f *cliFakeRunner) Output(_ context.Context, _ string, _ string, _ ...string) ([]byte, error) {
	if f.profileJSON == "" {
		return []byte(`{"elements":{},"version":3}`), nil
	}
	return []byte(f.profileJSON), nil
}

func (f *cliFakeRunner) Run(_ context.Context, dir string, _, _ io.Writer, name string, args ...string) error {
	if f.onRun != nil {
		return f.onRun(dir, name, args...)
	}
	return nil
}

func resetUpdateCmdState(t *testing.T) {
	t.Helper()
	prevCheck, prevNotice, prevRefresh := updateCheck, updateNotice, updateRefresh
	prevFlakeOnly, prevSelfOnly, prevJSON, prevRoot := updateFlakeOnly, updateSelfOnly, updateJSON, updateProjectRoot
	prevCheckerFactory, prevUpdaterFactory := newUpdateChecker, newUpdater
	t.Cleanup(func() {
		updateCheck, updateNotice, updateRefresh = prevCheck, prevNotice, prevRefresh
		updateFlakeOnly, updateSelfOnly, updateJSON, updateProjectRoot = prevFlakeOnly, prevSelfOnly, prevJSON, prevRoot
		newUpdateChecker, newUpdater = prevCheckerFactory, prevUpdaterFactory
		rootCmd.SetArgs(nil)
		rootCmd.SetOut(nil)
		rootCmd.SetErr(nil)
	})
	updateCheck, updateNotice, updateRefresh = false, false, false
	updateFlakeOnly, updateSelfOnly, updateJSON, updateProjectRoot = false, false, false, ""
}

func writeTestFlake(t *testing.T, dir, lockJSON string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, "flake.nix"), []byte("{}"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "flake.lock"), []byte(lockJSON), 0o644); err != nil {
		t.Fatal(err)
	}
}

const cliTestLock = `{
  "nodes": {
    "nixpkgs": {
      "locked": {
        "owner": "NixOS",
        "repo": "nixpkgs",
        "rev": "1111111111111111111111111111111111111111",
        "type": "github"
      },
      "original": {
        "owner": "NixOS",
        "ref": "nixpkgs-unstable",
        "repo": "nixpkgs",
        "type": "github"
      }
    },
    "stackpanel": {
      "locked": {
        "owner": "darkmatter",
        "repo": "stackpanel",
        "rev": "2222222222222222222222222222222222222222",
        "type": "github"
      },
      "original": {
        "owner": "darkmatter",
        "repo": "stackpanel",
        "type": "github"
      }
    },
    "root": {
      "inputs": {
        "nixpkgs": "nixpkgs",
        "stackpanel": "stackpanel"
      }
    }
  },
  "root": "root",
  "version": 7
}`

func TestUpdateNoticePrintsWhenUpdateExists(t *testing.T) {
	resetUpdateCmdState(t)
	t.Setenv("CI", "")
	t.Setenv("STACKPANEL_NO_UPDATE_CHECK", "")

	projectRoot := t.TempDir()
	writeTestFlake(t, projectRoot, cliTestLock)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/repos/darkmatter/stackpanel/commits/HEAD":
			_, _ = w.Write([]byte("aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"))
		case "/repos/NixOS/nixpkgs/commits/nixpkgs-unstable":
			_, _ = w.Write([]byte("1111111111111111111111111111111111111111"))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	cacheDir := t.TempDir()
	newUpdateChecker = func() *update.Checker {
		return &update.Checker{
			HTTPClient:       srv.Client(),
			GitHubAPIBaseURL: srv.URL,
			Runner:           &cliFakeRunner{},
			CacheDir:         cacheDir,
		}
	}

	var stdout, stderr bytes.Buffer
	rootCmd.SetOut(&stdout)
	rootCmd.SetErr(&stderr)
	rootCmd.SetArgs([]string{"update", "--check", "--notice", "--project-root", projectRoot})

	if err := rootCmd.Execute(); err != nil {
		t.Fatalf("stack update --check --notice failed: %v", err)
	}
	if stdout.Len() != 0 {
		t.Errorf("expected empty stdout for --notice, got %q", stdout.String())
	}
	if !strings.Contains(stderr.String(), "Stackpanel update available (2222222 → aaaaaaa)") {
		t.Errorf("expected update notice on stderr, got %q", stderr.String())
	}
	if !strings.Contains(stderr.String(), "UPDATE") {
		t.Errorf("expected UPDATE badge in notice box, got %q", stderr.String())
	}
	if !strings.Contains(stderr.String(), "╭") || !strings.Contains(stderr.String(), "╰") {
		t.Errorf("expected rounded border box around update notice, got %q", stderr.String())
	}
	if !strings.Contains(stderr.String(), "stack update") {
		t.Errorf("expected hint to run stack update, got %q", stderr.String())
	}
}

func TestRenderUpdateNoticeIncludesANSIStylingInColorMode(t *testing.T) {
	var buf bytes.Buffer
	renderer := lipgloss.NewRenderer(&buf)
	renderer.SetColorProfile(termenv.TrueColor)

	out := renderUpdateNotice(
		renderer,
		"Stackpanel update available (2222222 → aaaaaaa). Run `stack update` to update.",
	)
	if !strings.Contains(out, "\x1b[") {
		t.Errorf("expected ANSI escape sequences in TrueColor mode, got %q", out)
	}
	if !strings.Contains(out, "UPDATE") || !strings.Contains(out, "stack update") {
		t.Errorf("expected badge and command in rendered notice, got %q", out)
	}

	multi := renderUpdateNotice(
		renderer,
		"Stackpanel update available (2222222 → aaaaaaa) and 2 flake inputs can be updated (nixpkgs, prelude). Run `stack update` to update.",
	)
	if !strings.Contains(multi, "and 2 flake inputs can be updated (nixpkgs, prelude)") {
		t.Errorf("expected flake input detail line in rendered notice, got %q", multi)
	}
}

func TestUpdateNoticeSuppressedInCIAndOptOut(t *testing.T) {
	for _, env := range []struct{ key, val string }{
		{"CI", "true"},
		{"STACKPANEL_NO_UPDATE_CHECK", "1"},
	} {
		t.Run(env.key, func(t *testing.T) {
			resetUpdateCmdState(t)
			t.Setenv("CI", "")
			t.Setenv("STACKPANEL_NO_UPDATE_CHECK", "")
			t.Setenv(env.key, env.val)

			called := false
			newUpdateChecker = func() *update.Checker {
				called = true
				return update.NewChecker()
			}

			var stderr bytes.Buffer
			rootCmd.SetErr(&stderr)
			rootCmd.SetArgs([]string{"update", "--check", "--notice"})

			if err := rootCmd.Execute(); err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if called {
				t.Errorf("checker should not run when %s=%s", env.key, env.val)
			}
			if stderr.Len() != 0 {
				t.Errorf("expected silent stderr, got %q", stderr.String())
			}
		})
	}
}

func TestUpdateCheckJSON(t *testing.T) {
	resetUpdateCmdState(t)

	projectRoot := t.TempDir()
	writeTestFlake(t, projectRoot, cliTestLock)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/repos/darkmatter/stackpanel/commits/HEAD":
			_, _ = w.Write([]byte("aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"))
		case "/repos/NixOS/nixpkgs/commits/nixpkgs-unstable":
			_, _ = w.Write([]byte("bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	newUpdateChecker = func() *update.Checker {
		return &update.Checker{
			HTTPClient:       srv.Client(),
			GitHubAPIBaseURL: srv.URL,
			Runner:           &cliFakeRunner{},
			CacheDir:         t.TempDir(),
		}
	}

	var stdout, stderr bytes.Buffer
	rootCmd.SetOut(&stdout)
	rootCmd.SetErr(&stderr)
	rootCmd.SetArgs([]string{"update", "--check", "--json", "--project-root", projectRoot})

	if err := rootCmd.Execute(); err != nil {
		t.Fatalf("stack update --check --json failed: %v", err)
	}

	var parsed update.CheckResult
	if err := json.Unmarshal(stdout.Bytes(), &parsed); err != nil {
		t.Fatalf("invalid JSON output %q: %v", stdout.String(), err)
	}
	if !parsed.HasUpdates() || len(parsed.OutdatedInputs()) != 2 {
		t.Errorf("expected 2 outdated inputs in JSON output, got %+v", parsed)
	}
}

func TestUpdateApplyRunsFlakeAndProfile(t *testing.T) {
	resetUpdateCmdState(t)

	projectRoot := t.TempDir()
	writeTestFlake(t, projectRoot, cliTestLock)

	var runner *cliFakeRunner
	runner = &cliFakeRunner{
		profileJSON: `{
		  "elements": {
		    "stackpanel": {
		      "active": true,
		      "originalUrl": "github:darkmatter/stackpanel",
		      "storePaths": ["/nix/store/old-stackpanel-0.1.0"],
		      "url": "github:darkmatter/stackpanel/2222222222222222222222222222222222222222"
		    }
		  },
		  "version": 3
		}`,
		onRun: func(dir, _ string, args ...string) error {
			joined := strings.Join(args, " ")
			if strings.Contains(joined, "flake update") {
				updated := strings.ReplaceAll(cliTestLock, "2222222222222222222222222222222222222222", "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa")
				return os.WriteFile(filepath.Join(dir, "flake.lock"), []byte(updated), 0o644)
			}
			if strings.Contains(joined, "profile upgrade stackpanel") {
				runner.profileJSON = `{
				  "elements": {
				    "stackpanel": {
				      "active": true,
				      "originalUrl": "github:darkmatter/stackpanel",
				      "storePaths": ["/nix/store/new-stackpanel-0.1.0"],
				      "url": "github:darkmatter/stackpanel/aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
				    }
				  },
				  "version": 3
				}`
			}
			return nil
		},
	}

	newUpdater = func(stdout, stderr io.Writer) *update.Updater {
		return &update.Updater{
			Runner:  runner,
			Checker: &update.Checker{CacheDir: t.TempDir()},
			Stdout:  stdout,
			Stderr:  stderr,
		}
	}

	var stdout, stderr bytes.Buffer
	rootCmd.SetOut(&stdout)
	rootCmd.SetErr(&stderr)
	rootCmd.SetArgs([]string{"update", "--project-root", projectRoot})

	if err := rootCmd.Execute(); err != nil {
		t.Fatalf("stack update failed: %v", err)
	}

	got := stderr.String()
	for _, want := range []string{
		"Updated 1 flake input(s):",
		"stackpanel",
		"2222222 → aaaaaaa",
		"Updated Stackpanel CLI (2222222 → aaaaaaa)",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("stderr missing %q; got:\n%s", want, got)
		}
	}
}

func TestUpdateRejectsConflictingFlags(t *testing.T) {
	resetUpdateCmdState(t)

	var stderr bytes.Buffer
	rootCmd.SetErr(&stderr)
	rootCmd.SetArgs([]string{"update", "--flake-only", "--self-only"})

	err := rootCmd.Execute()
	if err == nil || !strings.Contains(err.Error(), "cannot be used together") {
		t.Fatalf("expected conflict error, got %v", err)
	}
}
