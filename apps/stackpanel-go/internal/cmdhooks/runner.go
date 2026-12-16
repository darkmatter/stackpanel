package cmdhooks

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
	"time"

	"github.com/darkmatter/stackpanel/stackpanel-go/internal/output"
	"github.com/darkmatter/stackpanel/stackpanel-go/internal/reconcile"
)

// Runner executes command hooks with precondition checks, lazy Nix realization,
// process-group timeout isolation, and failure policy handling.
type Runner struct {
	// Realizer builds missing hook script derivations on demand.
	// When nil, defaults to reconcile.RealizeOutputs.
	Realizer func(ctx context.Context, drvPaths []string) error
}

// NewRunner returns a Runner with default production realization.
func NewRunner() *Runner {
	return &Runner{}
}

// RunOptions configures one phase of command hook execution.
type RunOptions struct {
	ProjectRoot string
	Command     string
	Phase       Phase
	Hooks       []Hook
	DryRun      bool
	NoHooks     bool
	Verbose     bool
	Env         []string
	Stdout      io.Writer
	Stderr      io.Writer
}

// DisabledByEnv reports whether hooks are globally disabled via STACKPANEL_NO_HOOKS.
func DisabledByEnv() bool {
	v := strings.TrimSpace(os.Getenv("STACKPANEL_NO_HOOKS"))
	return v == "1" || strings.EqualFold(v, "true")
}

// FilterRunnable validates working directories and returns the hooks whose
// when.fileExists preconditions are currently satisfied, sorted in execution
// order (pre before post, then priority, module, name).
func FilterRunnable(projectRoot string, hooks []Hook) ([]Hook, error) {
	if len(hooks) == 0 {
		return nil, nil
	}
	absRoot, err := filepath.Abs(projectRoot)
	if err != nil {
		return nil, fmt.Errorf("resolve project root: %w", err)
	}

	sorted := append([]Hook(nil), hooks...)
	sort.SliceStable(sorted, func(i, j int) bool {
		pi, pj := phaseOrder(sorted[i].Phase), phaseOrder(sorted[j].Phase)
		if pi != pj {
			return pi < pj
		}
		if sorted[i].Priority != sorted[j].Priority {
			return sorted[i].Priority < sorted[j].Priority
		}
		if sorted[i].Module != sorted[j].Module {
			return sorted[i].Module < sorted[j].Module
		}
		return sorted[i].Name < sorted[j].Name
	})

	var runnable []Hook
	for _, h := range sorted {
		workDir, err := resolveWorkingDir(absRoot, h.WorkingDir)
		if err != nil {
			return nil, fmt.Errorf("hook %s: %w", hookDisplayName(h), err)
		}
		if missing := firstMissingFile(workDir, h.When.FileExists); missing != "" {
			continue
		}
		runnable = append(runnable, h)
	}
	return runnable, nil
}

type plannedHook struct {
	hook       Hook
	workDir    string
	skipReason string
}

// Run executes all hooks in opts.Hooks matching opts.Phase.
func (r *Runner) Run(ctx context.Context, opts RunOptions) ([]Result, error) {
	if opts.NoHooks || DisabledByEnv() {
		return nil, nil
	}

	selected := selectPhaseHooks(opts.Hooks, opts.Command, opts.Phase)
	if len(selected) == 0 {
		return nil, nil
	}

	if strings.TrimSpace(opts.ProjectRoot) == "" {
		return nil, fmt.Errorf("cmdhooks: project root is required")
	}
	absRoot, err := filepath.Abs(opts.ProjectRoot)
	if err != nil {
		return nil, fmt.Errorf("resolve project root: %w", err)
	}

	stdout := opts.Stdout
	if stdout == nil {
		stdout = os.Stdout
	}
	stderr := opts.Stderr
	if stderr == nil {
		stderr = os.Stderr
	}

	// Plan: validate workingDir and check when.fileExists before realizing anything.
	plan := make([]plannedHook, 0, len(selected))
	var missingDrvs []string
	seenDrvs := make(map[string]struct{})

	for _, h := range selected {
		workDir, err := resolveWorkingDir(absRoot, h.WorkingDir)
		if err != nil {
			return nil, fmt.Errorf("hook %s: %w", hookDisplayName(h), err)
		}

		entry := plannedHook{
			hook:    h,
			workDir: workDir,
		}
		if missing := firstMissingFile(workDir, h.When.FileExists); missing != "" {
			entry.skipReason = "missing " + missing
		} else if !opts.DryRun {
			if needsRealization(h.ScriptPath) && h.ScriptDrvPath != "" {
				if _, seen := seenDrvs[h.ScriptDrvPath]; !seen {
					seenDrvs[h.ScriptDrvPath] = struct{}{}
					missingDrvs = append(missingDrvs, h.ScriptDrvPath)
				}
			}
		}
		plan = append(plan, entry)
	}

	// Cancel active hook realization/execution on SIGINT/SIGTERM so Setpgid
	// children receive SIGKILL via cmd.Cancel instead of being orphaned.
	sigCtx, stopSignals := signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM)
	defer stopSignals()

	if !opts.DryRun && len(missingDrvs) > 0 {
		_, _ = output.DimC.Fprintf(stderr, "Realizing %d hook script(s)...\n", len(missingDrvs))
		if err := r.realize(sigCtx, absRoot, missingDrvs); err != nil {
			return nil, fmt.Errorf("realize hook scripts: %w", err)
		}
	}

	results := make([]Result, 0, len(plan))
	for _, entry := range plan {
		h := entry.hook
		cmdName := opts.Command
		if cmdName == "" {
			cmdName = h.Command
		}
		res := Result{
			ID:      hookID(h, cmdName),
			Command: cmdName,
			Phase:   h.Phase,
			Name:    h.Name,
			Module:  h.Module,
		}

		if entry.skipReason != "" {
			res.Status = StatusSkipped
			res.SkipReason = entry.skipReason
			if opts.Verbose {
				_, _ = output.DimC.Fprintf(
					stderr,
					"  skipped %s-%s hook %s (%s)\n",
					h.Phase,
					cmdName,
					hookDisplayName(h),
					entry.skipReason,
				)
			}
			results = append(results, res)
			continue
		}

		if opts.DryRun {
			res.Status = StatusDryRun
			_, _ = output.Purple.Fprint(stderr, "→ ")
			_, _ = fmt.Fprintf(
				stderr,
				"dry-run: %s-%s hook %s%s\n",
				h.Phase,
				cmdName,
				hookDisplayName(h),
				formatDescriptionSuffix(h.Description),
			)
			results = append(results, res)
			continue
		}

		if !filepath.IsAbs(h.ScriptPath) {
			err := fmt.Errorf(
				"hook %s (%s/%s): scriptPath %q must be an absolute path",
				h.Name,
				cmdName,
				h.Phase,
				h.ScriptPath,
			)
			res.Status = StatusFailed
			res.Error = err.Error()
			results = append(results, res)
			return results, err
		}

		_, _ = output.Purple.Fprint(stderr, "→ ")
		_, _ = fmt.Fprintf(
			stderr,
			"Running %s-%s hook: %s%s\n",
			h.Phase,
			cmdName,
			hookDisplayName(h),
			formatDescriptionSuffix(h.Description),
		)

		exitCode, elapsed, runErr := runSingleHook(
			sigCtx,
			absRoot,
			entry.workDir,
			cmdName,
			h,
			opts.Env,
			stdout,
			stderr,
		)
		res.DurationMs = elapsed.Milliseconds()
		res.ExitCode = exitCode

		if runErr == nil {
			res.Status = StatusOK
			_, _ = output.Green.Fprint(stderr, "✓ ")
			_, _ = fmt.Fprintf(
				stderr,
				"Hook %s completed (%s)\n",
				h.Name,
				formatDuration(elapsed),
			)
			results = append(results, res)
			continue
		}

		res.Status = StatusFailed
		res.Error = runErr.Error()
		results = append(results, res)

		if h.ContinueOnError && sigCtx.Err() == nil {
			_, _ = output.Yellow.Fprint(stderr, "⚠ ")
			_, _ = fmt.Fprintf(
				stderr,
				"Hook %s failed (continuing): %v\n",
				h.Name,
				runErr,
			)
			continue
		}

		_, _ = output.Red.Fprint(stderr, "✗ ")
		_, _ = fmt.Fprintf(stderr, "Hook %s failed: %v\n", h.Name, runErr)
		return results, fmt.Errorf("hook %s (%s/%s) failed: %w", h.Name, cmdName, h.Phase, runErr)
	}

	return results, nil
}

func (r *Runner) realize(ctx context.Context, projectRoot string, drvPaths []string) error {
	if len(drvPaths) == 0 {
		return nil
	}
	if r != nil && r.Realizer != nil {
		return r.Realizer(ctx, drvPaths)
	}
	_, err := reconcile.RealizeOutputs(ctx, projectRoot, drvPaths...)
	return err
}

func runSingleHook(
	ctx context.Context,
	absRoot string,
	workDir string,
	cmdName string,
	h Hook,
	extraEnv []string,
	stdout io.Writer,
	stderr io.Writer,
) (int, time.Duration, error) {
	hookCtx := ctx
	var cancel context.CancelFunc
	if h.Timeout > 0 {
		hookCtx, cancel = context.WithTimeout(ctx, time.Duration(h.Timeout)*time.Second)
		defer cancel()
	}

	cmd := exec.CommandContext(hookCtx, h.ScriptPath)
	cmd.Dir = workDir
	cmd.Env = buildHookEnv(absRoot, cmdName, h, extraEnv)
	cmd.Stdout = stdout
	cmd.Stderr = stderr
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		if cmd.Process == nil {
			return nil
		}
		if err := syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL); err != nil {
			if errors.Is(err, syscall.ESRCH) {
				return os.ErrProcessDone
			}
			return err
		}
		return nil
	}
	cmd.WaitDelay = time.Second

	start := time.Now()
	err := cmd.Run()
	elapsed := time.Since(start)

	if errors.Is(err, exec.ErrWaitDelay) && cmd.Process != nil {
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	}

	if hookCtx.Err() != nil {
		if errors.Is(hookCtx.Err(), context.DeadlineExceeded) && h.Timeout > 0 {
			return -1, elapsed, fmt.Errorf("timed out after %ds: %w", h.Timeout, context.DeadlineExceeded)
		}
		return -1, elapsed, hookCtx.Err()
	}

	if err != nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			return exitErr.ExitCode(), elapsed, err
		}
		return -1, elapsed, err
	}

	return 0, elapsed, nil
}

func selectPhaseHooks(hooks []Hook, command string, phase Phase) []Hook {
	var selected []Hook
	for _, h := range hooks {
		if h.Phase != phase {
			continue
		}
		if command != "" && h.Command != "" && h.Command != command {
			continue
		}
		selected = append(selected, h)
	}
	sort.SliceStable(selected, func(i, j int) bool {
		if selected[i].Priority != selected[j].Priority {
			return selected[i].Priority < selected[j].Priority
		}
		if selected[i].Module != selected[j].Module {
			return selected[i].Module < selected[j].Module
		}
		return selected[i].Name < selected[j].Name
	})
	return selected
}

func phaseOrder(p Phase) int {
	if p == PhasePre {
		return 0
	}
	return 1
}

func resolveWorkingDir(absRoot, workingDir string) (string, error) {
	if workingDir == "" || workingDir == "." {
		return absRoot, nil
	}
	if filepath.IsAbs(workingDir) || strings.HasPrefix(workingDir, "/") || strings.HasPrefix(workingDir, `\`) {
		return "", fmt.Errorf("workingDir %q must be relative to the project root", workingDir)
	}
	for _, seg := range strings.Split(filepath.ToSlash(workingDir), "/") {
		if seg == ".." {
			return "", fmt.Errorf("workingDir %q cannot contain '..' traversal", workingDir)
		}
	}

	cleaned := filepath.Clean(workingDir)
	if cleaned == ".." || strings.HasPrefix(cleaned, ".."+string(filepath.Separator)) {
		return "", fmt.Errorf("workingDir %q escapes project root", workingDir)
	}

	resolved := filepath.Join(absRoot, cleaned)
	rel, err := filepath.Rel(absRoot, resolved)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", fmt.Errorf("workingDir %q escapes project root", workingDir)
	}

	// If the directory already exists on disk, ensure symlinks do not escape absRoot.
	if realRoot, err := filepath.EvalSymlinks(absRoot); err == nil {
		if realResolved, err := filepath.EvalSymlinks(resolved); err == nil {
			realRel, relErr := filepath.Rel(realRoot, realResolved)
			if relErr != nil || realRel == ".." || strings.HasPrefix(realRel, ".."+string(filepath.Separator)) {
				return "", fmt.Errorf("workingDir %q resolves outside project root", workingDir)
			}
		}
	}

	return resolved, nil
}

func firstMissingFile(workDir string, files []string) string {
	for _, f := range files {
		if f == "" {
			continue
		}
		target := f
		if !filepath.IsAbs(target) {
			target = filepath.Join(workDir, f)
		}
		if _, err := os.Stat(target); err != nil {
			return f
		}
	}
	return ""
}

func needsRealization(scriptPath string) bool {
	if scriptPath == "" {
		return true
	}
	_, err := os.Stat(scriptPath)
	return err != nil
}

func buildHookEnv(absRoot, cmdName string, h Hook, extraEnv []string) []string {
	overrides := make([]string, 0, 7+len(extraEnv))
	overrides = append(
		overrides,
		"STACKPANEL_ROOT="+absRoot,
		"STACKPANEL_HOOK_COMMAND="+cmdName,
		"STACKPANEL_HOOK_PHASE="+string(h.Phase),
		"STACKPANEL_HOOK_NAME="+h.Name,
		"STACKPANEL_HOOK_MODULE="+h.Module,
		"STACKPANEL_IN_HOOK=1",
		"STACKPANEL_ACTION=1",
	)
	overrides = append(overrides, extraEnv...)
	return mergeEnv(os.Environ(), overrides)
}

func mergeEnv(base, overrides []string) []string {
	env := make([]string, len(base), len(base)+len(overrides))
	copy(env, base)
	index := make(map[string]int, len(base))
	for i, kv := range env {
		if key, _, ok := strings.Cut(kv, "="); ok {
			index[key] = i
		}
	}
	for _, kv := range overrides {
		key, _, ok := strings.Cut(kv, "=")
		if !ok || key == "" {
			continue
		}
		if pos, exists := index[key]; exists {
			env[pos] = kv
		} else {
			index[key] = len(env)
			env = append(env, kv)
		}
	}
	return env
}

func hookID(h Hook, cmdName string) string {
	if h.ID != "" {
		return h.ID
	}
	return cmdName + ":" + h.Name
}

func hookDisplayName(h Hook) string {
	if h.Module != "" {
		return fmt.Sprintf("%s (%s)", h.Name, h.Module)
	}
	return h.Name
}

func formatDescriptionSuffix(desc string) string {
	if strings.TrimSpace(desc) == "" {
		return ""
	}
	return " — " + strings.TrimSpace(desc)
}

func formatDuration(d time.Duration) string {
	if d < time.Second {
		return fmt.Sprintf("%dms", d.Milliseconds())
	}
	return fmt.Sprintf("%.1fs", d.Seconds())
}
