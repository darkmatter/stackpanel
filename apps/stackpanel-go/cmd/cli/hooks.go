package cmd

import (
	"context"
	"io"
	"os"

	"github.com/darkmatter/stackpanel/stackpanel-go/internal/cmdhooks"
	"github.com/spf13/cobra"
)

var (
	// Test seams (default to production implementations).
	loadCommandHooks = cmdhooks.Load
	newHookRunner    = cmdhooks.NewRunner
)

type commandHookRunOptions struct {
	ProjectRoot      string
	Command          string
	Phase            cmdhooks.Phase
	Hooks            []cmdhooks.Hook
	Preloaded        bool
	RefreshFromFlake bool
	DryRun           bool
	NoHooks          bool
	JSONMode         bool
	Verbose          bool
	Env              []string
}

func runCommandHooks(
	ctx context.Context,
	cmd *cobra.Command,
	opts commandHookRunOptions,
) ([]cmdhooks.Result, error) {
	if opts.NoHooks || cmdhooks.DisabledByEnv() || opts.ProjectRoot == "" {
		return nil, nil
	}

	var stdout, stderr io.Writer
	if cmd != nil {
		stdout = cmd.OutOrStdout()
		stderr = cmd.ErrOrStderr()
	}
	if opts.JSONMode {
		if stderr != nil {
			stdout = stderr
		} else {
			stdout = os.Stderr
		}
	}

	hooks := opts.Hooks
	if !opts.Preloaded {
		var err error
		hooks, err = loadCommandHooks(ctx, cmdhooks.LoadOptions{
			ProjectRoot:      opts.ProjectRoot,
			Command:          opts.Command,
			RefreshFromFlake: opts.RefreshFromFlake,
			WarningWriter:    stderr,
		})
		if err != nil {
			return nil, err
		}
	}
	if len(hooks) == 0 {
		return nil, nil
	}

	runner := newHookRunner()
	return runner.Run(ctx, cmdhooks.RunOptions{
		ProjectRoot: opts.ProjectRoot,
		Command:     opts.Command,
		Phase:       opts.Phase,
		Hooks:       hooks,
		DryRun:      opts.DryRun,
		NoHooks:     opts.NoHooks,
		Verbose:     opts.Verbose,
		Env:         opts.Env,
		Stdout:      stdout,
		Stderr:      stderr,
	})
}
