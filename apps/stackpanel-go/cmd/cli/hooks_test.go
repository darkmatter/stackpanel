package cmd

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/darkmatter/stackpanel/stackpanel-go/internal/cmdhooks"
	"github.com/darkmatter/stackpanel/stackpanel-go/internal/codegen"
)

func resetCommandHooksTestState(t *testing.T) {
	t.Helper()
	prevLoadHooks := loadCommandHooks
	prevHookRunner := newHookRunner
	prevCodegenBuild := buildCodegenModulesFunc
	prevCodegenRoot := codegenProjectRoot
	prevCodegenForce := codegenForce
	prevCodegenNoHooks := codegenNoHooks
	prevLoadDeploy := loadDeployConfigFunc
	prevSetupOpts := setupOpts

	t.Cleanup(func() {
		loadCommandHooks = prevLoadHooks
		newHookRunner = prevHookRunner
		buildCodegenModulesFunc = prevCodegenBuild
		codegenProjectRoot = prevCodegenRoot
		codegenForce = prevCodegenForce
		codegenNoHooks = prevCodegenNoHooks
		loadDeployConfigFunc = prevLoadDeploy
		setupOpts = prevSetupOpts
		_ = deployCmd.Flags().Set("dry-run", "false")
		_ = deployCmd.Flags().Set("no-hooks", "false")
		_ = deployCmd.Flags().Parse([]string{"--"})
		_ = codegenBuildCmd.Flags().Parse([]string{"--"})
		rootCmd.SetArgs(nil)
		rootCmd.SetOut(nil)
		rootCmd.SetErr(nil)
	})

	codegenProjectRoot = ""
	codegenForce = false
	codegenNoHooks = false
	setupOpts = setupFlags{}
	_ = deployCmd.Flags().Set("dry-run", "false")
	_ = deployCmd.Flags().Set("no-hooks", "false")
	_ = deployCmd.Flags().Parse([]string{"--"})
	_ = codegenBuildCmd.Flags().Parse([]string{"--"})
}

func writeCLIHookScript(t *testing.T, dir, name, body string) string {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}

func setupMinimalDevshellDir(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, ".stack", "profile", "stackpanel.json")
	if err := os.MkdirAll(filepath.Dir(cfgPath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(cfgPath, []byte(`{"version":1,"projectName":"test"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("STACKPANEL_ROOT", dir)
	t.Setenv("STACKPANEL_CONFIG_JSON", cfgPath)
	t.Setenv("STACKPANEL_STATE_DIR", filepath.Dir(cfgPath))
	t.Chdir(dir)
	return dir
}

func TestSetupDryRunAndHookExecution(t *testing.T) {
	t.Run("dry-run previews setup hooks without executing them", func(t *testing.T) {
		resetCommandHooksTestState(t)
		t.Setenv("STACKPANEL_NO_HOOKS", "")
		dir := setupMinimalDevshellDir(t)

		marker := filepath.Join(dir, "ran")
		script := writeCLIHookScript(t, dir, "setup.sh", "#!/bin/sh\ntouch "+strconv.Quote(marker)+"\n")

		loadCommandHooks = func(_ context.Context, opts cmdhooks.LoadOptions) ([]cmdhooks.Hook, error) {
			if opts.Command != cmdhooks.CommandSetup || opts.RefreshFromFlake {
				t.Errorf("unexpected setup load opts: %+v", opts)
			}
			return []cmdhooks.Hook{
				{ID: "setup:pre", Command: cmdhooks.CommandSetup, Phase: cmdhooks.PhasePre, Name: "pre-check", Module: "bun", Description: "Pre-setup check", ScriptPath: script},
				{ID: "setup:post", Command: cmdhooks.CommandSetup, Phase: cmdhooks.PhasePost, Name: "bootstrap", Module: "bun", Description: "Bootstrap deps", ScriptPath: script},
			}, nil
		}

		var stderr bytes.Buffer
		setupCmd.SetOut(&bytes.Buffer{})
		setupCmd.SetErr(&stderr)
		setupCmd.SetContext(context.Background())

		err := runSetupWith(setupCmd, setupFlags{
			dryRun: true,
			only:   []string{"checks"},
		})
		if err != nil {
			t.Fatalf("runSetupWith --dry-run failed: %v", err)
		}
		if _, statErr := os.Stat(marker); !errors.Is(statErr, os.ErrNotExist) {
			t.Fatalf("dry-run executed setup hook script")
		}
		got := stderr.String()
		if !strings.Contains(got, "dry-run: pre-setup hook pre-check") || !strings.Contains(got, "dry-run: post-setup hook bootstrap") {
			t.Errorf("expected dry-run hook preview on stderr, got:\n%s", got)
		}
	})

	t.Run("executes pre and post setup hooks even when reconcilers have no changes", func(t *testing.T) {
		resetCommandHooksTestState(t)
		t.Setenv("STACKPANEL_NO_HOOKS", "")
		dir := setupMinimalDevshellDir(t)

		logFile := filepath.Join(dir, "setup.log")
		preScript := writeCLIHookScript(t, dir, "pre.sh", "#!/bin/sh\necho pre >> "+strconv.Quote(logFile)+"\n")
		postScript := writeCLIHookScript(t, dir, "post.sh", "#!/bin/sh\necho post >> "+strconv.Quote(logFile)+"\n")

		loadCommandHooks = func(_ context.Context, _ cmdhooks.LoadOptions) ([]cmdhooks.Hook, error) {
			return []cmdhooks.Hook{
				{ID: "setup:pre", Command: cmdhooks.CommandSetup, Phase: cmdhooks.PhasePre, Name: "pre", ScriptPath: preScript},
				{ID: "setup:post", Command: cmdhooks.CommandSetup, Phase: cmdhooks.PhasePost, Name: "post", ScriptPath: postScript},
			}, nil
		}

		var stderr bytes.Buffer
		setupCmd.SetOut(&bytes.Buffer{})
		setupCmd.SetErr(&stderr)
		setupCmd.SetContext(context.Background())

		err := runSetupWith(setupCmd, setupFlags{
			yes:  true,
			only: []string{"checks"},
		})
		if err != nil {
			t.Fatalf("runSetupWith failed: %v", err)
		}
		raw, err := os.ReadFile(logFile)
		if err != nil {
			t.Fatalf("expected setup hooks to run: %v", err)
		}
		got := strings.Split(strings.TrimSpace(string(raw)), "\n")
		if !slices.Equal(got, []string{"pre", "post"}) {
			t.Errorf("setup hook order = %v, want [pre post]", got)
		}
		if !strings.Contains(stderr.String(), "Setup hooks to run (2):") {
			t.Errorf("expected setup hooks summary before apply, got:\n%s", stderr.String())
		}
	})

	t.Run("no-hooks and json mode skip setup hooks", func(t *testing.T) {
		for _, tc := range []struct {
			name  string
			flags setupFlags
		}{
			{"no-hooks", setupFlags{yes: true, noHooks: true, only: []string{"checks"}}},
			{"json", setupFlags{json: true, only: []string{"checks"}}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				resetCommandHooksTestState(t)
				t.Setenv("STACKPANEL_NO_HOOKS", "")
				setupMinimalDevshellDir(t)

				called := false
				loadCommandHooks = func(_ context.Context, _ cmdhooks.LoadOptions) ([]cmdhooks.Hook, error) {
					called = true
					return nil, nil
				}

				setupCmd.SetOut(&bytes.Buffer{})
				setupCmd.SetErr(&bytes.Buffer{})
				setupCmd.SetContext(context.Background())

				if err := runSetupWith(setupCmd, tc.flags); err != nil {
					t.Fatalf("runSetupWith (%s) failed: %v", tc.name, err)
				}
				if called {
					t.Errorf("%s must not load setup hooks", tc.name)
				}
			})
		}
	})
}

func TestCodegenBuildHooks(t *testing.T) {
	t.Run("runs pre and post hooks around buildCodegenModules with env vars", func(t *testing.T) {
		resetCommandHooksTestState(t)
		t.Setenv("STACKPANEL_NO_HOOKS", "")

		projectRoot := t.TempDir()
		logFile := filepath.Join(projectRoot, "codegen.log")
		preScript := writeCLIHookScript(
			t,
			projectRoot,
			"pre.sh",
			"#!/bin/sh\necho \"pre:$STACKPANEL_CODEGEN_MODULES:$STACKPANEL_CODEGEN_FORCE\" >> "+strconv.Quote(logFile)+"\n",
		)
		postScript := writeCLIHookScript(
			t,
			projectRoot,
			"post.sh",
			"#!/bin/sh\necho \"post:$STACKPANEL_CODEGEN_MODULES:$STACKPANEL_CODEGEN_FORCE\" >> "+strconv.Quote(logFile)+"\n",
		)

		loadCommandHooks = func(_ context.Context, opts cmdhooks.LoadOptions) ([]cmdhooks.Hook, error) {
			if opts.Command != cmdhooks.CommandCodegen || opts.RefreshFromFlake {
				t.Errorf("unexpected codegen load opts: %+v", opts)
			}
			return []cmdhooks.Hook{
				{ID: "codegen:pre", Command: cmdhooks.CommandCodegen, Phase: cmdhooks.PhasePre, Name: "pre", ScriptPath: preScript},
				{ID: "codegen:post", Command: cmdhooks.CommandCodegen, Phase: cmdhooks.PhasePost, Name: "post", ScriptPath: postScript},
			}, nil
		}
		buildCodegenModulesFunc = func(_ context.Context, root string, moduleNames []string, force, _ bool) (*codegen.BuildSummary, error) {
			f, err := os.OpenFile(logFile, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
			if err != nil {
				return nil, err
			}
			_, _ = f.WriteString("build:" + strings.Join(moduleNames, ",") + "\n")
			_ = f.Close()
			return &codegen.BuildSummary{ProjectRoot: root}, nil
		}

		var stdout, stderr bytes.Buffer
		rootCmd.SetOut(&stdout)
		rootCmd.SetErr(&stderr)
		rootCmd.SetArgs([]string{"codegen", "build", "manifest", "env", "--force", "--project-root", projectRoot})

		if err := rootCmd.Execute(); err != nil {
			t.Fatalf("stack codegen build failed: %v", err)
		}

		raw, err := os.ReadFile(logFile)
		if err != nil {
			t.Fatal(err)
		}
		got := strings.Split(strings.TrimSpace(string(raw)), "\n")
		want := []string{"pre:manifest,env:1", "build:manifest,env", "post:manifest,env:1"}
		if !slices.Equal(got, want) {
			t.Errorf("codegen event order = %v, want %v", got, want)
		}
	})

	t.Run("no-hooks skips codegen hooks and export-files-entries has no --no-hooks flag", func(t *testing.T) {
		resetCommandHooksTestState(t)
		t.Setenv("STACKPANEL_NO_HOOKS", "")

		if codegenExportFilesEntriesCmd.Flags().Lookup("no-hooks") != nil {
			t.Fatal("codegen export-files-entries must not define --no-hooks")
		}

		projectRoot := t.TempDir()
		hooksLoaded := false
		loadCommandHooks = func(_ context.Context, _ cmdhooks.LoadOptions) ([]cmdhooks.Hook, error) {
			hooksLoaded = true
			return nil, nil
		}
		buildCalled := false
		buildCodegenModulesFunc = func(_ context.Context, root string, _ []string, _, _ bool) (*codegen.BuildSummary, error) {
			buildCalled = true
			return &codegen.BuildSummary{ProjectRoot: root}, nil
		}

		rootCmd.SetOut(&bytes.Buffer{})
		rootCmd.SetErr(&bytes.Buffer{})
		rootCmd.SetArgs([]string{"codegen", "build", "--no-hooks", "--project-root", projectRoot})

		if err := rootCmd.Execute(); err != nil {
			t.Fatalf("stack codegen build --no-hooks failed: %v", err)
		}
		if hooksLoaded {
			t.Error("--no-hooks must skip loading codegen hooks")
		}
		if !buildCalled {
			t.Error("expected buildCodegenModules to run")
		}
	})

	t.Run("hook load failure warns and still runs buildCodegenModules", func(t *testing.T) {
		resetCommandHooksTestState(t)
		t.Setenv("STACKPANEL_NO_HOOKS", "")

		projectRoot := t.TempDir()
		loadCommandHooks = func(_ context.Context, _ cmdhooks.LoadOptions) ([]cmdhooks.Hook, error) {
			return nil, errors.New("nix not in PATH")
		}
		buildCalled := false
		buildCodegenModulesFunc = func(_ context.Context, root string, _ []string, _, _ bool) (*codegen.BuildSummary, error) {
			buildCalled = true
			return &codegen.BuildSummary{ProjectRoot: root}, nil
		}

		var stderr bytes.Buffer
		rootCmd.SetOut(&bytes.Buffer{})
		rootCmd.SetErr(&stderr)
		rootCmd.SetArgs([]string{"codegen", "build", "--project-root", projectRoot})

		if err := rootCmd.Execute(); err != nil {
			t.Fatalf("stack codegen build should continue on hook load failure, got: %v", err)
		}
		if !buildCalled {
			t.Fatal("expected buildCodegenModules to execute despite hook load failure")
		}
		if !strings.Contains(stderr.String(), "could not load codegen hooks") {
			t.Errorf("expected hook load warning on stderr, got:\n%s", stderr.String())
		}
	})
}

func TestDeployHooks(t *testing.T) {
	makeDeployCfg := func(t *testing.T, root, logFile string, preFail bool) *DeployStackpanelConfig {
		t.Helper()
		backendScript := writeCLIHookScript(
			t,
			root,
			"backend.sh",
			"#!/bin/sh\necho \"backend:$1:$2\" >> "+strconv.Quote(logFile)+"\n",
		)
		preBody := "#!/bin/sh\necho \"pre:$STACKPANEL_DEPLOY_APP:$STACKPANEL_DEPLOY_ENV:$STACKPANEL_DEPLOY_BACKEND\" >> " + strconv.Quote(logFile) + "\n"
		if preFail {
			preBody += "exit 4\n"
		}
		preScript := writeCLIHookScript(t, root, "pre-deploy.sh", preBody)
		postScript := writeCLIHookScript(
			t,
			root,
			"post-deploy.sh",
			"#!/bin/sh\n[ -f .stack/state/deployments.json ] && recorded=yes || recorded=no\necho \"post:$STACKPANEL_DEPLOY_APP:$STACKPANEL_DEPLOY_ENV:$STACKPANEL_DEPLOY_BACKEND:$recorded\" >> "+strconv.Quote(logFile)+"\n",
		)

		return &DeployStackpanelConfig{
			projectRoot: root,
			Apps: map[string]DeployAppConfig{
				"api": {
					Deployment: AppDeploymentOptions{
						Enable:     true,
						Backend:    "custom",
						DefaultEnv: "staging",
						Targets:    []string{"node-1"},
					},
				},
			},
			DeployBackends: map[string]DeployBackend{
				"custom": {Script: &backendScript},
			},
			Hooks: []cmdhooks.Hook{
				{ID: "deploy:pre", Command: cmdhooks.CommandDeploy, Phase: cmdhooks.PhasePre, Name: "pre-check", Module: "deploy", ScriptPath: preScript},
				{ID: "deploy:post", Command: cmdhooks.CommandDeploy, Phase: cmdhooks.PhasePost, Name: "notify", Module: "deploy", ScriptPath: postScript},
			},
		}
	}

	t.Run("runs pre before backend and post after recordDeployment", func(t *testing.T) {
		resetCommandHooksTestState(t)
		t.Setenv("STACKPANEL_NO_HOOKS", "")

		root := t.TempDir()
		logFile := filepath.Join(root, "deploy.log")
		cfg := makeDeployCfg(t, root, logFile, false)
		loadDeployConfigFunc = func(_ context.Context) (*DeployStackpanelConfig, error) {
			return cfg, nil
		}

		var stdout, stderr bytes.Buffer
		rootCmd.SetOut(&stdout)
		rootCmd.SetErr(&stderr)
		rootCmd.SetArgs([]string{"deploy", "api"})

		if err := rootCmd.Execute(); err != nil {
			t.Fatalf("stack deploy api failed: %v", err)
		}

		raw, err := os.ReadFile(logFile)
		if err != nil {
			t.Fatal(err)
		}
		got := strings.Split(strings.TrimSpace(string(raw)), "\n")
		want := []string{
			"pre:api:staging:custom",
			"backend:api:staging",
			"post:api:staging:custom:yes",
		}
		if !slices.Equal(got, want) {
			t.Errorf("deploy event order = %v, want %v", got, want)
		}
	})

	t.Run("pre-deploy failure aborts backend and post hooks", func(t *testing.T) {
		resetCommandHooksTestState(t)
		t.Setenv("STACKPANEL_NO_HOOKS", "")

		root := t.TempDir()
		logFile := filepath.Join(root, "deploy.log")
		cfg := makeDeployCfg(t, root, logFile, true)
		loadDeployConfigFunc = func(_ context.Context) (*DeployStackpanelConfig, error) {
			return cfg, nil
		}

		rootCmd.SetOut(&bytes.Buffer{})
		rootCmd.SetErr(&bytes.Buffer{})
		rootCmd.SetArgs([]string{"deploy", "api"})

		if err := rootCmd.Execute(); err == nil {
			t.Fatal("expected pre-deploy hook failure")
		}

		raw, err := os.ReadFile(logFile)
		if err != nil {
			t.Fatal(err)
		}
		got := strings.Split(strings.TrimSpace(string(raw)), "\n")
		if !slices.Equal(got, []string{"pre:api:staging:custom"}) {
			t.Errorf("expected only pre hook to run before aborting, got %v", got)
		}
	})

	t.Run("dry-run previews pre and post hooks without executing backend or hooks", func(t *testing.T) {
		resetCommandHooksTestState(t)
		t.Setenv("STACKPANEL_NO_HOOKS", "")

		root := t.TempDir()
		logFile := filepath.Join(root, "deploy.log")
		cfg := makeDeployCfg(t, root, logFile, false)
		loadDeployConfigFunc = func(_ context.Context) (*DeployStackpanelConfig, error) {
			return cfg, nil
		}

		var stderr bytes.Buffer
		rootCmd.SetOut(&bytes.Buffer{})
		rootCmd.SetErr(&stderr)
		rootCmd.SetArgs([]string{"deploy", "api", "--dry-run"})

		if err := rootCmd.Execute(); err != nil {
			t.Fatalf("stack deploy api --dry-run failed: %v", err)
		}
		if _, err := os.Stat(logFile); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("dry-run executed hooks or backend")
		}
		got := stderr.String()
		if !strings.Contains(got, "dry-run: pre-deploy hook pre-check") || !strings.Contains(got, "dry-run: post-deploy hook notify") {
			t.Errorf("expected pre and post dry-run lines on stderr, got:\n%s", got)
		}
	})

	t.Run("no-hooks skips deploy hooks while running backend", func(t *testing.T) {
		resetCommandHooksTestState(t)
		t.Setenv("STACKPANEL_NO_HOOKS", "")

		root := t.TempDir()
		logFile := filepath.Join(root, "deploy.log")
		cfg := makeDeployCfg(t, root, logFile, false)
		loadDeployConfigFunc = func(_ context.Context) (*DeployStackpanelConfig, error) {
			return cfg, nil
		}

		rootCmd.SetOut(&bytes.Buffer{})
		rootCmd.SetErr(&bytes.Buffer{})
		rootCmd.SetArgs([]string{"deploy", "api", "--no-hooks"})

		if err := rootCmd.Execute(); err != nil {
			t.Fatalf("stack deploy api --no-hooks failed: %v", err)
		}

		raw, err := os.ReadFile(logFile)
		if err != nil {
			t.Fatal(err)
		}
		got := strings.Split(strings.TrimSpace(string(raw)), "\n")
		if !slices.Equal(got, []string{"backend:api:staging"}) {
			t.Errorf("expected only backend to run with --no-hooks, got %v", got)
		}
	})

	t.Run("bare deploy list does not run hooks", func(t *testing.T) {
		resetCommandHooksTestState(t)
		t.Setenv("STACKPANEL_NO_HOOKS", "")

		root := t.TempDir()
		logFile := filepath.Join(root, "deploy.log")
		cfg := makeDeployCfg(t, root, logFile, false)
		loadDeployConfigFunc = func(_ context.Context) (*DeployStackpanelConfig, error) {
			return cfg, nil
		}

		rootCmd.SetOut(&bytes.Buffer{})
		rootCmd.SetErr(&bytes.Buffer{})
		rootCmd.SetArgs([]string{"deploy"})

		if err := rootCmd.Execute(); err != nil {
			t.Fatalf("stack deploy list failed: %v", err)
		}
		if _, err := os.Stat(logFile); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("bare stack deploy list should not execute hooks")
		}
	})
}
