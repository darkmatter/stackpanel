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
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/charmbracelet/lipgloss"
	"github.com/muesli/termenv"

	"github.com/darkmatter/stackpanel/stackpanel-go/internal/cmdhooks"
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
	prevFlakeOnly, prevSelfOnly, prevJSON, prevNoHooks, prevRoot := updateFlakeOnly, updateSelfOnly, updateJSON, updateNoHooks, updateProjectRoot
	prevCheckerFactory, prevUpdaterFactory := newUpdateChecker, newUpdater
	prevLoadHooks, prevHookRunner := loadCommandHooks, newHookRunner
	t.Cleanup(func() {
		updateCheck, updateNotice, updateRefresh = prevCheck, prevNotice, prevRefresh
		updateFlakeOnly, updateSelfOnly, updateJSON, updateNoHooks, updateProjectRoot = prevFlakeOnly, prevSelfOnly, prevJSON, prevNoHooks, prevRoot
		newUpdateChecker, newUpdater = prevCheckerFactory, prevUpdaterFactory
		loadCommandHooks, newHookRunner = prevLoadHooks, prevHookRunner
		_ = updateCmd.Flags().Parse([]string{"--"})
		rootCmd.SetArgs(nil)
		rootCmd.SetOut(nil)
		rootCmd.SetErr(nil)
	})
	updateCheck, updateNotice, updateRefresh = false, false, false
	updateFlakeOnly, updateSelfOnly, updateJSON, updateNoHooks, updateProjectRoot = false, false, false, false, ""
	_ = updateCmd.Flags().Parse([]string{"--"})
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

func writeUpdateHookScript(t *testing.T, dir, name, body string) string {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestUpdateHooksPrePostOrderAndRefreshFromFlake(t *testing.T) {
	for _, lockChanged := range []bool{false, true} {
		name := "lock_unchanged"
		if lockChanged {
			name = "lock_changed"
		}
		t.Run(name, func(t *testing.T) {
			resetUpdateCmdState(t)
			t.Setenv("STACKPANEL_NO_HOOKS", "")

			projectRoot := t.TempDir()
			writeTestFlake(t, projectRoot, cliTestLock)

			logFile := filepath.Join(projectRoot, "events.log")
			preScript := writeUpdateHookScript(
				t,
				projectRoot,
				"pre.sh",
				"#!/bin/sh\necho \"pre:$STACKPANEL_UPDATE_INPUTS\" >> "+strconv.Quote(logFile)+"\n",
			)
			postScript := writeUpdateHookScript(
				t,
				projectRoot,
				"post.sh",
				"#!/bin/sh\necho \"post:$STACKPANEL_UPDATE_LOCK_CHANGED:$STACKPANEL_UPDATE_INPUTS\" >> "+strconv.Quote(logFile)+"\n",
			)

			var loadCalls []cmdhooks.LoadOptions
			loadCommandHooks = func(_ context.Context, opts cmdhooks.LoadOptions) ([]cmdhooks.Hook, error) {
				loadCalls = append(loadCalls, opts)
				return []cmdhooks.Hook{
					{ID: "update:pre", Command: cmdhooks.CommandUpdate, Phase: cmdhooks.PhasePre, Name: "pre", ScriptPath: preScript},
					{ID: "update:post", Command: cmdhooks.CommandUpdate, Phase: cmdhooks.PhasePost, Name: "post", Module: "bun", ScriptPath: postScript},
				}, nil
			}

			runner := &cliFakeRunner{
				onRun: func(dir, _ string, args ...string) error {
					f, err := os.OpenFile(logFile, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
					if err != nil {
						return err
					}
					_, _ = f.WriteString("updater\n")
					_ = f.Close()
					if lockChanged && strings.Contains(strings.Join(args, " "), "flake update") {
						updated := strings.ReplaceAll(cliTestLock, "2222222222222222222222222222222222222222", "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa")
						return os.WriteFile(filepath.Join(dir, "flake.lock"), []byte(updated), 0o644)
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
			rootCmd.SetArgs([]string{"update", "nixpkgs", "--flake-only", "--project-root", projectRoot})

			if err := rootCmd.Execute(); err != nil {
				t.Fatalf("stack update failed: %v", err)
			}

			wantLoads := 1
			if lockChanged {
				wantLoads = 2
			}
			if len(loadCalls) != wantLoads {
				t.Fatalf("expected %d hook load(s) for lockChanged=%v, got %d: %+v", wantLoads, lockChanged, len(loadCalls), loadCalls)
			}
			if loadCalls[0].RefreshFromFlake {
				t.Errorf("pre hook load must have RefreshFromFlake=false")
			}
			if lockChanged && !loadCalls[1].RefreshFromFlake {
				t.Errorf("post hook load must have RefreshFromFlake=true when lock changed")
			}

			raw, err := os.ReadFile(logFile)
			if err != nil {
				t.Fatal(err)
			}
			wantFlag := "0"
			if lockChanged {
				wantFlag = "1"
			}
			wantEvents := []string{"pre:nixpkgs", "updater", "post:" + wantFlag + ":nixpkgs"}
			gotEvents := strings.Split(strings.TrimSpace(string(raw)), "\n")
			if !slices.Equal(gotEvents, wantEvents) {
				t.Errorf("event order = %v, want %v", gotEvents, wantEvents)
			}
		})
	}
}

func TestUpdatePreHookFailureAbortsUpdater(t *testing.T) {
	resetUpdateCmdState(t)
	t.Setenv("STACKPANEL_NO_HOOKS", "")

	projectRoot := t.TempDir()
	writeTestFlake(t, projectRoot, cliTestLock)

	failScript := writeUpdateHookScript(t, projectRoot, "fail-pre.sh", "#!/bin/sh\nexit 5\n")
	loadCommandHooks = func(_ context.Context, _ cmdhooks.LoadOptions) ([]cmdhooks.Hook, error) {
		return []cmdhooks.Hook{
			{ID: "update:guard", Command: cmdhooks.CommandUpdate, Phase: cmdhooks.PhasePre, Name: "guard", ScriptPath: failScript},
		}, nil
	}

	updaterCalled := false
	newUpdater = func(stdout, stderr io.Writer) *update.Updater {
		return &update.Updater{
			Runner: &cliFakeRunner{
				onRun: func(_, _ string, _ ...string) error {
					updaterCalled = true
					return nil
				},
			},
			Checker: &update.Checker{CacheDir: t.TempDir()},
			Stdout:  stdout,
			Stderr:  stderr,
		}
	}

	var stderr bytes.Buffer
	rootCmd.SetErr(&stderr)
	rootCmd.SetArgs([]string{"update", "--flake-only", "--project-root", projectRoot})

	err := rootCmd.Execute()
	if err == nil || !strings.Contains(err.Error(), "guard") {
		t.Fatalf("expected pre-hook failure error, got %v", err)
	}
	if updaterCalled {
		t.Fatal("updater.Run must not execute when pre-update hook fails")
	}
}

func TestUpdateSkipsHooksOnNoHooksCheckNoticeAndSelfOnly(t *testing.T) {
	cases := []struct {
		name string
		args []string
	}{
		{"no-hooks", []string{"update", "--flake-only", "--no-hooks"}},
		{"self-only", []string{"update", "--self-only"}},
		{"check", []string{"update", "--check"}},
		{"notice", []string{"update", "--check", "--notice"}},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			resetUpdateCmdState(t)
			t.Setenv("STACKPANEL_NO_HOOKS", "")
			t.Setenv("CI", "")
			t.Setenv("STACKPANEL_NO_UPDATE_CHECK", "")

			projectRoot := t.TempDir()
			writeTestFlake(t, projectRoot, cliTestLock)

			hooksLoaded := false
			loadCommandHooks = func(_ context.Context, _ cmdhooks.LoadOptions) ([]cmdhooks.Hook, error) {
				hooksLoaded = true
				return nil, nil
			}

			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				_, _ = w.Write([]byte("1111111111111111111111111111111111111111"))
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
			newUpdater = func(stdout, stderr io.Writer) *update.Updater {
				return &update.Updater{
					Runner:  &cliFakeRunner{},
					Checker: &update.Checker{CacheDir: t.TempDir()},
					Stdout:  stdout,
					Stderr:  stderr,
				}
			}

			var stdout, stderr bytes.Buffer
			rootCmd.SetOut(&stdout)
			rootCmd.SetErr(&stderr)
			rootCmd.SetArgs(append(tc.args, "--project-root", projectRoot))

			if err := rootCmd.Execute(); err != nil {
				t.Fatalf("command %v failed: %v", tc.args, err)
			}
			if hooksLoaded {
				t.Errorf("%s must never load or run hooks", tc.name)
			}
		})
	}
}

func TestUpdateJSONKeepsStdoutPureAndIncludesHooks(t *testing.T) {
	resetUpdateCmdState(t)
	t.Setenv("STACKPANEL_NO_HOOKS", "")

	projectRoot := t.TempDir()
	writeTestFlake(t, projectRoot, cliTestLock)

	noisyHook := writeUpdateHookScript(
		t,
		projectRoot,
		"noisy.sh",
		"#!/bin/sh\necho 'not-json stdout from hook'\necho 'stderr from hook' >&2\n",
	)
	loadCommandHooks = func(_ context.Context, _ cmdhooks.LoadOptions) ([]cmdhooks.Hook, error) {
		return []cmdhooks.Hook{{
			ID:         "update:bun-install",
			Command:    cmdhooks.CommandUpdate,
			Phase:      cmdhooks.PhasePost,
			Name:       "bun-install",
			Module:     "bun",
			ScriptPath: noisyHook,
		}}, nil
	}
	newUpdater = func(stdout, stderr io.Writer) *update.Updater {
		return &update.Updater{
			Runner:  &cliFakeRunner{},
			Checker: &update.Checker{CacheDir: t.TempDir()},
			Stdout:  stdout,
			Stderr:  stderr,
		}
	}

	var stdout, stderr bytes.Buffer
	rootCmd.SetOut(&stdout)
	rootCmd.SetErr(&stderr)
	rootCmd.SetArgs([]string{"update", "--flake-only", "--json", "--project-root", projectRoot})

	if err := rootCmd.Execute(); err != nil {
		t.Fatalf("stack update --json failed: %v", err)
	}

	var parsed updateApplyOutput
	if err := json.Unmarshal(stdout.Bytes(), &parsed); err != nil {
		t.Fatalf("stdout is not valid JSON (%v):\n%s", err, stdout.String())
	}
	if len(parsed.Hooks) != 1 || parsed.Hooks[0].ID != "update:bun-install" || parsed.Hooks[0].Status != cmdhooks.StatusOK {
		t.Fatalf("unexpected hooks in JSON output: %+v", parsed.Hooks)
	}
	if !strings.Contains(stderr.String(), "not-json stdout from hook") {
		t.Errorf("expected hook stdout redirected to stderr in --json mode, got:\n%s", stderr.String())
	}
}

func TestUpdatePreHookLoadFailureWarnsAndContinues(t *testing.T) {
	resetUpdateCmdState(t)
	t.Setenv("STACKPANEL_NO_HOOKS", "")

	projectRoot := t.TempDir()
	writeTestFlake(t, projectRoot, cliTestLock)

	postRan := filepath.Join(projectRoot, "post-ran")
	postScript := writeUpdateHookScript(t, projectRoot, "post.sh", "#!/bin/sh\necho ok > "+strconv.Quote(postRan)+"\n")

	loadCall := 0
	loadCommandHooks = func(_ context.Context, _ cmdhooks.LoadOptions) ([]cmdhooks.Hook, error) {
		loadCall++
		if loadCall == 1 {
			return nil, os.ErrNotExist
		}
		return []cmdhooks.Hook{{
			ID:         "update:post",
			Command:    cmdhooks.CommandUpdate,
			Phase:      cmdhooks.PhasePost,
			Name:       "post",
			ScriptPath: postScript,
		}}, nil
	}

	updaterCalled := false
	newUpdater = func(stdout, stderr io.Writer) *update.Updater {
		return &update.Updater{
			Runner: &cliFakeRunner{
				onRun: func(dir, _ string, args ...string) error {
					updaterCalled = true
					if strings.Contains(strings.Join(args, " "), "flake update") {
						updated := strings.ReplaceAll(cliTestLock, "2222222222222222222222222222222222222222", "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa")
						return os.WriteFile(filepath.Join(dir, "flake.lock"), []byte(updated), 0o644)
					}
					return nil
				},
			},
			Checker: &update.Checker{CacheDir: t.TempDir()},
			Stdout:  stdout,
			Stderr:  stderr,
		}
	}

	var stdout, stderr bytes.Buffer
	rootCmd.SetOut(&stdout)
	rootCmd.SetErr(&stderr)
	rootCmd.SetArgs([]string{"update", "--flake-only", "--project-root", projectRoot})

	if err := rootCmd.Execute(); err != nil {
		t.Fatalf("expected update to continue after pre-hook load error, got: %v", err)
	}
	if !updaterCalled {
		t.Fatal("expected updater.Run to execute despite pre-hook discovery error")
	}
	if !strings.Contains(stderr.String(), "could not load pre-update hooks") {
		t.Errorf("expected warning on stderr, got:\n%s", stderr.String())
	}
	if _, err := os.Stat(postRan); err != nil {
		t.Errorf("expected post hook to run after update: %v", err)
	}
}

func TestUpdatePostHookFailureStillEmitsOutput(t *testing.T) {
	t.Run("json mode emits update result and failed hook", func(t *testing.T) {
		resetUpdateCmdState(t)
		t.Setenv("STACKPANEL_NO_HOOKS", "")

		projectRoot := t.TempDir()
		writeTestFlake(t, projectRoot, cliTestLock)

		failPost := writeUpdateHookScript(t, projectRoot, "fail-post.sh", "#!/bin/sh\necho 'hook boom' >&2\nexit 3\n")
		loadCommandHooks = func(_ context.Context, _ cmdhooks.LoadOptions) ([]cmdhooks.Hook, error) {
			return []cmdhooks.Hook{{
				ID:         "update:bun-install",
				Command:    cmdhooks.CommandUpdate,
				Phase:      cmdhooks.PhasePost,
				Name:       "bun-install",
				Module:     "bun",
				ScriptPath: failPost,
			}}, nil
		}
		newUpdater = func(stdout, stderr io.Writer) *update.Updater {
			return &update.Updater{
				Runner: &cliFakeRunner{
					onRun: func(dir, _ string, args ...string) error {
						if strings.Contains(strings.Join(args, " "), "flake update") {
							updated := strings.ReplaceAll(cliTestLock, "2222222222222222222222222222222222222222", "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa")
							return os.WriteFile(filepath.Join(dir, "flake.lock"), []byte(updated), 0o644)
						}
						return nil
					},
				},
				Checker: &update.Checker{CacheDir: t.TempDir()},
				Stdout:  stdout,
				Stderr:  stderr,
			}
		}

		var stdout, stderr bytes.Buffer
		rootCmd.SetOut(&stdout)
		rootCmd.SetErr(&stderr)
		rootCmd.SetArgs([]string{"update", "--flake-only", "--json", "--project-root", projectRoot})

		err := rootCmd.Execute()
		if err == nil || !strings.Contains(err.Error(), "bun-install") {
			t.Fatalf("expected post-hook failure error, got %v", err)
		}

		var parsed updateApplyOutput
		if jerr := json.Unmarshal(stdout.Bytes(), &parsed); jerr != nil {
			t.Fatalf("expected valid JSON output even on post-hook failure (%v):\n%s", jerr, stdout.String())
		}
		if !parsed.Flake.LockChanged {
			t.Errorf("expected flake.lockChanged=true in JSON output, got %+v", parsed.Flake)
		}
		if len(parsed.Hooks) != 1 || parsed.Hooks[0].Status != cmdhooks.StatusFailed || parsed.Hooks[0].ExitCode != 3 {
			t.Fatalf("expected failed post-hook entry in JSON output, got %+v", parsed.Hooks)
		}
	})

	t.Run("human mode prints update summary before returning post-hook error", func(t *testing.T) {
		resetUpdateCmdState(t)
		t.Setenv("STACKPANEL_NO_HOOKS", "")

		projectRoot := t.TempDir()
		writeTestFlake(t, projectRoot, cliTestLock)

		failPost := writeUpdateHookScript(t, projectRoot, "fail-post.sh", "#!/bin/sh\nexit 3\n")
		loadCommandHooks = func(_ context.Context, _ cmdhooks.LoadOptions) ([]cmdhooks.Hook, error) {
			return []cmdhooks.Hook{{
				ID:         "update:bun-install",
				Command:    cmdhooks.CommandUpdate,
				Phase:      cmdhooks.PhasePost,
				Name:       "bun-install",
				Module:     "bun",
				ScriptPath: failPost,
			}}, nil
		}
		newUpdater = func(stdout, stderr io.Writer) *update.Updater {
			return &update.Updater{
				Runner: &cliFakeRunner{
					onRun: func(dir, _ string, args ...string) error {
						if strings.Contains(strings.Join(args, " "), "flake update") {
							updated := strings.ReplaceAll(cliTestLock, "2222222222222222222222222222222222222222", "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa")
							return os.WriteFile(filepath.Join(dir, "flake.lock"), []byte(updated), 0o644)
						}
						return nil
					},
				},
				Checker: &update.Checker{CacheDir: t.TempDir()},
				Stdout:  stdout,
				Stderr:  stderr,
			}
		}

		var stdout, stderr bytes.Buffer
		rootCmd.SetOut(&stdout)
		rootCmd.SetErr(&stderr)
		rootCmd.SetArgs([]string{"update", "--flake-only", "--project-root", projectRoot})

		err := rootCmd.Execute()
		if err == nil || !strings.Contains(err.Error(), "bun-install") {
			t.Fatalf("expected post-hook failure error, got %v", err)
		}
		if !strings.Contains(stderr.String(), "Updated 1 flake input(s):") {
			t.Errorf("expected update summary on stderr even when post hook fails, got:\n%s", stderr.String())
		}
	})
}
