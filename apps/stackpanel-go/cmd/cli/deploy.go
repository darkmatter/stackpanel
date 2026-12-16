// deploy.go implements multi-backend deployment for stackpanel apps.
//
// Modules supply deploy executables alongside the built-in colmena,
// nixos-rebuild and alchemy backends. Read the selected backend from the live
// project configuration, not the previous deployment record.
package cmd

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"time"

	"github.com/darkmatter/stackpanel/stackpanel-go/internal/cmdhooks"
	"github.com/darkmatter/stackpanel/stackpanel-go/internal/output"
	"github.com/darkmatter/stackpanel/stackpanel-go/internal/reconcile"
	"github.com/darkmatter/stackpanel/stackpanel-go/pkg/nixeval"
	"github.com/spf13/cobra"
)

// ---------------------------------------------------------------------------
// Config structs (deserialized from .#stackpanelConfig via nix eval)
// ---------------------------------------------------------------------------

type DeployMachineConfig struct {
	Host           string   `json:"host"`
	User           string   `json:"user"`
	System         string   `json:"system"`
	SSHPort        int      `json:"sshPort"`
	ProxyJump      string   `json:"proxyJump"`
	HasDiskLayout  bool     `json:"hasDiskLayout"`
	AuthorizedKeys []string `json:"authorizedKeys"`
}

type AppDeploymentOptions struct {
	Enable     bool     `json:"enable"`
	Backend    string   `json:"backend"`
	Targets    []string `json:"targets"`
	DefaultEnv string   `json:"defaultEnv"`
}

type DeployAppConfig struct {
	Deployment AppDeploymentOptions `json:"deployment"`
}

type DeployFlakeOutputsConfig struct {
	Expose   bool   `json:"expose"`
	FlakeDir string `json:"flakeDir"`
}

type DeployBackend struct {
	Script   *string  `json:"script"`
	DrvPaths []string `json:"drvPaths"`
}

type DeployStackpanelConfig struct {
	projectRoot    string
	DeployBackends map[string]DeployBackend   `json:"deployBackends"`
	Apps           map[string]DeployAppConfig `json:"apps"`
	Hooks          []cmdhooks.Hook            `json:"hooks"`
	Deployment     struct {
		Machines     map[string]DeployMachineConfig `json:"machines"`
		FlakeOutputs DeployFlakeOutputsConfig       `json:"flakeOutputs"`
	} `json:"deployment"`
}

// ---------------------------------------------------------------------------
// State file structs (.stack/state/deployments.json)
// ---------------------------------------------------------------------------

// DeploymentsState tracks the last deployment per app per environment.
// Keyed as map[appName]map[envName]DeploymentRecord. Persisted to
// .stack/state/deployments.json so `deploy status` can report history
// without re-evaluating the flake.
type DeploymentsState map[string]map[string]DeploymentRecord

type DeploymentRecord struct {
	Timestamp   string `json:"timestamp"`
	Backend     string `json:"backend"`
	Target      string `json:"target"`
	NixRevision string `json:"nixRevision"`
}

// ---------------------------------------------------------------------------
// Commands
// ---------------------------------------------------------------------------

// Test seam (defaults to production implementation).
var loadDeployConfigFunc = loadDeployConfig

var deployCmd = &cobra.Command{
	Use:   "deploy [app]",
	Short: "Deploy apps to configured targets",
	Long: `Deploy apps to configured targets.

Without arguments, lists configured deployments.
With an app name, deploys that app to its configured targets.

Project modules can declare deployBackends.<backend>.script. The CLI runs that
executable from the project root with arguments APP ENV [TARGET ...], without
a shell. A declared script takes precedence over these built-in backends:
  colmena       - NixOS via colmena (multi-host)
  nixos-rebuild - NixOS via nixos-rebuild switch (single-host)
  alchemy       - Cloudflare Workers via Alchemy

Examples:
  stack deploy                     # List configured deployments
  stack deploy my-api              # Deploy my-api to all targets
  stack deploy my-api --dry-run    # Print command without executing it`,
	Args: cobra.MaximumNArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		cfg, err := loadDeployConfigFunc(cmd.Context())
		if err != nil {
			return fmt.Errorf("load deploy config: %w", err)
		}
		if len(args) == 0 {
			listDeployments(cfg)
			return nil
		}
		dryRun, err := cmd.Flags().GetBool("dry-run")
		if err != nil {
			return err
		}
		noHooks, err := cmd.Flags().GetBool("no-hooks")
		if err != nil {
			return err
		}
		verbose, _ := cmd.Flags().GetBool("verbose")
		return runDeployWithOptions(cmd.Context(), cmd, cfg, args[0], deployRunOptions{
			DryRun:  dryRun,
			NoHooks: noHooks,
			Verbose: verbose,
		})
	},
}

var deployStatusCmd = &cobra.Command{
	Use:   "status [app]",
	Short: "Show deployment status",
	Long: `Show the last recorded deployment status.

Without arguments, shows status for all apps.
With an app name, shows status for that specific app.

Status is read from .stack/state/deployments.json`,
	Run: func(cmd *cobra.Command, args []string) {
		appFilter := ""
		if len(args) > 0 {
			appFilter = args[0]
		}

		if err := showDeployStatus(appFilter); err != nil {
			output.Error(fmt.Sprintf("Failed to read deploy status: %v", err))
			os.Exit(1)
		}
	},
}

func init() {
	deployCmd.AddCommand(deployStatusCmd)

	deployCmd.Flags().
		Bool("dry-run", false, "Print the command that would be run without executing it")
	deployCmd.Flags().
		Bool("no-hooks", false, "Skip module deploy hooks")
}

// ---------------------------------------------------------------------------
// Config loading
// ---------------------------------------------------------------------------

// deployConfigExpr evaluates only the fields the deploy/provision commands
// need, avoiding the full filterSerializable traversal that forces expensive
// derivation instantiation (e.g. bun.nix with ~5000 fetchurl calls).
const deployConfigExpr = `
sp:
if !sp.modules.deploy.enable then throw "The Stackpanel deploy module is disabled" else
let
  serializeApp = name: app: {
    deployment = {
      enable = app.deployment.enable or false;
      inherit (app.deployment) backend;
      targets = app.deployment.targets or [];
      defaultEnv = app.deployment.defaultEnv or "prod";
    };
  };
in {
  apps = builtins.mapAttrs serializeApp (sp.apps or {});
  deployBackends = builtins.mapAttrs (_: b: let
    script = if (b.script or null) == null then null else toString b.script;
    context = if script == null then {} else builtins.getContext script;
  in {
    inherit script;
    drvPaths = builtins.filter (p: context.${p} ? outputs) (builtins.attrNames context);
  }) (sp.deployBackends or {});
  hooks = builtins.filter (h: h.command == "deploy") (sp.hooksList or []);
  deployment = {
    machines = builtins.mapAttrs (name: m: {
      host = m.host or "";
      user = m.user or "root";
      system = m.system or "x86_64-linux";
      sshPort = m.sshPort or 22;
      proxyJump = m.proxyJump or null;
      hasDiskLayout = (m.diskLayout or null) != null;
      authorizedKeys = m.authorizedKeys or [];
    }) (sp.deployment.machines or {});
    flakeOutputs = {
      expose = sp.deployment.flakeOutputs.expose or true;
      flakeDir = sp.deployment.flakeOutputs.flakeDir or ".";
    };
  };
}
`

func loadDeployConfig(ctx context.Context) (*DeployStackpanelConfig, error) {
	root, err := findProjectRoot()
	if err != nil {
		return nil, err
	}
	result, err := nixeval.EvalOnce(ctx, nixeval.EvalOnceParams{
		Expression:  ".#legacyPackages." + nixeval.CurrentSystem() + ".stackpanelFullConfig",
		Apply:       deployConfigExpr,
		ProjectRoot: root,
		// Flake eval can exceed the default 10s on cold cache or large trees.
		Timeout: 10 * time.Minute,
	})
	if err != nil {
		return nil, fmt.Errorf("nix eval failed: %w", err)
	}

	cfg := DeployStackpanelConfig{projectRoot: root}
	if err := json.Unmarshal(result, &cfg); err != nil {
		return nil, fmt.Errorf("failed to parse deploy config: %w", err)
	}

	return &cfg, nil
}

func deployFlakeDir(cfg *DeployStackpanelConfig) string {
	if cfg.Deployment.FlakeOutputs.FlakeDir != "" {
		return cfg.Deployment.FlakeOutputs.FlakeDir
	}
	return "."
}

func deployFlakeMachineRef(cfg *DeployStackpanelConfig, machineName string) string {
	return deployFlakeDir(cfg) + "#" + machineName
}

// ---------------------------------------------------------------------------
// Deploy operations
// ---------------------------------------------------------------------------

func listDeployments(cfg *DeployStackpanelConfig) {
	if len(cfg.Deployment.Machines) > 0 {
		machineState, _ := readMachineState()
		if machineState == nil {
			machineState = make(MachinesState)
		}

		machineNames := make([]string, 0, len(cfg.Deployment.Machines))
		for name := range cfg.Deployment.Machines {
			machineNames = append(machineNames, name)
		}
		sort.Strings(machineNames)

		fmt.Println("Machines:")
		for _, name := range machineNames {
			machine := cfg.Deployment.Machines[name]
			rec, provisioned := machineState[name]

			hwIndicator := "✗"
			provisionedStr := "not provisioned"
			if provisioned {
				provisionedStr = "provisioned " + rec.ProvisionedAt[:10]
				if rec.HardwareConfigGenerated {
					hwIndicator = "✓"
				}
			}
			fmt.Printf("  %-20s  %-20s  %-32s  hw-config %s\n",
				output.Purple.Sprint(name), machine.Host, provisionedStr, hwIndicator)
		}
		fmt.Println()
	}

	deployableApps := []string{}
	for name, app := range cfg.Apps {
		if app.Deployment.Enable {
			deployableApps = append(deployableApps, name)
		}
	}

	if len(deployableApps) == 0 {
		output.Warning("No apps have deployment enabled.")
		output.Dimmed(
			"Set deployment.enable = true in your app config to enable deployment.",
		)
		return
	}

	sort.Strings(deployableApps)
	fmt.Println("Deployments:")
	for _, name := range deployableApps {
		app := cfg.Apps[name]
		fmt.Printf("  %s\n", output.Purple.Sprint(name))
		output.Dimmed(fmt.Sprintf("    backend: %s", app.Deployment.Backend))
		if len(app.Deployment.Targets) > 0 {
			output.Dimmed(fmt.Sprintf("    targets: %v", app.Deployment.Targets))
		}
		output.Dimmed(fmt.Sprintf("    env:     %s", app.Deployment.DefaultEnv))
	}
}

type deployRunOptions struct {
	DryRun  bool
	NoHooks bool
	Verbose bool
}

func runDeploy(
	ctx context.Context,
	cfg *DeployStackpanelConfig,
	appName string,
	dryRun bool,
) error {
	return runDeployWithOptions(ctx, nil, cfg, appName, deployRunOptions{DryRun: dryRun})
}

func runDeployWithOptions(
	ctx context.Context,
	cmd *cobra.Command,
	cfg *DeployStackpanelConfig,
	appName string,
	opts deployRunOptions,
) error {
	app, ok := cfg.Apps[appName]
	if !ok {
		return fmt.Errorf("app %q not found in config", appName)
	}
	if !app.Deployment.Enable {
		return fmt.Errorf("app %q does not have deployment.enable = true", appName)
	}

	backend := app.Deployment.Backend
	env := app.Deployment.DefaultEnv
	if env == "" {
		env = "prod"
	}

	hookEnv := []string{
		"STACKPANEL_DEPLOY_APP=" + appName,
		"STACKPANEL_DEPLOY_ENV=" + env,
		"STACKPANEL_DEPLOY_BACKEND=" + backend,
	}

	if _, err := runCommandHooks(ctx, cmd, commandHookRunOptions{
		ProjectRoot: cfg.projectRoot,
		Command:     cmdhooks.CommandDeploy,
		Phase:       cmdhooks.PhasePre,
		Hooks:       cfg.Hooks,
		Preloaded:   true,
		DryRun:      opts.DryRun,
		NoHooks:     opts.NoHooks,
		Verbose:     opts.Verbose,
		Env:         hookEnv,
	}); err != nil {
		return err
	}

	output.Info(fmt.Sprintf("Deploying %s (backend: %s, env: %s)", appName, backend, env))

	var target string
	var deployErr error

	declared := cfg.DeployBackends[backend]
	switch {
	case declared.Script != nil:
		target = joinTargets(app.Deployment.Targets)
		deployErr = deployModuleBackend(
			ctx,
			cfg.projectRoot,
			declared,
			appName,
			env,
			app.Deployment.Targets,
			opts.DryRun,
		)
	case backend == "colmena":
		target = joinTargets(app.Deployment.Targets)
		deployErr = deployColmena(ctx, cfg, appName, app, opts.DryRun, env)
	case backend == "nixos-rebuild":
		target = joinTargets(app.Deployment.Targets)
		deployErr = deployNixosRebuild(ctx, cfg, appName, app, opts.DryRun)
	case backend == "alchemy":
		target = env
		deployErr = deployAlchemy(ctx, appName, app, opts.DryRun)
	default:
		return fmt.Errorf(
			"backend %q is not supported by the CLI; run the deploy manually",
			backend,
		)
	}

	if deployErr != nil {
		return deployErr
	}

	if !opts.DryRun {
		if err := recordDeployment(
			cfg.projectRoot,
			appName,
			env,
			backend,
			target,
		); err != nil {
			return fmt.Errorf(
				"deployed %s but could not record deployment state: %w",
				appName,
				err,
			)
		}
		output.Success(fmt.Sprintf("Deployed %s (%s → %s)", appName, backend, target))
	}

	if _, err := runCommandHooks(ctx, cmd, commandHookRunOptions{
		ProjectRoot: cfg.projectRoot,
		Command:     cmdhooks.CommandDeploy,
		Phase:       cmdhooks.PhasePost,
		Hooks:       cfg.Hooks,
		Preloaded:   true,
		DryRun:      opts.DryRun,
		NoHooks:     opts.NoHooks,
		Verbose:     opts.Verbose,
		Env:         hookEnv,
	}); err != nil {
		return err
	}

	return nil
}

// The backend contract is executable APP ENV [TARGET ...], run from the
// project root. In particular, neither the script nor any argument is shell text.
func deployModuleBackend(
	ctx context.Context,
	root string,
	b DeployBackend,
	app, env string,
	targets []string,
	dryRun bool,
) error {
	if !filepath.IsAbs(*b.Script) {
		return fmt.Errorf("deploy backend script must be an absolute executable path")
	}
	args := append([]string{app, env}, targets...)
	if dryRun {
		output.Info(fmt.Sprintf("dry-run: %q %q", *b.Script, args))
		return nil
	}
	// Evaluation provides a path, not necessarily a realized output. Build
	// only the derivations from this script's Nix string context.
	if len(b.DrvPaths) > 0 {
		if _, err := reconcile.RealizeOutputs(ctx, root, b.DrvPaths...); err != nil {
			return fmt.Errorf("realize deploy backend: %w", err)
		}
	}
	cmd := exec.CommandContext(ctx, *b.Script, args...)
	cmd.Dir = root
	// Preserve provider credentials, not the caller's agent pairing secrets
	// or stale config/state locations from a different devshell.
	cmd.Env = append(freshSetupEnvironment(cmd.Environ()), "STACKPANEL_ROOT="+root)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	return cmd.Run()
}

func joinTargets(targets []string) string {
	result := ""
	for i, t := range targets {
		if i > 0 {
			result += ","
		}
		result += t
	}
	return result
}

func deployColmena(
	ctx context.Context,
	cfg *DeployStackpanelConfig,
	appName string,
	app DeployAppConfig,
	dryRun bool,
	env string,
) error {
	if len(app.Deployment.Targets) == 0 {
		return fmt.Errorf("app %q has no deployment.targets configured", appName)
	}

	targetList := ""
	for i, t := range app.Deployment.Targets {
		if i > 0 {
			targetList += ","
		}
		targetList += t
	}

	var args []string
	if dryRun {
		args = []string{"--impure", "build", "--on", targetList}
	} else {
		args = []string{"--impure", "apply", "--on", targetList}
	}
	flakeDir := deployFlakeDir(cfg)
	if flakeDir != "." {
		args = append([]string{"--flake", flakeDir}, args...)
	}

	return runExternalCommand(ctx, "colmena", args, dryRun)
}

func deployNixosRebuild(
	ctx context.Context,
	cfg *DeployStackpanelConfig,
	appName string,
	app DeployAppConfig,
	dryRun bool,
) error {
	if len(app.Deployment.Targets) == 0 {
		return fmt.Errorf("app %q has no deployment.targets configured", appName)
	}

	for _, machineName := range app.Deployment.Targets {
		machine, ok := cfg.Deployment.Machines[machineName]
		if !ok {
			return fmt.Errorf(
				"machine %q not found in deployment.machines config",
				machineName,
			)
		}

		targetHost := fmt.Sprintf("%s@%s", machine.User, machine.Host)
		args := []string{
			"switch",
			"--flake", deployFlakeMachineRef(cfg, machineName),
			"--target-host", targetHost,
		}
		if dryRun {
			args[0] = "dry-activate"
		}

		output.Info(fmt.Sprintf("  → %s (%s)", machineName, targetHost))
		if err := runExternalCommand(ctx, "nixos-rebuild", args, dryRun); err != nil {
			return err
		}
	}
	return nil
}

func deployAlchemy(
	ctx context.Context,
	appName string,
	app DeployAppConfig,
	dryRun bool,
) error {
	env := app.Deployment.DefaultEnv
	if env == "" {
		env = "prod"
	}

	entrypoint := findAlchemyEntrypoint(appName)

	args := []string{"alchemy", "deploy", entrypoint, "--stage", env}
	if dryRun {
		output.Info(fmt.Sprintf("dry-run: bun %s", joinArgs(args)))
		return nil
	}

	cmd := exec.CommandContext(ctx, "bun", args...)
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr

	output.Info(fmt.Sprintf("Running: bun %s", joinArgs(args)))
	return cmd.Run()
}

func joinArgs(args []string) string {
	out := ""
	for i, a := range args {
		if i > 0 {
			out += " "
		}
		out += a
	}
	return out
}

// findAlchemyEntrypoint searches common locations for the Alchemy deploy
// script, preferring a unified root alchemy.run.ts when present.
func findAlchemyEntrypoint(appName string) string {
	candidates := []string{
		"alchemy.run.ts",
		fmt.Sprintf("apps/%s/alchemy.run.ts", appName),
		fmt.Sprintf("apps/%s/infra/alchemy.ts", appName),
		"infra/alchemy.ts",
	}
	for _, c := range candidates {
		if _, err := os.Stat(c); err == nil {
			return c
		}
	}
	return "alchemy.run.ts"
}

func runExternalCommand(
	ctx context.Context,
	name string,
	args []string,
	dryRun bool,
) error {
	if dryRun {
		output.Info(fmt.Sprintf("dry-run: %s %v", name, args))
		return nil
	}

	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	cmd.Stdin = os.Stdin

	output.Info(fmt.Sprintf("Running: %s %v", name, args))
	return cmd.Run()
}

// ---------------------------------------------------------------------------
// Status
// ---------------------------------------------------------------------------

func showDeployStatus(appFilter string) error {
	root, err := findProjectRoot()
	if err != nil {
		return err
	}
	state, err := readDeployState(root)
	if err != nil {
		if os.IsNotExist(err) {
			output.Dimmed("No deployments recorded.")
			output.Dimmed("Run `stack deploy <app>` to deploy an app.")
			return nil
		}
		return err
	}

	if len(state) == 0 {
		output.Dimmed("No deployments recorded.")
		return nil
	}

	apps := make([]string, 0, len(state))
	for name := range state {
		if appFilter == "" || name == appFilter {
			apps = append(apps, name)
		}
	}
	sort.Strings(apps)

	if len(apps) == 0 && appFilter != "" {
		output.Warning(fmt.Sprintf("No deployment records found for app %q", appFilter))
		return nil
	}

	for _, appName := range apps {
		fmt.Printf("\n%s %s\n", output.Purple.Sprint("==>"), appName)
		envRecords := state[appName]
		envs := make([]string, 0, len(envRecords))
		for env := range envRecords {
			envs = append(envs, env)
		}
		sort.Strings(envs)
		for _, env := range envs {
			rec := envRecords[env]
			output.Dimmed(fmt.Sprintf("  env:     %s", env))
			output.Dimmed(fmt.Sprintf("  backend: %s", rec.Backend))
			output.Dimmed(fmt.Sprintf("  target:  %s", rec.Target))
			output.Dimmed(fmt.Sprintf("  time:    %s", rec.Timestamp))
			if rec.NixRevision != "" {
				output.Dimmed(fmt.Sprintf("  rev:     %s", rec.NixRevision))
			}
		}
	}
	return nil
}

// ---------------------------------------------------------------------------
// State file helpers
// ---------------------------------------------------------------------------

func deployStateFile(root string) string {
	return filepath.Join(root, ".stack", "state", "deployments.json")
}

func readDeployState(root string) (DeploymentsState, error) {
	data, err := os.ReadFile(deployStateFile(root))
	if err != nil {
		return nil, err
	}
	var state DeploymentsState
	if err := json.Unmarshal(data, &state); err != nil {
		return nil, fmt.Errorf("failed to parse deployments.json: %w", err)
	}
	return state, nil
}

func writeDeployState(root string, state DeploymentsState) error {
	stateFile := deployStateFile(root)
	if err := os.MkdirAll(filepath.Dir(stateFile), 0o755); err != nil {
		return err
	}
	data, err := json.MarshalIndent(state, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(stateFile, data, 0o644)
}

func recordDeployment(root, appName, env, backend, target string) error {
	state, err := readDeployState(root)
	if err != nil && !os.IsNotExist(err) {
		return err
	}
	if state == nil {
		state = make(DeploymentsState)
	}
	if state[appName] == nil {
		state[appName] = make(map[string]DeploymentRecord)
	}

	rev := gitRevision()
	state[appName][env] = DeploymentRecord{
		Timestamp:   time.Now().UTC().Format(time.RFC3339),
		Backend:     backend,
		Target:      target,
		NixRevision: rev,
	}
	return writeDeployState(root, state)
}

func gitRevision() string {
	cmd := exec.Command("git", "rev-parse", "--short", "HEAD")
	out, err := cmd.Output()
	if err != nil {
		return ""
	}
	return string(out[:len(out)-1])
}
