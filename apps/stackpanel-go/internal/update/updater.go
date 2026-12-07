package update

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
)

// UpdateOptions configures `stack update`.
type UpdateOptions struct {
	ProjectRoot string
	Inputs      []string // optional specific flake inputs to update
	FlakeOnly   bool
	SelfOnly    bool
}

// SelfUpdateResult captures the outcome of upgrading Stackpanel itself.
type SelfUpdateResult struct {
	Attempted     bool   `json:"attempted"`
	ManagedBy     string `json:"managedBy,omitempty"` // "nix-profile", "flake-input", or "unmanaged"
	ElementName   string `json:"elementName,omitempty"`
	OldRev        string `json:"oldRev,omitempty"`
	NewRev        string `json:"newRev,omitempty"`
	Updated       bool   `json:"updated"`
	SkippedReason string `json:"skippedReason,omitempty"`
}

// FlakeUpdateResult captures the outcome of updating flake inputs.
type FlakeUpdateResult struct {
	Attempted           bool        `json:"attempted"`
	ProjectRoot         string      `json:"projectRoot,omitempty"`
	TargetInputs        []string    `json:"targetInputs,omitempty"`
	Changes             []InputDiff `json:"changes,omitempty"`
	LockChanged         bool        `json:"lockChanged"`
	PinnedStackpanelRev string      `json:"pinnedStackpanelRev,omitempty"`
	SkippedReason       string      `json:"skippedReason,omitempty"`
}

// UpdateResult summarizes an executed `stack update` run.
type UpdateResult struct {
	Flake FlakeUpdateResult `json:"flake"`
	Self  SelfUpdateResult  `json:"self"`
}

// Updater applies flake input and Stackpanel self-updates.
type Updater struct {
	Runner  CommandRunner
	Checker *Checker
	Stdout  io.Writer
	Stderr  io.Writer
}

// NewUpdater constructs an Updater with production defaults.
func NewUpdater(stdout, stderr io.Writer) *Updater {
	return &Updater{
		Runner:  ExecRunner{},
		Checker: NewChecker(),
		Stdout:  stdout,
		Stderr:  stderr,
	}
}

func (u *Updater) runner() CommandRunner {
	if u.Runner != nil {
		return u.Runner
	}
	return ExecRunner{}
}

// Run performs the requested flake input update and/or Stackpanel self-update.
func (u *Updater) Run(ctx context.Context, opts UpdateOptions) (*UpdateResult, error) {
	if opts.FlakeOnly && opts.SelfOnly {
		return nil, fmt.Errorf("--flake-only and --self-only cannot be used together")
	}

	res := &UpdateResult{}

	hasFlake := false
	if opts.ProjectRoot != "" {
		if _, err := os.Stat(filepath.Join(opts.ProjectRoot, "flake.nix")); err == nil {
			hasFlake = true
		}
	}

	var beforeLock *FlakeLock
	if hasFlake {
		beforeLock, _ = LoadFlakeLock(opts.ProjectRoot)
	}
	hasStackpanelFlakeInput := beforeLock.HasDirectInput("stackpanel")
	for _, in := range beforeLock.DirectInputs() {
		if in.Name == "stackpanel" && in.PinnedRev {
			res.Flake.PinnedStackpanelRev = in.Rev
			break
		}
	}

	// 1. Update flake inputs.
	var flakeTargets []string
	shouldUpdateFlake := false

	switch {
	case opts.SelfOnly:
		// In --self-only mode, still update the project's `stackpanel` flake input if present.
		if hasFlake && hasStackpanelFlakeInput {
			shouldUpdateFlake = true
			flakeTargets = []string{"stackpanel"}
		} else {
			res.Flake.SkippedReason = "skipped (--self-only)"
		}
	case len(opts.Inputs) > 0:
		if !hasFlake {
			return nil, fmt.Errorf("no flake.nix found to update inputs %v", opts.Inputs)
		}
		shouldUpdateFlake = true
		flakeTargets = append([]string(nil), opts.Inputs...)
	case hasFlake:
		shouldUpdateFlake = true
	default:
		if opts.FlakeOnly {
			return nil, fmt.Errorf("no flake.nix found in project")
		}
		res.Flake.SkippedReason = "no flake.nix found"
	}

	if shouldUpdateFlake {
		res.Flake.Attempted = true
		res.Flake.ProjectRoot = opts.ProjectRoot
		res.Flake.TargetInputs = flakeTargets

		beforeFP := FlakeLockFingerprint(opts.ProjectRoot)

		args := []string{"--extra-experimental-features", "nix-command flakes", "flake", "update"}
		args = append(args, flakeTargets...)

		if err := u.runner().Run(ctx, opts.ProjectRoot, u.Stdout, u.Stderr, "nix", args...); err != nil {
			return res, fmt.Errorf("nix flake update failed: %w", err)
		}

		afterFP := FlakeLockFingerprint(opts.ProjectRoot)
		res.Flake.LockChanged = beforeFP != afterFP

		if afterLock, err := LoadFlakeLock(opts.ProjectRoot); err == nil && afterLock != nil {
			res.Flake.Changes = DiffFlakeLocks(beforeLock, afterLock)
		}
	}

	// 2. Update Stackpanel itself (global nix profile installation).
	// Skip when --flake-only is set, or when the user named specific flake
	// inputs that do not include "stackpanel".
	shouldUpdateSelf := !opts.FlakeOnly && (len(opts.Inputs) == 0 || slices.Contains(opts.Inputs, "stackpanel"))

	if shouldUpdateSelf {
		profileEl := u.findStackpanelProfileElement(ctx)
		if profileEl != nil {
			res.Self.Attempted = true
			res.Self.ManagedBy = "nix-profile"
			res.Self.ElementName = profileEl.Target
			res.Self.OldRev = ExtractRevFromFlakeURL(profileEl.URL)
			oldStorePaths := append([]string(nil), profileEl.StorePaths...)

			args := []string{"--extra-experimental-features", "nix-command flakes", "profile", "upgrade", profileEl.Target}
			if err := u.runner().Run(ctx, "", u.Stdout, u.Stderr, "nix", args...); err != nil {
				return res, fmt.Errorf("nix profile upgrade %s failed: %w", profileEl.Target, err)
			}

			if afterEl := u.findStackpanelProfileElement(ctx); afterEl != nil {
				res.Self.NewRev = ExtractRevFromFlakeURL(afterEl.URL)
				res.Self.Updated = (res.Self.OldRev != "" && res.Self.NewRev != "" && res.Self.OldRev != res.Self.NewRev) ||
					!slices.Equal(oldStorePaths, afterEl.StorePaths)
			}
		} else if hasStackpanelFlakeInput {
			res.Self.ManagedBy = "flake-input"
			for _, diff := range res.Flake.Changes {
				if diff.Name == "stackpanel" {
					res.Self.OldRev = diff.OldRev
					res.Self.NewRev = diff.NewRev
					res.Self.Updated = true
					break
				}
			}
		} else {
			res.Self.ManagedBy = "unmanaged"
			res.Self.SkippedReason = "stackpanel is not installed in nix profile or flake.lock"
		}
	} else {
		res.Self.SkippedReason = "skipped"
	}

	// 3. Invalidate cached update-check state so direnv immediately reflects the update.
	if u.Checker != nil {
		u.Checker.InvalidateCache(opts.ProjectRoot)
	}

	return res, nil
}

func (u *Updater) findStackpanelProfileElement(ctx context.Context) *ProfileElement {
	out, err := u.runner().Output(ctx, "", "nix", "--extra-experimental-features", "nix-command flakes", "profile", "list", "--json")
	if err != nil {
		return nil
	}
	elements, err := ParseNixProfileList(out)
	if err != nil {
		return nil
	}
	return FindStackpanelElement(elements)
}
