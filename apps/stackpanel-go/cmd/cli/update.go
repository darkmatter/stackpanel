// update.go implements `stack update` — updating project flake inputs and
// Stackpanel itself, plus `--check` / `--notice` for direnv update banners.
package cmd

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/charmbracelet/lipgloss"
	"github.com/spf13/cobra"

	"github.com/darkmatter/stackpanel/stackpanel-go/internal/cmdhooks"
	"github.com/darkmatter/stackpanel/stackpanel-go/internal/output"
	"github.com/darkmatter/stackpanel/stackpanel-go/internal/update"
)

const (
	direnvUpdateCheckTimeout = 2 * time.Second
	manualUpdateCheckTimeout = 15 * time.Second
)

var (
	updateCheck       bool
	updateNotice      bool
	updateRefresh     bool
	updateFlakeOnly   bool
	updateSelfOnly    bool
	updateJSON        bool
	updateNoHooks     bool
	updateProjectRoot string

	// Test seams (default to production implementations).
	newUpdateChecker = update.NewChecker
	newUpdater       = update.NewUpdater
)

var updateCmd = &cobra.Command{
	Use:   "update [input...]",
	Short: "Update flake inputs and Stackpanel itself",
	Long: `Update Nix flake inputs in the current project and upgrade Stackpanel itself.

By default, updates all flake inputs via 'nix flake update' and upgrades any
Stackpanel installation in your Nix profile via 'nix profile upgrade'.

When specific input names are given, only those flake inputs are updated
(plus the Nix profile installation if 'stackpanel' is included).

Examples:
  stack update                     # Update all flake inputs and Stackpanel CLI
  stack update nixpkgs prelude     # Update only specific flake inputs
  stack update --self-only         # Update only Stackpanel (flake input + nix profile)
  stack update --flake-only        # Update only flake inputs
  stack update --check             # Check for available updates without applying
  stack update --check --json      # Machine-readable update check`,
	RunE: runUpdate,
}

func init() {
	updateCmd.Flags().BoolVar(&updateCheck, "check", false, "Check for available updates without applying them")
	updateCmd.Flags().BoolVar(&updateNotice, "notice", false, "Print a styled update notice banner for direnv/shell hooks (implies --check)")
	updateCmd.Flags().BoolVar(&updateRefresh, "refresh", false, "Bypass cached update check results")
	updateCmd.Flags().BoolVar(&updateFlakeOnly, "flake-only", false, "Only update flake inputs; skip upgrading the Stackpanel CLI")
	updateCmd.Flags().BoolVar(&updateSelfOnly, "self-only", false, "Only update Stackpanel itself (flake input and/or nix profile)")
	updateCmd.Flags().BoolVar(&updateJSON, "json", false, "Output results as JSON")
	updateCmd.Flags().BoolVar(&updateNoHooks, "no-hooks", false, "Skip module update hooks")
	updateCmd.Flags().StringVar(&updateProjectRoot, "project-root", "", "Project directory (defaults to current project root)")

	_ = updateCmd.Flags().MarkHidden("notice")

	rootCmd.AddCommand(updateCmd)
}

func runUpdate(cmd *cobra.Command, args []string) error {
	if updateFlakeOnly && updateSelfOnly {
		return fmt.Errorf("--flake-only and --self-only cannot be used together")
	}

	if updateNotice {
		return runUpdateNotice(cmd, args)
	}

	projectRoot, err := resolveUpdateProjectRoot(updateProjectRoot)
	if err != nil {
		return err
	}

	if updateCheck {
		return runUpdateCheck(cmd, projectRoot, args)
	}

	return runUpdateApply(cmd, projectRoot, args)
}

func runUpdateNotice(cmd *cobra.Command, args []string) error {
	if updateCheckDisabledByEnv() {
		return nil
	}

	projectRoot, _ := resolveUpdateProjectRoot(updateProjectRoot)

	ctx, cancel := context.WithTimeout(cmd.Context(), direnvUpdateCheckTimeout)
	defer cancel()

	checker := newUpdateChecker()
	res, err := checker.Check(ctx, update.CheckOptions{
		ProjectRoot:  projectRoot,
		BinaryCommit: GitCommit,
		UseCache:     true,
		ForceRefresh: updateRefresh,
		FlakeOnly:    updateFlakeOnly,
		SelfOnly:     updateSelfOnly,
		FilterInputs: args,
	})
	if err != nil {
		return nil
	}

	if notice := update.FormatNotice(res); notice != "" {
		writeUpdateNotice(cmd.ErrOrStderr(), notice)
	}
	return nil
}

func runUpdateCheck(cmd *cobra.Command, projectRoot string, args []string) error {
	ctx, cancel := context.WithTimeout(cmd.Context(), manualUpdateCheckTimeout)
	defer cancel()

	checker := newUpdateChecker()
	res, err := checker.Check(ctx, update.CheckOptions{
		ProjectRoot:  projectRoot,
		BinaryCommit: GitCommit,
		UseCache:     false,
		ForceRefresh: true,
		FlakeOnly:    updateFlakeOnly,
		SelfOnly:     updateSelfOnly,
		FilterInputs: args,
	})
	if err != nil {
		return err
	}

	if updateJSON {
		return writeJSON(cmd.OutOrStdout(), res)
	}

	out := cmd.ErrOrStderr()
	if !res.HasUpdates() {
		writeSuccessLine(out, "Everything is up to date")
		return nil
	}

	if res.Self != nil && res.Self.UpdateAvailable {
		writeWarningLine(
			out,
			fmt.Sprintf(
				"Stackpanel (%s): %s → %s",
				res.Self.Source,
				update.ShortRev(res.Self.CurrentRev),
				update.ShortRev(res.Self.LatestRev),
			),
		)
	}

	outdated := res.OutdatedInputs()
	if len(outdated) > 0 {
		writeWarningLine(out, fmt.Sprintf("Flake inputs with updates (%d):", len(outdated)))
		for _, in := range outdated {
			fmt.Fprintf(
				out,
				"  • %-20s %s → %s\n",
				in.Name,
				update.ShortRev(in.CurrentRev),
				update.ShortRev(in.LatestRev),
			)
		}
	}

	writeInfoLine(out, "Run `stack update` to apply updates")
	return nil
}

type updateApplyOutput struct {
	*update.UpdateResult
	Hooks []cmdhooks.Result `json:"hooks,omitempty"`
}

func runUpdateApply(cmd *cobra.Command, projectRoot string, args []string) error {
	nixStdout := cmd.OutOrStdout()
	nixStderr := cmd.ErrOrStderr()
	if updateJSON {
		// Keep stdout clean for JSON output.
		nixStdout = cmd.ErrOrStderr()
	}

	verbose, _ := cmd.Flags().GetBool("verbose")
	runHooks := projectRoot != "" && !updateNoHooks && !updateSelfOnly && !cmdhooks.DisabledByEnv()
	inputsEnv := "STACKPANEL_UPDATE_INPUTS=" + strings.Join(args, ",")

	var (
		preHooks    []cmdhooks.Hook
		preLoadErr  error
		hookResults []cmdhooks.Result
	)
	if runHooks {
		preHooks, preLoadErr = loadCommandHooks(cmd.Context(), cmdhooks.LoadOptions{
			ProjectRoot:      projectRoot,
			Command:          cmdhooks.CommandUpdate,
			RefreshFromFlake: false,
			WarningWriter:    cmd.ErrOrStderr(),
		})
		if preLoadErr != nil {
			writeWarningLine(
				cmd.ErrOrStderr(),
				fmt.Sprintf("could not load pre-update hooks (%s); continuing with update", firstLine(preLoadErr.Error())),
			)
		} else if len(preHooks) > 0 {
			preResults, err := runCommandHooks(cmd.Context(), cmd, commandHookRunOptions{
				ProjectRoot: projectRoot,
				Command:     cmdhooks.CommandUpdate,
				Phase:       cmdhooks.PhasePre,
				Hooks:       preHooks,
				Preloaded:   true,
				NoHooks:     updateNoHooks,
				JSONMode:    updateJSON,
				Verbose:     verbose,
				Env:         []string{inputsEnv},
			})
			if err != nil {
				return err
			}
			hookResults = append(hookResults, preResults...)
		}
	}

	if !updateJSON {
		switch {
		case updateSelfOnly:
			writeInfoLine(cmd.ErrOrStderr(), "Updating Stackpanel...")
		case len(args) > 0:
			writeInfoLine(cmd.ErrOrStderr(), fmt.Sprintf("Updating flake inputs: %s...", strings.Join(args, ", ")))
		case updateFlakeOnly:
			writeInfoLine(cmd.ErrOrStderr(), "Updating flake inputs...")
		default:
			writeInfoLine(cmd.ErrOrStderr(), "Updating flake inputs and Stackpanel...")
		}
	}

	updater := newUpdater(nixStdout, nixStderr)
	res, err := updater.Run(cmd.Context(), update.UpdateOptions{
		ProjectRoot: projectRoot,
		Inputs:      args,
		FlakeOnly:   updateFlakeOnly,
		SelfOnly:    updateSelfOnly,
	})
	if err != nil {
		return err
	}

	var postHookErr error
	if runHooks && (res.Flake.LockChanged || preLoadErr == nil) {
		lockChanged := "0"
		if res.Flake.LockChanged {
			lockChanged = "1"
		}
		postOpts := commandHookRunOptions{
			ProjectRoot: projectRoot,
			Command:     cmdhooks.CommandUpdate,
			Phase:       cmdhooks.PhasePost,
			NoHooks:     updateNoHooks,
			JSONMode:    updateJSON,
			Verbose:     verbose,
			Env: []string{
				"STACKPANEL_UPDATE_LOCK_CHANGED=" + lockChanged,
				inputsEnv,
			},
		}
		if res.Flake.LockChanged {
			postOpts.RefreshFromFlake = true
		} else {
			postOpts.Hooks = preHooks
			postOpts.Preloaded = true
		}
		postResults, err := runCommandHooks(cmd.Context(), cmd, postOpts)
		hookResults = append(hookResults, postResults...)
		postHookErr = err
	}

	if updateJSON {
		if err := writeJSON(cmd.OutOrStdout(), updateApplyOutput{
			UpdateResult: res,
			Hooks:        hookResults,
		}); err != nil {
			return err
		}
		return postHookErr
	}

	out := cmd.ErrOrStderr()
	if res.Flake.Attempted {
		if len(res.Flake.Changes) > 0 {
			writeSuccessLine(out, fmt.Sprintf("Updated %d flake input(s):", len(res.Flake.Changes)))
			for _, diff := range res.Flake.Changes {
				if diff.Added {
					fmt.Fprintf(out, "  • %-20s added (%s)\n", diff.Name, update.ShortRev(diff.NewRev))
				} else if diff.OldRev != "" && diff.NewRev != "" {
					fmt.Fprintf(out, "  • %-20s %s → %s\n", diff.Name, update.ShortRev(diff.OldRev), update.ShortRev(diff.NewRev))
				} else {
					fmt.Fprintf(out, "  • %s\n", diff.Name)
				}
			}
		} else if res.Flake.LockChanged {
			writeSuccessLine(out, "Updated flake.lock")
		} else {
			writeSuccessLine(out, "Flake inputs are already up to date")
		}
		if res.Flake.PinnedStackpanelRev != "" {
			writeWarningLine(
				out,
				fmt.Sprintf(
					"Input 'stackpanel' is pinned to commit %s in flake.nix, so `nix flake update` cannot advance it",
					update.ShortRev(res.Flake.PinnedStackpanelRev),
				),
			)
			writeInfoLine(out, "Remove the commit hash from `inputs.stackpanel.url` in flake.nix (use \"github:darkmatter/stackpanel\") so flake.lock manages the pin")
		}
	}

	if res.Self.Attempted {
		switch {
		case res.Self.Updated && res.Self.OldRev != "" && res.Self.NewRev != "":
			writeSuccessLine(
				out,
				fmt.Sprintf(
					"Updated Stackpanel CLI (%s → %s)",
					update.ShortRev(res.Self.OldRev),
					update.ShortRev(res.Self.NewRev),
				),
			)
		case res.Self.Updated:
			writeSuccessLine(out, "Updated Stackpanel CLI")
		case res.Self.NewRev != "":
			writeSuccessLine(out, fmt.Sprintf("Stackpanel CLI is already up to date (%s)", update.ShortRev(res.Self.NewRev)))
		default:
			writeSuccessLine(out, "Stackpanel CLI is already up to date")
		}
	} else if res.Self.ManagedBy == "unmanaged" && (updateSelfOnly || !res.Flake.Attempted) {
		writeWarningLine(out, "Stackpanel is not installed in your Nix profile and no stackpanel flake input was found")
		writeInfoLine(out, "Install globally with: nix profile install github:darkmatter/stackpanel")
	}

	if res.Flake.LockChanged {
		if os.Getenv("DIRENV_DIR") != "" {
			writeInfoLine(out, "Flake lock updated — direnv will reload automatically (or run `direnv reload`)")
		} else {
			writeInfoLine(out, "Flake lock updated — run `direnv reload` or re-enter `nix develop` to use the new environment")
		}
	}

	return postHookErr
}

func resolveUpdateProjectRoot(flagValue string) (string, error) {
	if flagValue != "" {
		return filepath.Abs(flagValue)
	}
	if root, err := findProjectRoot(); err == nil {
		return root, nil
	}
	if envRoot := os.Getenv("STACKPANEL_ROOT"); envRoot != "" {
		return envRoot, nil
	}
	// Running outside a project is allowed (e.g. `stack update` to upgrade a
	// global nix profile installation).
	return "", nil
}

func updateCheckDisabledByEnv() bool {
	if v := strings.TrimSpace(os.Getenv("STACKPANEL_NO_UPDATE_CHECK")); v == "1" || strings.EqualFold(v, "true") {
		return true
	}
	if ci := strings.TrimSpace(os.Getenv("CI")); ci == "1" || strings.EqualFold(ci, "true") {
		return true
	}
	return false
}

func writeJSON(w io.Writer, v any) error {
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	return enc.Encode(v)
}

func writeSuccessLine(w io.Writer, msg string) {
	_, _ = output.Green.Fprint(w, "✓ ")
	_, _ = fmt.Fprintln(w, msg)
}

func writeInfoLine(w io.Writer, msg string) {
	_, _ = output.Purple.Fprint(w, "→ ")
	_, _ = fmt.Fprintln(w, msg)
}

func writeWarningLine(w io.Writer, msg string) {
	_, _ = output.Yellow.Fprint(w, "⚠ ")
	_, _ = fmt.Fprintln(w, msg)
}

const updateNoticeActionSuffix = ". Run `stack update` to update."

// writeUpdateNotice renders a prominent, rounded callout box for direnv and
// shell hooks so available updates stand out clearly from surrounding output.
func writeUpdateNotice(w io.Writer, notice string) {
	_, _ = fmt.Fprint(w, renderUpdateNotice(lipgloss.NewRenderer(w), notice))
}

func renderUpdateNotice(renderer *lipgloss.Renderer, notice string) string {
	summary := strings.TrimSpace(notice)
	hasActionHint := strings.HasSuffix(summary, updateNoticeActionSuffix)
	if hasActionHint {
		summary = strings.TrimSuffix(summary, updateNoticeActionSuffix)
	}

	// Prelude/Particles "minted" palette tokens.
	badge := renderer.NewStyle().
		Bold(true).
		Foreground(lipgloss.Color("#0c0c13")).
		Background(lipgloss.Color("#f2cdcd")).
		Padding(0, 1).
		Render("UPDATE")

	subtle := renderer.NewStyle().
		Foreground(lipgloss.Color("#979db5"))

	arrow := renderer.NewStyle().
		Bold(true).
		Foreground(lipgloss.Color("#f2c17d")).
		Render("→")

	command := renderer.NewStyle().
		Bold(true).
		Foreground(lipgloss.Color("#b7ce99")).
		Render("stack update")

	primary, extra, hasExtra := strings.Cut(summary, " and ")
	lines := []string{badge + "  " + renderer.NewStyle().Bold(true).Foreground(lipgloss.Color("#f2cdcd")).Render(primary)}
	if hasExtra {
		lines = append(lines, subtle.Render("and "+extra))
	}
	if hasActionHint {
		lines = append(lines, arrow+" "+subtle.Render("Run ")+command+subtle.Render(" to apply"))
	}

	box := renderer.NewStyle().
		Border(lipgloss.RoundedBorder()).
		BorderForeground(lipgloss.Color("#cc99ff")).
		Padding(0, 2).
		Render(strings.Join(lines, "\n"))

	return "\n" + box + "\n\n"
}
