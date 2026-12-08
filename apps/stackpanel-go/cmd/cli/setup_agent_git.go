package cmd

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"

	"strings"
)

// untrackedNixFiles returns unignored, untracked files in target that are not
// under Stackpanel's generated directories. Returns nil when target is not a
// git repository.
func untrackedNixFiles(ctx context.Context, target string) ([]string, error) {
	data, err := setupGitCommand(ctx, target, "ls-files", "--others", "--exclude-standard", "-z", "--", ".")
	if err != nil {
		if strings.Contains(err.Error(), "not a git repository") {
			return nil, nil
		}
		return nil, err
	}
	var untracked []string
	for _, path := range setupGitPaths(data) {
		if !setupGeneratedPath(path) {
			untracked = append(untracked, path)
		}
	}
	return untracked, nil
}

// formatUntrackedFilesWarning builds a concise warning instructing the user to
// run `git add -N` so Git-backed Nix flakes can see untracked files.
func formatUntrackedFilesWarning(paths []string) string {
	if len(paths) == 0 {
		return ""
	}
	const maxShown = 5
	shown := paths
	suffix := ""
	if len(paths) > maxShown {
		shown = paths[:maxShown]
		suffix = fmt.Sprintf(", +%d more", len(paths)-maxShown)
	}
	if len(paths) == 1 {
		return fmt.Sprintf(
			"Untracked file is invisible to Nix flakes (%s) — run `git add -N .` so Nix can see it.",
			shown[0],
		)
	}
	return fmt.Sprintf(
		"%d untracked files are invisible to Nix flakes (%s%s) — run `git add -N .` so Nix can see them.",
		len(paths),
		strings.Join(shown, ", "),
		suffix,
	)
}

// exposeSetupNixInputs makes unignored worktree files visible to Git-backed
// flakes without staging their contents. Keep the entries for retries.
func exposeSetupNixInputs(ctx context.Context, target string) error {
	untracked, err := untrackedNixFiles(ctx, target)
	if err != nil || len(untracked) == 0 {
		return err
	}
	var paths bytes.Buffer
	for _, path := range untracked {
		paths.WriteString(path)
		paths.WriteByte(0)
	}
	_, err = setupGitCommandWithInput(ctx, target, paths.Bytes(), "add", "-N", "--pathspec-from-file=-", "--pathspec-file-nul")
	return err
}

func setupGeneratedPath(path string) bool {

	for _, generated := range []string{".stack/gen/", ".stack/profile/", ".stack/state/", ".stack/keys/", ".stack/bin/", "packages/gen/env/"} {
		if strings.HasPrefix(path, generated) {
			return true
		}
	}
	return false
}

func setupGitPaths(data []byte) []string {
	var paths []string
	for _, path := range bytes.Split(data, []byte{0}) {
		if len(path) > 0 {
			paths = append(paths, string(path))
		}
	}
	return paths
}

func setupGitCommand(ctx context.Context, root string, args ...string) ([]byte, error) {
	return setupGitCommandWithInput(ctx, root, nil, args...)
}

func setupGitCommandWithInput(ctx context.Context, root string, input []byte, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, "git", append([]string{"--literal-pathspecs", "-C", root}, args...)...)
	if input != nil {
		cmd.Stdin = bytes.NewReader(input)
	}
	for _, value := range os.Environ() {
		key, _, _ := strings.Cut(value, "=")
		switch key {
		case "GIT_DIR", "GIT_WORK_TREE", "GIT_INDEX_FILE", "GIT_COMMON_DIR":
			continue
		}
		cmd.Env = append(cmd.Env, value)
	}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	data, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("git %s: %w\n%s", strings.Join(args, " "), err, strings.TrimSpace(stderr.String()))
	}
	return data, nil
}
