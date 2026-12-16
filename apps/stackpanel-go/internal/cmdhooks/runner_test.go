package cmdhooks

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/darkmatter/stackpanel/stackpanel-go/pkg/userconfig"
)

func writeExecutable(t *testing.T, path, body string) string {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestRunnerSortingAndPhaseFiltering(t *testing.T) {
	t.Setenv("STACKPANEL_NO_HOOKS", "")

	root := t.TempDir()
	logFile := filepath.Join(root, "order.log")
	mkScript := func(name string) string {
		return writeExecutable(
			t,
			filepath.Join(root, "scripts", name+".sh"),
			"#!/bin/sh\necho \"$STACKPANEL_HOOK_NAME\" >> "+strconv.Quote(logFile)+"\n",
		)
	}

	hooks := []Hook{
		{ID: "update:z-mod", Command: "update", Phase: PhasePost, Name: "z-mod", Module: "zeta", Priority: 100, ScriptPath: mkScript("z-mod")},
		{ID: "update:a-mod-b", Command: "update", Phase: PhasePost, Name: "b-name", Module: "alpha", Priority: 100, ScriptPath: mkScript("b-name")},
		{ID: "update:a-mod-a", Command: "update", Phase: PhasePost, Name: "a-name", Module: "alpha", Priority: 100, ScriptPath: mkScript("a-name")},
		{ID: "update:no-mod", Command: "update", Phase: PhasePost, Name: "root-hook", Module: "", Priority: 100, ScriptPath: mkScript("root-hook")},
		{ID: "update:early", Command: "update", Phase: PhasePost, Name: "early", Module: "zzz", Priority: 10, ScriptPath: mkScript("early")},
		{ID: "update:pre-only", Command: "update", Phase: PhasePre, Name: "pre-only", Module: "aaa", Priority: 1, ScriptPath: mkScript("pre-only")},
	}

	var stdout, stderr bytes.Buffer
	results, err := NewRunner().Run(context.Background(), RunOptions{
		ProjectRoot: root,
		Command:     CommandUpdate,
		Phase:       PhasePost,
		Hooks:       hooks,
		Stdout:      &stdout,
		Stderr:      &stderr,
	})
	if err != nil {
		t.Fatalf("Runner.Run failed: %v", err)
	}

	wantOrder := []string{"early", "root-hook", "a-name", "b-name", "z-mod"}
	if len(results) != len(wantOrder) {
		t.Fatalf("got %d results, want %d: %+v", len(results), len(wantOrder), results)
	}
	for i, want := range wantOrder {
		if results[i].Name != want || results[i].Status != StatusOK {
			t.Errorf("result[%d] = (%s, %s), want (%s, %s)", i, results[i].Name, results[i].Status, want, StatusOK)
		}
	}

	raw, err := os.ReadFile(logFile)
	if err != nil {
		t.Fatal(err)
	}
	gotOrder := strings.Split(strings.TrimSpace(string(raw)), "\n")
	if !slices.Equal(gotOrder, wantOrder) {
		t.Errorf("execution order = %v, want %v", gotOrder, wantOrder)
	}
}

func TestRunnerWhenFileExistsSkip(t *testing.T) {
	t.Setenv("STACKPANEL_NO_HOOKS", "")

	root := t.TempDir()
	subDir := filepath.Join(root, "apps", "web")
	if err := os.MkdirAll(subDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(subDir, "present.txt"), []byte("ok"), 0o644); err != nil {
		t.Fatal(err)
	}

	realizeCalls := 0
	marker := filepath.Join(root, "ran.txt")
	ranScript := writeExecutable(t, filepath.Join(root, "run.sh"), "#!/bin/sh\necho ran > "+strconv.Quote(marker)+"\n")

	runner := &Runner{
		Realizer: func(_ context.Context, drvPaths []string) error {
			realizeCalls++
			return nil
		},
	}

	var stderr bytes.Buffer
	results, err := runner.Run(context.Background(), RunOptions{
		ProjectRoot: root,
		Command:     CommandUpdate,
		Phase:       PhasePost,
		Verbose:     true,
		Stderr:      &stderr,
		Stdout:      &bytes.Buffer{},
		Hooks: []Hook{
			{
				ID:            "update:skipped",
				Command:       CommandUpdate,
				Phase:         PhasePost,
				Name:          "skipped",
				Module:        "bun",
				Priority:      10,
				WorkingDir:    "apps/web",
				When:          When{FileExists: []string{"present.txt", "package.json"}},
				ScriptPath:    filepath.Join(root, "missing-script"),
				ScriptDrvPath: "/nix/store/skipped.drv",
			},
			{
				ID:         "update:runs",
				Command:    CommandUpdate,
				Phase:      PhasePost,
				Name:       "runs",
				Module:     "bun",
				Priority:   20,
				WorkingDir: "apps/web",
				When:       When{FileExists: []string{"present.txt"}},
				ScriptPath: ranScript,
			},
		},
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if realizeCalls != 0 {
		t.Errorf("skipped hook must not trigger realization; calls = %d", realizeCalls)
	}
	if len(results) != 2 {
		t.Fatalf("expected 2 results, got %+v", results)
	}
	if results[0].Status != StatusSkipped || results[0].SkipReason != "missing package.json" {
		t.Errorf("results[0] = %+v, want skipped missing package.json", results[0])
	}
	if !strings.Contains(stderr.String(), "missing package.json") {
		t.Errorf("expected verbose skip message on stderr, got %q", stderr.String())
	}
	if results[1].Status != StatusOK {
		t.Errorf("results[1] = %+v, want ok", results[1])
	}
	if _, err := os.Stat(marker); err != nil {
		t.Errorf("expected runnable hook to execute: %v", err)
	}
}

func TestRunnerDryRunDoesNotRealizeOrExecute(t *testing.T) {
	t.Setenv("STACKPANEL_NO_HOOKS", "")

	root := t.TempDir()
	marker := filepath.Join(root, "should-not-exist")
	script := writeExecutable(t, filepath.Join(root, "hook.sh"), "#!/bin/sh\ntouch "+strconv.Quote(marker)+"\n")

	realizeCalls := 0
	runner := &Runner{
		Realizer: func(_ context.Context, _ []string) error {
			realizeCalls++
			return nil
		},
	}

	var stderr bytes.Buffer
	results, err := runner.Run(context.Background(), RunOptions{
		ProjectRoot: root,
		Command:     CommandDeploy,
		Phase:       PhasePre,
		DryRun:      true,
		Stdout:      &bytes.Buffer{},
		Stderr:      &stderr,
		Hooks: []Hook{
			{
				ID:            "deploy:check",
				Command:       CommandDeploy,
				Phase:         PhasePre,
				Name:          "check",
				Module:        "bun",
				Description:   "Run pre-deploy checks",
				ScriptPath:    script,
				ScriptDrvPath: "/nix/store/check.drv",
			},
			{
				ID:            "deploy:missing-script",
				Command:       CommandDeploy,
				Phase:         PhasePre,
				Name:          "unbuilt",
				ScriptPath:    filepath.Join(root, "not-built-yet"),
				ScriptDrvPath: "/nix/store/unbuilt.drv",
			},
		},
	})
	if err != nil {
		t.Fatalf("dry-run failed: %v", err)
	}
	if realizeCalls != 0 {
		t.Errorf("dry-run must not call Realizer, got %d calls", realizeCalls)
	}
	if _, err := os.Stat(marker); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("dry-run executed hook script: %v", err)
	}
	if len(results) != 2 || results[0].Status != StatusDryRun || results[1].Status != StatusDryRun {
		t.Fatalf("unexpected dry-run results: %+v", results)
	}
	if !strings.Contains(stderr.String(), "dry-run:") || !strings.Contains(stderr.String(), "Run pre-deploy checks") {
		t.Errorf("expected dry-run log on stderr, got %q", stderr.String())
	}
}

func TestRunnerNoHooksFlagAndEnvOptOut(t *testing.T) {
	root := t.TempDir()
	marker := filepath.Join(root, "ran")
	script := writeExecutable(t, filepath.Join(root, "hook.sh"), "#!/bin/sh\ntouch "+strconv.Quote(marker)+"\n")
	hooks := []Hook{{
		ID:         "update:test",
		Command:    CommandUpdate,
		Phase:      PhasePost,
		Name:       "test",
		ScriptPath: script,
	}}

	t.Run("NoHooks flag", func(t *testing.T) {
		t.Setenv("STACKPANEL_NO_HOOKS", "")
		res, err := NewRunner().Run(context.Background(), RunOptions{
			ProjectRoot: root,
			Command:     CommandUpdate,
			Phase:       PhasePost,
			Hooks:       hooks,
			NoHooks:     true,
			Stdout:      &bytes.Buffer{},
			Stderr:      &bytes.Buffer{},
		})
		if err != nil || len(res) != 0 {
			t.Fatalf("expected skipped hooks, got res=%+v err=%v", res, err)
		}
		if _, err := os.Stat(marker); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("hook ran despite NoHooks=true")
		}
	})

	for _, val := range []string{"1", "true", "TRUE"} {
		t.Run("STACKPANEL_NO_HOOKS="+val, func(t *testing.T) {
			t.Setenv("STACKPANEL_NO_HOOKS", val)
			res, err := NewRunner().Run(context.Background(), RunOptions{
				ProjectRoot: root,
				Command:     CommandUpdate,
				Phase:       PhasePost,
				Hooks:       hooks,
				Stdout:      &bytes.Buffer{},
				Stderr:      &bytes.Buffer{},
			})
			if err != nil || len(res) != 0 {
				t.Fatalf("expected skipped hooks for %q, got res=%+v err=%v", val, res, err)
			}
			if _, err := os.Stat(marker); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("hook ran despite STACKPANEL_NO_HOOKS=%s", val)
			}
		})
	}
}

func TestRunnerWorkingDirValidationAndExecution(t *testing.T) {
	t.Setenv("STACKPANEL_NO_HOOKS", "")

	root := t.TempDir()
	outside := t.TempDir()
	escapeLink := filepath.Join(root, "escape-link")
	if err := os.Symlink(outside, escapeLink); err != nil {
		t.Fatal(err)
	}
	script := writeExecutable(t, filepath.Join(root, "pwd.sh"), "#!/bin/sh\npwd\n")

	for _, badDir := range []string{"..", "../outside", "/etc", "apps/../../outside", "escape-link"} {
		t.Run("reject_"+badDir, func(t *testing.T) {
			_, err := NewRunner().Run(context.Background(), RunOptions{
				ProjectRoot: root,
				Command:     CommandUpdate,
				Phase:       PhasePost,
				Stdout:      &bytes.Buffer{},
				Stderr:      &bytes.Buffer{},
				Hooks: []Hook{{
					ID:         "update:bad",
					Command:    CommandUpdate,
					Phase:      PhasePost,
					Name:       "bad",
					WorkingDir: badDir,
					ScriptPath: script,
				}},
			})
			if err == nil {
				t.Fatalf("expected workingDir %q to be rejected", badDir)
			}
		})
	}

	subDir := filepath.Join(root, "apps", "web")
	if err := os.MkdirAll(subDir, 0o755); err != nil {
		t.Fatal(err)
	}
	var stdout bytes.Buffer
	_, err := NewRunner().Run(context.Background(), RunOptions{
		ProjectRoot: root,
		Command:     CommandUpdate,
		Phase:       PhasePost,
		Stdout:      &stdout,
		Stderr:      &bytes.Buffer{},
		Hooks: []Hook{{
			ID:         "update:good",
			Command:    CommandUpdate,
			Phase:      PhasePost,
			Name:       "good",
			WorkingDir: "apps/web",
			ScriptPath: script,
		}},
	})
	if err != nil {
		t.Fatalf("valid workingDir failed: %v", err)
	}
	gotReal, _ := filepath.EvalSymlinks(strings.TrimSpace(stdout.String()))
	wantReal, _ := filepath.EvalSymlinks(subDir)
	if gotReal != wantReal {
		t.Errorf("hook pwd = %q, want %q", gotReal, wantReal)
	}
}

func TestRunnerContinueOnError(t *testing.T) {
	t.Setenv("STACKPANEL_NO_HOOKS", "")

	root := t.TempDir()
	failScript := writeExecutable(t, filepath.Join(root, "fail.sh"), "#!/bin/sh\nexit 7\n")
	secondRan := filepath.Join(root, "second.txt")
	okScript := writeExecutable(t, filepath.Join(root, "ok.sh"), "#!/bin/sh\necho ok > "+strconv.Quote(secondRan)+"\n")

	t.Run("continueOnError=false stops immediately", func(t *testing.T) {
		results, err := NewRunner().Run(context.Background(), RunOptions{
			ProjectRoot: root,
			Command:     CommandUpdate,
			Phase:       PhasePost,
			Stdout:      &bytes.Buffer{},
			Stderr:      &bytes.Buffer{},
			Hooks: []Hook{
				{ID: "update:first", Command: CommandUpdate, Phase: PhasePost, Name: "first", Priority: 10, ContinueOnError: false, ScriptPath: failScript},
				{ID: "update:second", Command: CommandUpdate, Phase: PhasePost, Name: "second", Priority: 20, ScriptPath: okScript},
			},
		})
		if err == nil {
			t.Fatal("expected error when continueOnError is false")
		}
		if len(results) != 1 || results[0].Status != StatusFailed || results[0].ExitCode != 7 {
			t.Fatalf("unexpected results: %+v", results)
		}
		if _, statErr := os.Stat(secondRan); !errors.Is(statErr, os.ErrNotExist) {
			t.Fatalf("second hook should not have run after fatal first hook")
		}
	})

	t.Run("continueOnError=true warns and continues", func(t *testing.T) {
		var stderr bytes.Buffer
		results, err := NewRunner().Run(context.Background(), RunOptions{
			ProjectRoot: root,
			Command:     CommandUpdate,
			Phase:       PhasePost,
			Stdout:      &bytes.Buffer{},
			Stderr:      &stderr,
			Hooks: []Hook{
				{ID: "update:first", Command: CommandUpdate, Phase: PhasePost, Name: "first", Priority: 10, ContinueOnError: true, ScriptPath: failScript},
				{ID: "update:second", Command: CommandUpdate, Phase: PhasePost, Name: "second", Priority: 20, ScriptPath: okScript},
			},
		})
		if err != nil {
			t.Fatalf("expected nil error when continueOnError is true, got: %v", err)
		}
		if len(results) != 2 {
			t.Fatalf("expected 2 results, got %+v", results)
		}
		if results[0].Status != StatusFailed || results[0].ExitCode != 7 {
			t.Errorf("results[0] = %+v, want failed with exitCode 7", results[0])
		}
		if results[1].Status != StatusOK {
			t.Errorf("results[1] = %+v, want ok", results[1])
		}
		if !strings.Contains(stderr.String(), "continuing") {
			t.Errorf("expected continue warning on stderr, got %q", stderr.String())
		}
		if _, statErr := os.Stat(secondRan); statErr != nil {
			t.Errorf("second hook did not run: %v", statErr)
		}
	})
}

func TestRunnerTimeoutKillsChildProcessGroup(t *testing.T) {
	t.Setenv("STACKPANEL_NO_HOOKS", "")

	root := t.TempDir()
	pidFile := filepath.Join(root, "grandchild.pid")
	// Both the hook shell and its background grandchild trap SIGTERM so the test
	// proves process-group SIGKILL cleans up the whole tree without orphans.
	script := writeExecutable(t, filepath.Join(root, "hang.sh"), `#!/bin/sh
trap '' TERM
(trap '' TERM; exec sleep 60) &
echo $! > "$GRANDCHILD_PID_FILE"
wait
`)

	start := time.Now()
	results, err := NewRunner().Run(context.Background(), RunOptions{
		ProjectRoot: root,
		Command:     CommandUpdate,
		Phase:       PhasePost,
		Stdout:      &bytes.Buffer{},
		Stderr:      &bytes.Buffer{},
		Env:         []string{"GRANDCHILD_PID_FILE=" + pidFile},
		Hooks: []Hook{{
			ID:         "update:hang",
			Command:    CommandUpdate,
			Phase:      PhasePost,
			Name:       "hang",
			Timeout:    1,
			ScriptPath: script,
		}},
	})
	elapsed := time.Since(start)

	if err == nil || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expected timeout error wrapping DeadlineExceeded, got %v", err)
	}
	if elapsed > 10*time.Second {
		t.Fatalf("timeout took too long (%s); process group may not have been killed", elapsed)
	}
	if len(results) != 1 || results[0].Status != StatusFailed || !strings.Contains(results[0].Error, "timed out") {
		t.Fatalf("unexpected timeout result: %+v", results)
	}

	rawPID, readErr := os.ReadFile(pidFile)
	if readErr != nil {
		t.Fatalf("expected grandchild pid file to be written: %v", readErr)
	}
	childPID, parseErr := strconv.Atoi(strings.TrimSpace(string(rawPID)))
	if parseErr != nil || childPID <= 0 {
		t.Fatalf("invalid grandchild pid %q: %v", string(rawPID), parseErr)
	}

	// Verify the grandchild process is dead (reaping can take a few milliseconds).
	dead := false
	deadline := time.Now().Add(500 * time.Millisecond)
	for time.Now().Before(deadline) {
		if killErr := syscall.Kill(childPID, 0); errors.Is(killErr, syscall.ESRCH) {
			dead = true
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if !dead {
		_ = syscall.Kill(childPID, syscall.SIGKILL)
		t.Fatalf("grandchild pid %d survived hook timeout", childPID)
	}
}

func TestRunnerBatchRealizerAndEnvInjection(t *testing.T) {
	t.Setenv("STACKPANEL_NO_HOOKS", "")
	t.Setenv("STACKPANEL_ROOT", "/stale/other/project")

	root := t.TempDir()
	existingScript := writeExecutable(t, filepath.Join(root, "existing.sh"), "#!/bin/sh\necho existing\n")
	missing1 := filepath.Join(root, "realized", "one.sh")
	missing2 := filepath.Join(root, "realized", "two.sh")

	var gotCalls int
	var gotDrvs []string
	runner := &Runner{
		Realizer: func(_ context.Context, drvPaths []string) error {
			gotCalls++
			gotDrvs = append([]string(nil), drvPaths...)
			writeExecutable(t, missing1, "#!/bin/sh\nprintf '%s|%s|%s|%s|%s|%s|%s|%s\\n' \"$STACKPANEL_ROOT\" \"$STACKPANEL_HOOK_COMMAND\" \"$STACKPANEL_HOOK_PHASE\" \"$STACKPANEL_HOOK_NAME\" \"$STACKPANEL_HOOK_MODULE\" \"$STACKPANEL_IN_HOOK\" \"$STACKPANEL_ACTION\" \"$CUSTOM_VAR\"\n")
			writeExecutable(t, missing2, "#!/bin/sh\necho two\n")
			return nil
		},
	}

	var stdout, stderr bytes.Buffer
	results, err := runner.Run(context.Background(), RunOptions{
		ProjectRoot: root,
		Command:     CommandUpdate,
		Phase:       PhasePost,
		Env:         []string{"CUSTOM_VAR=hello"},
		Stdout:      &stdout,
		Stderr:      &stderr,
		Hooks: []Hook{
			{
				ID:            "update:existing",
				Command:       CommandUpdate,
				Phase:         PhasePost,
				Name:          "existing",
				Priority:      10,
				ScriptPath:    existingScript,
				ScriptDrvPath: "/nix/store/existing.drv",
			},
			{
				ID:            "update:one",
				Command:       CommandUpdate,
				Phase:         PhasePost,
				Name:          "one",
				Module:        "bun",
				Priority:      20,
				ScriptPath:    missing1,
				ScriptDrvPath: "/nix/store/one.drv",
			},
			{
				ID:            "update:two",
				Command:       CommandUpdate,
				Phase:         PhasePost,
				Name:          "two",
				Module:        "bun",
				Priority:      30,
				ScriptPath:    missing2,
				ScriptDrvPath: "/nix/store/two.drv",
			},
			{
				ID:            "update:skipped",
				Command:       CommandUpdate,
				Phase:         PhasePost,
				Name:          "skipped",
				Priority:      40,
				When:          When{FileExists: []string{"nope.txt"}},
				ScriptPath:    filepath.Join(root, "never.sh"),
				ScriptDrvPath: "/nix/store/never.drv",
			},
		},
	})
	if err != nil {
		t.Fatalf("Runner.Run failed: %v", err)
	}
	if gotCalls != 1 {
		t.Fatalf("expected Realizer to be called once as a batch, got %d", gotCalls)
	}
	wantDrvs := []string{"/nix/store/one.drv", "/nix/store/two.drv"}
	if !slices.Equal(gotDrvs, wantDrvs) {
		t.Errorf("realized drvs = %v, want %v", gotDrvs, wantDrvs)
	}
	if len(results) != 4 || results[0].Status != StatusOK || results[1].Status != StatusOK || results[2].Status != StatusOK || results[3].Status != StatusSkipped {
		t.Fatalf("unexpected results: %+v", results)
	}

	absRoot, _ := filepath.Abs(root)
	wantLine := absRoot + "|update|post|one|bun|1|1|hello"
	if !strings.Contains(stdout.String(), wantLine) {
		t.Errorf("stdout missing expected env line %q; got:\n%s", wantLine, stdout.String())
	}
}

func TestRunnerRejectsRelativeScriptPath(t *testing.T) {
	t.Setenv("STACKPANEL_NO_HOOKS", "")

	root := t.TempDir()
	_, err := NewRunner().Run(context.Background(), RunOptions{
		ProjectRoot: root,
		Command:     CommandUpdate,
		Phase:       PhasePost,
		Stdout:      &bytes.Buffer{},
		Stderr:      &bytes.Buffer{},
		Hooks: []Hook{{
			ID:         "update:rel",
			Command:    CommandUpdate,
			Phase:      PhasePost,
			Name:       "rel",
			ScriptPath: "relative/script.sh",
		}},
	})
	if err == nil || !strings.Contains(err.Error(), "absolute path") {
		t.Fatalf("expected absolute path validation error, got %v", err)
	}
}

func TestLoadCachedAndFallbackBehavior(t *testing.T) {
	prevEval := evalHooksFunc
	t.Cleanup(func() { evalHooksFunc = prevEval })

	evalCalls := 0
	evalHooksFunc = func(_ context.Context, _, _ string) ([]Hook, error) {
		evalCalls++
		return nil, errors.New("unexpected nix eval")
	}

	t.Run("empty project root returns nil", func(t *testing.T) {
		hooks, err := Load(context.Background(), LoadOptions{ProjectRoot: "", Command: CommandUpdate})
		if err != nil || len(hooks) != 0 {
			t.Fatalf("got (%+v, %v), want (nil, nil)", hooks, err)
		}
	})

	t.Run("invalid command rejected", func(t *testing.T) {
		_, err := Load(context.Background(), LoadOptions{ProjectRoot: t.TempDir(), Command: "bad;cmd"})
		if err == nil {
			t.Fatal("expected unsupported command error")
		}
	})

	t.Run("STACKPANEL_CONFIG_JSON used when STACKPANEL_ROOT matches via symlink", func(t *testing.T) {
		realRoot := t.TempDir()
		symlinkParent := t.TempDir()
		linkRoot := filepath.Join(symlinkParent, "linked-project")
		if err := os.Symlink(realRoot, linkRoot); err != nil {
			t.Fatal(err)
		}

		cfgPath := filepath.Join(t.TempDir(), "stackpanel-config.json")
		if err := os.WriteFile(cfgPath, []byte(`{
			"hooks": [
				{"id":"update:bun-install","command":"update","phase":"post","name":"bun-install","module":"bun","priority":100,"timeout":300,"continueOnError":false,"workingDir":null,"when":{"fileExists":["package.json"]},"scriptPath":"/nix/store/x/bin/hook","scriptDrvPath":"/nix/store/x.drv"},
				{"id":"deploy:smoke","command":"deploy","phase":"post","name":"smoke","module":"deploy","priority":100,"timeout":60,"continueOnError":false,"workingDir":null,"when":{"fileExists":[]},"scriptPath":"/nix/store/y/bin/hook","scriptDrvPath":"/nix/store/y.drv"}
			]
		}`), 0o644); err != nil {
			t.Fatal(err)
		}

		t.Setenv("STACKPANEL_CONFIG_JSON", cfgPath)
		t.Setenv("STACKPANEL_ROOT", linkRoot)

		hooks, err := Load(context.Background(), LoadOptions{
			ProjectRoot: realRoot,
			Command:     CommandUpdate,
		})
		if err != nil {
			t.Fatalf("Load failed: %v", err)
		}
		if len(hooks) != 1 || hooks[0].ID != "update:bun-install" || !slices.Equal(hooks[0].When.FileExists, []string{"package.json"}) {
			t.Fatalf("unexpected hooks: %+v", hooks)
		}
		if evalCalls != 0 {
			t.Errorf("expected fast cached path without eval, got %d eval calls", evalCalls)
		}
	})

	t.Run("ignores STACKPANEL_CONFIG_JSON from another project and falls back to profile json", func(t *testing.T) {
		otherRoot := t.TempDir()
		otherCfg := filepath.Join(t.TempDir(), "other.json")
		if err := os.WriteFile(otherCfg, []byte(`{"hooks":[{"id":"update:wrong","command":"update","phase":"post","name":"wrong"}]}`), 0o644); err != nil {
			t.Fatal(err)
		}
		t.Setenv("STACKPANEL_CONFIG_JSON", otherCfg)
		t.Setenv("STACKPANEL_ROOT", otherRoot)

		projectRoot := t.TempDir()
		profilePath := filepath.Join(projectRoot, ".stack", "profile", "stackpanel.json")
		if err := os.MkdirAll(filepath.Dir(profilePath), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(profilePath, []byte(`{"hooks":[{"id":"update:from-profile","command":"update","phase":"post","name":"from-profile"}]}`), 0o644); err != nil {
			t.Fatal(err)
		}

		hooks, err := Load(context.Background(), LoadOptions{
			ProjectRoot: projectRoot,
			Command:     CommandUpdate,
		})
		if err != nil {
			t.Fatalf("Load failed: %v", err)
		}
		if len(hooks) != 1 || hooks[0].Name != "from-profile" {
			t.Fatalf("expected profile hook, got %+v", hooks)
		}
	})

	t.Run("falls back to legacy state stackpanel.json", func(t *testing.T) {
		t.Setenv("STACKPANEL_CONFIG_JSON", "")
		t.Setenv("STACKPANEL_ROOT", "")

		projectRoot := t.TempDir()
		statePath := filepath.Join(projectRoot, ".stack", "state", "stackpanel.json")
		if err := os.MkdirAll(filepath.Dir(statePath), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(statePath, []byte(`{"hooks":[{"id":"setup:legacy","command":"setup","phase":"pre","name":"legacy"}]}`), 0o644); err != nil {
			t.Fatal(err)
		}

		hooks, err := Load(context.Background(), LoadOptions{
			ProjectRoot: projectRoot,
			Command:     CommandSetup,
		})
		if err != nil {
			t.Fatalf("Load failed: %v", err)
		}
		if len(hooks) != 1 || hooks[0].Name != "legacy" {
			t.Fatalf("expected legacy state hook, got %+v", hooks)
		}
	})

	t.Run("non-stackpanel directory returns nil without eval", func(t *testing.T) {
		t.Setenv("STACKPANEL_CONFIG_JSON", "")
		t.Setenv("STACKPANEL_ROOT", "")

		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, "flake.nix"), []byte("{}"), 0o644); err != nil {
			t.Fatal(err)
		}
		hooks, err := Load(context.Background(), LoadOptions{
			ProjectRoot:      dir,
			Command:          CommandUpdate,
			RefreshFromFlake: true,
		})
		if err != nil || len(hooks) != 0 {
			t.Fatalf("got (%+v, %v), want (nil, nil)", hooks, err)
		}
		if evalCalls != 0 {
			t.Errorf("expected zero eval calls for non-stackpanel dir, got %d", evalCalls)
		}
	})

	t.Run("RefreshFromFlake warns and falls back to cached hooks on eval error", func(t *testing.T) {
		t.Setenv("STACKPANEL_CONFIG_JSON", "")
		t.Setenv("STACKPANEL_ROOT", "")

		projectRoot := t.TempDir()
		if err := os.WriteFile(filepath.Join(projectRoot, "flake.nix"), []byte("{}"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Join(projectRoot, ".stack", "profile"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(projectRoot, ".stack", "config.nix"), []byte("{}"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(
			filepath.Join(projectRoot, ".stack", "profile", "stackpanel.json"),
			[]byte(`{"hooks":[{"id":"update:cached","command":"update","phase":"post","name":"cached"}]}`),
			0o644,
		); err != nil {
			t.Fatal(err)
		}

		evalHooksFunc = func(_ context.Context, _, _ string) ([]Hook, error) {
			return nil, errors.New("nix eval offline\nsecond line")
		}

		var warnBuf bytes.Buffer
		hooks, err := Load(context.Background(), LoadOptions{
			ProjectRoot:      projectRoot,
			Command:          CommandUpdate,
			RefreshFromFlake: true,
			WarningWriter:    &warnBuf,
		})
		if err != nil {
			t.Fatalf("expected fallback to cached hooks, got error: %v", err)
		}
		if len(hooks) != 1 || hooks[0].Name != "cached" {
			t.Fatalf("expected cached hook fallback, got %+v", hooks)
		}
		if !strings.Contains(warnBuf.String(), "nix eval offline") || strings.Contains(warnBuf.String(), "second line") {
			t.Errorf("expected concise single-line warning, got %q", warnBuf.String())
		}
	})

	t.Run("linked modules bypass cached hooks and evaluate flake", func(t *testing.T) {
		t.Setenv("STACKPANEL_CONFIG_JSON", "")
		t.Setenv("STACKPANEL_ROOT", "")

		projectRoot := t.TempDir()
		if err := os.WriteFile(filepath.Join(projectRoot, "flake.nix"), []byte("{}"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Join(projectRoot, ".stack", "profile"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(projectRoot, ".stack", "config.nix"), []byte("{}"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(
			filepath.Join(projectRoot, ".stack", "profile", "stackpanel.json"),
			[]byte(`{"hooks":[{"id":"update:stale-cached","command":"update","phase":"post","name":"stale-cached"}]}`),
			0o644,
		); err != nil {
			t.Fatal(err)
		}

		moduleDir := t.TempDir()
		if err := os.WriteFile(filepath.Join(moduleDir, "flake.nix"), []byte("{}"), 0o644); err != nil {
			t.Fatal(err)
		}
		userCfg := filepath.Join(t.TempDir(), "config.yaml")
		t.Setenv("STACKPANEL_USER_CONFIG", userCfg)
		ucm, err := userconfig.NewManager()
		if err != nil {
			t.Fatal(err)
		}
		if err := ucm.SetLinkedModule(projectRoot, "localmod", userconfig.LinkedModule{Path: moduleDir}); err != nil {
			t.Fatal(err)
		}

		linkedEvalCalls := 0
		evalHooksFunc = func(_ context.Context, _, command string) ([]Hook, error) {
			linkedEvalCalls++
			return []Hook{{ID: command + ":live-linked", Command: command, Phase: PhasePost, Name: "live-linked"}}, nil
		}

		hooks, err := Load(context.Background(), LoadOptions{
			ProjectRoot:      projectRoot,
			Command:          CommandUpdate,
			RefreshFromFlake: false,
		})
		if err != nil {
			t.Fatalf("Load with linked module failed: %v", err)
		}
		if linkedEvalCalls != 1 {
			t.Fatalf("expected 1 targeted flake eval with linked module, got %d", linkedEvalCalls)
		}
		if len(hooks) != 1 || hooks[0].Name != "live-linked" {
			t.Fatalf("expected live linked hook, got %+v", hooks)
		}
	})

	t.Run("cached json without hooks key misses cache and falls through to flake eval", func(t *testing.T) {
		t.Setenv("STACKPANEL_CONFIG_JSON", "")
		t.Setenv("STACKPANEL_ROOT", "")
		t.Setenv("STACKPANEL_USER_CONFIG", filepath.Join(t.TempDir(), "empty.yaml"))

		projectRoot := t.TempDir()
		if err := os.WriteFile(filepath.Join(projectRoot, "flake.nix"), []byte("{}"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Join(projectRoot, ".stack", "profile"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(projectRoot, ".stack", "config.nix"), []byte("{}"), 0o644); err != nil {
			t.Fatal(err)
		}
		// Legacy stateData written by core/state.nix has no "hooks" key.
		profilePath := filepath.Join(projectRoot, ".stack", "profile", "stackpanel.json")
		if err := os.WriteFile(profilePath, []byte(`{"version":1,"projectName":"legacy"}`), 0o644); err != nil {
			t.Fatal(err)
		}

		fallbackEvalCalls := 0
		evalHooksFunc = func(_ context.Context, _, command string) ([]Hook, error) {
			fallbackEvalCalls++
			return []Hook{{ID: command + ":from-flake", Command: command, Phase: PhasePost, Name: "from-flake"}}, nil
		}

		hooks, err := Load(context.Background(), LoadOptions{
			ProjectRoot:      projectRoot,
			Command:          CommandUpdate,
			RefreshFromFlake: false,
		})
		if err != nil {
			t.Fatalf("Load failed: %v", err)
		}
		if fallbackEvalCalls != 1 {
			t.Fatalf("expected 1 flake eval when cached json omits hooks key, got %d", fallbackEvalCalls)
		}
		if len(hooks) != 1 || hooks[0].Name != "from-flake" {
			t.Fatalf("expected hook from flake eval, got %+v", hooks)
		}

		// Explicit "hooks": [] IS a cache hit and must not invoke flake eval.
		if err := os.WriteFile(profilePath, []byte(`{"version":1,"hooks":[]}`), 0o644); err != nil {
			t.Fatal(err)
		}
		hooks, err = Load(context.Background(), LoadOptions{
			ProjectRoot:      projectRoot,
			Command:          CommandUpdate,
			RefreshFromFlake: false,
		})
		if err != nil {
			t.Fatalf("Load with empty hooks array failed: %v", err)
		}
		if fallbackEvalCalls != 1 {
			t.Fatalf("expected explicit empty hooks array to be a cache hit, got %d eval calls", fallbackEvalCalls)
		}
		if len(hooks) != 0 {
			t.Fatalf("expected empty hooks slice, got %+v", hooks)
		}
	})
}
