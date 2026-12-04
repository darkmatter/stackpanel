package cmd

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"

	"strings"
)

// exposeSetupNixInputs makes unignored worktree files visible to Git-backed
// flakes without staging their contents. Keep the entries for retries.
func exposeSetupNixInputs(ctx context.Context, target string) error {
	data, err := setupGitCommand(ctx, target, "ls-files", "--others", "--exclude-standard", "-z", "--", ".")
	if err != nil {
		if strings.Contains(err.Error(), "not a git repository") {
			return nil
		}
		return err
	}
	var paths bytes.Buffer
	for _, path := range setupGitPaths(data) {
		if !setupGeneratedPath(path) {
			paths.WriteString(path)
			paths.WriteByte(0)
		}
	}
	if paths.Len() == 0 {
		return nil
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
