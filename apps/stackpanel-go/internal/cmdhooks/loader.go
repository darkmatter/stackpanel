// Package cmdhooks loads and executes declarative Nix module command hooks
// (`stackpanel.hooks.<command>.<name>`) for mutating CLI lifecycle commands.
package cmdhooks

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/darkmatter/stackpanel/stackpanel-go/pkg/nixeval"
	"github.com/darkmatter/stackpanel/stackpanel-go/pkg/userconfig"
)

// Phase identifies when a hook runs relative to a command's primary action.
type Phase string

const (
	PhasePre  Phase = "pre"
	PhasePost Phase = "post"
)

// Supported hooked CLI commands.
const (
	CommandUpdate  = "update"
	CommandSetup   = "setup"
	CommandCodegen = "codegen"
	CommandDeploy  = "deploy"
)

// Result status values.
const (
	StatusOK      = "ok"
	StatusFailed  = "failed"
	StatusSkipped = "skipped"
	StatusDryRun  = "dry-run"
)

// When defines preconditions that must hold before a hook is realized or run.
type When struct {
	FileExists []string `json:"fileExists"`
}

// Hook matches the Nix-exported command hook wire contract (`hooksList` / `fullConfig.hooks`).
type Hook struct {
	ID              string `json:"id"`
	Command         string `json:"command"`
	Phase           Phase  `json:"phase"`
	Name            string `json:"name"`
	Module          string `json:"module,omitempty"`
	Description     string `json:"description,omitempty"`
	Priority        int    `json:"priority"`
	Timeout         int    `json:"timeout"`
	ContinueOnError bool   `json:"continueOnError"`
	WorkingDir      string `json:"workingDir,omitempty"`
	When            When   `json:"when"`
	ScriptPath      string `json:"scriptPath"`
	ScriptDrvPath   string `json:"scriptDrvPath"`
}

// Result records the outcome of evaluating or executing one hook.
type Result struct {
	ID         string `json:"id"`
	Command    string `json:"command"`
	Phase      Phase  `json:"phase"`
	Name       string `json:"name"`
	Module     string `json:"module,omitempty"`
	Status     string `json:"status"`
	SkipReason string `json:"skipReason,omitempty"`
	ExitCode   int    `json:"exitCode,omitempty"`
	DurationMs int64  `json:"durationMs,omitempty"`
	Error      string `json:"error,omitempty"`
}

// LoadOptions configures how command hooks are discovered and loaded.
type LoadOptions struct {
	ProjectRoot      string
	Command          string
	RefreshFromFlake bool
	WarningWriter    io.Writer
}

type configHooksEnvelope struct {
	Hooks *[]Hook `json:"hooks"`
}

// evalHooksFunc is a package-level test seam for targeted flake hook evaluation.
var evalHooksFunc = evalFlakeHooks

// Load resolves enabled hooks for opts.Command using a 3-tier strategy:
//  1. Empty ProjectRoot returns nil, nil.
//  2. Fast cached read from STACKPANEL_CONFIG_JSON (when STACKPANEL_ROOT matches
//     ProjectRoot) or <ProjectRoot>/.stack/{profile,state}/stackpanel.json.
//  3. Targeted `nix eval` of stackpanelFullConfig.hooksList when
//     RefreshFromFlake is set or no cached config exists in a stackpanel project.
func Load(ctx context.Context, opts LoadOptions) ([]Hook, error) {
	if strings.TrimSpace(opts.ProjectRoot) == "" {
		return nil, nil
	}
	if !isValidCommand(opts.Command) {
		return nil, fmt.Errorf("unsupported hook command %q", opts.Command)
	}

	absRoot, err := filepath.Abs(opts.ProjectRoot)
	if err != nil {
		return nil, fmt.Errorf("resolve project root: %w", err)
	}

	// With local linked modules, cached shell output is stale by definition:
	// evaluate hooks from the flake with live input overrides instead.
	links, err := userconfig.LoadLinkedModules(absRoot)
	if err != nil {
		return nil, err
	}
	if len(links) != 0 {
		if !hasStackpanelFlake(absRoot) {
			return nil, nil
		}
		return evalHooksFunc(ctx, absRoot, opts.Command)
	}

	if !opts.RefreshFromFlake {
		hooks, found, err := loadCachedHooks(absRoot, opts.Command)
		if found {
			return hooks, err
		}
		if !hasStackpanelFlake(absRoot) {
			return nil, nil
		}
		return evalHooksFunc(ctx, absRoot, opts.Command)
	}

	if !hasStackpanelFlake(absRoot) {
		hooks, found, err := loadCachedHooks(absRoot, opts.Command)
		if found {
			return hooks, err
		}
		return nil, nil
	}

	hooks, evalErr := evalHooksFunc(ctx, absRoot, opts.Command)
	if evalErr == nil {
		return hooks, nil
	}

	cached, found, cacheErr := loadCachedHooks(absRoot, opts.Command)
	if found && cacheErr == nil {
		writeLoadWarning(
			opts.WarningWriter,
			fmt.Sprintf(
				"could not refresh %s hooks from flake (%s); using cached hooks",
				opts.Command,
				firstLine(evalErr.Error()),
			),
		)
		return cached, nil
	}
	if found && cacheErr != nil {
		writeLoadWarning(
			opts.WarningWriter,
			fmt.Sprintf(
				"could not refresh %s hooks from flake (%s)",
				opts.Command,
				firstLine(evalErr.Error()),
			),
		)
		return nil, cacheErr
	}

	writeLoadWarning(
		opts.WarningWriter,
		fmt.Sprintf(
			"could not refresh %s hooks from flake (%s); skipping hooks",
			opts.Command,
			firstLine(evalErr.Error()),
		),
	)
	return nil, nil
}

func isValidCommand(command string) bool {
	switch command {
	case CommandUpdate, CommandSetup, CommandCodegen, CommandDeploy:
		return true
	default:
		return false
	}
}

func hasStackpanelFlake(absRoot string) bool {
	if _, err := os.Stat(filepath.Join(absRoot, "flake.nix")); err != nil {
		return false
	}
	if _, err := os.Stat(filepath.Join(absRoot, ".stack", "config.nix")); err != nil {
		return false
	}
	return true
}

func loadCachedHooks(absRoot, command string) ([]Hook, bool, error) {
	data, found, err := nixeval.ReadCachedConfigJSON(absRoot)
	if !found || err != nil {
		return nil, found, err
	}
	var env configHooksEnvelope
	if err := json.Unmarshal(data, &env); err != nil {
		return nil, true, fmt.Errorf("parse cached hooks config: %w", err)
	}
	// Legacy state files written by core/state.nix (e.g. .stack/profile/stackpanel.json)
	// omit the "hooks" key; treat that as a cache miss so Load falls through to flake eval.
	if env.Hooks == nil {
		return nil, false, nil
	}
	return filterHooksByCommand(*env.Hooks, command), true, nil
}

func filterHooksByCommand(hooks []Hook, command string) []Hook {
	var matched []Hook
	for _, h := range hooks {
		if h.Command == command {
			matched = append(matched, h)
		}
	}
	return matched
}

func evalFlakeHooks(ctx context.Context, absRoot, command string) ([]Hook, error) {
	if !isValidCommand(command) {
		return nil, fmt.Errorf("unsupported hook command %q", command)
	}
	applyExpr := fmt.Sprintf(
		`sp: builtins.filter (h: h.command == %q) (sp.hooksList or [])`,
		command,
	)
	data, err := nixeval.EvalOnce(ctx, nixeval.EvalOnceParams{
		Expression:  nixeval.ProjectAttr("stackpanelFullConfig"),
		Apply:       applyExpr,
		ProjectRoot: absRoot,
		Timeout:     5 * time.Minute,
	})
	if err != nil {
		return nil, fmt.Errorf("evaluate %s hooks from flake: %w", command, err)
	}
	var hooks []Hook
	if err := json.Unmarshal(data, &hooks); err != nil {
		return nil, fmt.Errorf("parse evaluated %s hooks: %w", command, err)
	}
	return hooks, nil
}

func writeLoadWarning(w io.Writer, msg string) {
	if w == nil {
		return
	}
	_, _ = fmt.Fprintf(w, "⚠ %s\n", msg)
}

func firstLine(s string) string {
	s = strings.TrimSpace(s)
	if idx := strings.IndexByte(s, '\n'); idx >= 0 {
		return strings.TrimSpace(s[:idx])
	}
	return s
}
