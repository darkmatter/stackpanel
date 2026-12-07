package cmd

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/darkmatter/stackpanel/stackpanel-go/internal/reconcile"
	"github.com/darkmatter/stackpanel/stackpanel-go/internal/registry"
	"github.com/darkmatter/stackpanel/stackpanel-go/pkg/nixeval"
	"github.com/darkmatter/stackpanel/stackpanel-go/pkg/repomatch"
	"github.com/spf13/cobra"
)

func TestMatchRecommendationsFromCatalogIsDeterministic(t *testing.T) {
	catalog, err := registry.Snapshot()
	if err != nil {
		t.Fatal(err)
	}
	// Add a custom module with an explicit multi-language matcher.
	catalog = append(catalog, registry.Module{
		ID:            "custom-lint",
		Slug:          "custom-lint",
		Name:          "Custom Lint",
		Description:   "Linting for TS and Python",
		Category:      "tooling",
		LatestVersion: "1.0.0",
		Versions: []registry.Version{{
			Version:        "1.0.0",
			FlakeURL:       "github:example/custom-lint",
			FollowsNixpkgs: true,
			FlakePath:      "stackpanelModules.default",
		}},
		Match: &repomatch.Matcher{Languages: []string{"ts", "py"}},
	})
	addons := []nixeval.AddonSpec{
		{
			ID:       "typed-addon",
			Question: nixeval.AddonQuestion{Type: "bool", Label: "Enable typed addon?"},
			Match:    &repomatch.Matcher{Languages: []string{"ts", "py"}},
		},
		{
			ID:       "rust-only-addon",
			Question: nixeval.AddonQuestion{Type: "bool", Label: "Enable Rust addon?"},
			Match:    &repomatch.Matcher{Languages: []string{"rust"}},
		},
		{
			ID:       "unmatched-addon",
			Question: nixeval.AddonQuestion{Type: "bool", Label: "No matcher"},
		},
	}

	profile := repomatch.NormalizeProfile(repomatch.Profile{
		Languages:  []string{"TypeScript", "Python"},
		Frameworks: []string{"Astro"},
		Tools:      []string{"oxlint"},
		Deployment: []string{"fly.io"},
	})
	recs := matchRecommendationsFromCatalog(profile, catalog, addons)
	byID := make(map[string]repomatch.Recommendation, len(recs))
	for _, r := range recs {
		byID[r.ID] = r
	}
	for _, want := range []string{"typed-addon", "astro", "custom-lint", "fly", "oxlint", "python"} {
		if _, ok := byID[want]; !ok {
			t.Errorf("expected deterministic match %q, got %+v", want, recs)
		}
	}
	for _, unwanted := range []string{"rust", "rust-only-addon", "unmatched-addon", "playwright"} {
		if _, ok := byID[unwanted]; ok {
			t.Errorf("unexpected match %q: %+v", unwanted, byID[unwanted])
		}
	}
	if got := byID["custom-lint"].FlakeURL; got != "github:example/custom-lint" {
		t.Errorf("missing latest version flakeUrl on custom-lint: %q", got)
	}
}

func TestFreshSetupEnvironment(t *testing.T) {
	env := freshSetupEnvironment([]string{
		"PATH=/test/bin",
		"HOME=/test/home",
		"NIX_CONFIG=keep",
		"PROVIDER_TOKEN=test",
		"STACKPANEL_ROOT=/wrong",
		"STACKPANEL_CONFIG_JSON=/stale",
		"STACKPANEL_STATE_DIR=/wrong",
		"__STACKPANEL_HOOK_RAN=1",
		"__STACKPANEL_CLEAN_ENV=1",
		"DIRENV_DIR=/wrong",
		"IN_NIX_SHELL=impure",
		"STACKPANEL_USER_CONFIG=/custom/config.json",
		"PWD=/wrong",
		"OLDPWD=/wrong",
	})
	got := strings.Join(env, "\n")
	want := "PATH=/test/bin\nHOME=/test/home\nNIX_CONFIG=keep\nPROVIDER_TOKEN=test\nSTACKPANEL_USER_CONFIG=/custom/config.json"
	if got != want {
		t.Fatalf("environment = %q; want %q", got, want)
	}
}

func TestResolveAgentSetupFlakeIgnoresConsumerRoot(t *testing.T) {
	t.Setenv("STACKPANEL_ROOT", "/consumer")
	t.Setenv("STACKPANEL_FLAKE", "")
	if got := resolveAgentSetupFlake(""); got != defaultStackpanelFlake {
		t.Fatalf("selected consumer as framework: %s", got)
	}
	t.Setenv("STACKPANEL_FLAKE", "github:fixture/framework")
	if got := resolveAgentSetupFlake(""); got != "github:fixture/framework" {
		t.Fatalf("ignored source override: %s", got)
	}
	if got := resolveAgentSetupFlake("path:/explicit"); got != "path:/explicit" {
		t.Fatalf("ignored explicit source: %s", got)
	}
}

func TestPrepareSetupRequestRejectsDirtyLocalFramework(t *testing.T) {
	root := t.TempDir()
	bin := t.TempDir()
	script := `#!/bin/sh
if [ "$1" = flake ]; then
  printf '%s\n' '{"url":"git+file:///local/framework","path":"/nix/store/fixture-source","locked":{}}'
else
  test "$3" = --no-write-lock-file || exit 1
  case "$4" in
    /nix/store/fixture-source#lib.initTemplates.default) printf '%s\n' '{"flake.nix":"template"}' ;;
    /nix/store/fixture-source#lib.initAddons) printf '%s\n' '{}' ;;
    *) echo "unexpected inspection reference" >&2; exit 1 ;;
  esac
fi
`
	if err := os.WriteFile(filepath.Join(bin, "nix"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	_, err := prepareSetupRequest(
		context.Background(),
		root,
		setupFlags{flake: "git+file:///local/framework"},
	)
	if err == nil ||
		!strings.Contains(err.Error(), "local framework checkout has uncommitted changes") {
		t.Fatalf(
			"dirty local input must not reach the agent as a directory reference: %v",
			err,
		)
	}
}

func TestPrepareSetupRequestAllowsCommittedLocalFramework(t *testing.T) {
	bin := t.TempDir()
	script := `#!/bin/sh
if [ "$1" = flake ]; then
  printf '%s\n' '{"url":"git+file:///local/framework?rev=committed","locked":{"rev":"committed"}}'
else
  test "$3" = --no-write-lock-file || exit 1
  case "$4" in
    *'#lib.initTemplates.default') printf '%s\n' '{"flake.nix":"template"}' ;;
    *'#lib.initAddons') printf '%s\n' '{}' ;;
    *) exit 1 ;;
  esac
fi
`
	if err := os.WriteFile(filepath.Join(bin, "nix"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	request, err := prepareSetupRequest(
		context.Background(),
		t.TempDir(),
		setupFlags{flake: "git+file:///local/framework"},
	)
	if err != nil {
		t.Fatalf("committed local source failed: %v", err)
	}
	if request.FlakeRef != "git+file:///local/framework" {
		t.Fatalf("FlakeRef should stay unpinned for flake.nix, got %q", request.FlakeRef)
	}
	if request.InspectionRef != "git+file:///local/framework?rev=committed" {
		t.Fatalf("InspectionRef should retain immutable rev, got %q", request.InspectionRef)
	}
}

func TestPrepareSetupRequestDoesNotPinStackpanelInFlakeRef(t *testing.T) {
	bin := t.TempDir()
	script := `#!/bin/sh
if [ "$1" = flake ]; then
  printf '%s\n' '{"url":"github:darkmatter/stackpanel/3c58edf17d676db629faf4419d1057c47239e508","locked":{"rev":"3c58edf17d676db629faf4419d1057c47239e508"}}'
else
  test "$3" = --no-write-lock-file || exit 1
  case "$4" in
    'github:darkmatter/stackpanel/3c58edf17d676db629faf4419d1057c47239e508#lib.initTemplates.default') printf '%s\n' '{"flake.nix":"template"}' ;;
    'github:darkmatter/stackpanel/3c58edf17d676db629faf4419d1057c47239e508#lib.initAddons') printf '%s\n' '{}' ;;
    *) echo "unexpected inspection ref: $4" >&2; exit 1 ;;
  esac
fi
`
	if err := os.WriteFile(filepath.Join(bin, "nix"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("STACKPANEL_FLAKE", "")
	request, err := prepareSetupRequest(context.Background(), t.TempDir(), setupFlags{})
	if err != nil {
		t.Fatalf("prepareSetupRequest failed: %v", err)
	}
	if request.FlakeRef != defaultStackpanelFlake {
		t.Fatalf("FlakeRef = %q, want unpinned %q", request.FlakeRef, defaultStackpanelFlake)
	}
	wantInspect := "github:darkmatter/stackpanel/3c58edf17d676db629faf4419d1057c47239e508"
	if request.InspectionRef != wantInspect {
		t.Fatalf("InspectionRef = %q, want pinned %q", request.InspectionRef, wantInspect)
	}
}

func TestRunFreshDoctorIsolatesShellOutputAndPaths(t *testing.T) {
	root, executable := setupShellFixture(t)
	var output bytes.Buffer
	report, err := runFreshDoctorArgs(
		context.Background(),
		root,
		executable,
		&output,
		[]string{"--strict", "--scope", "runtime", "--setup-session", "session with spaces", "--json"},
		[]string{"codegen", "files", "fileops", "checks", "verification"},
	)
	if err != nil {
		t.Fatal(err)
	}
	if report.HasErrors() || !strings.Contains(output.String(), "hook stdout noise") {
		t.Fatalf("report/log isolation failed: %+v, %s", report, output.String())
	}
}

func TestRunFreshDoctorRejectsFalseSuccess(t *testing.T) {
	for _, test := range []struct {
		name string
		edit func(*reconcile.Report)
	}{
		{"missing coverage", func(r *reconcile.Report) { r.Coverage = nil }},
		{"missing verification", func(r *reconcile.Report) { r.Reconcilers = r.Reconcilers[:4] }},
		{"pending changes", func(r *reconcile.Report) {
			r.Changes = []reconcile.Change{{Reconciler: "files", Kind: reconcile.ChangeCreate, Path: "missing.json"}}
		}},
		{"skipped check", func(r *reconcile.Report) {
			r.CheckResults = []reconcile.CheckResult{{ID: "missing", Scope: "repo", Status: "skipped"}}
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			root, executable := setupShellFixture(t)
			report := completeSetupReport()
			test.edit(&report)
			data, err := json.Marshal(report)
			if err != nil {
				t.Fatal(err)
			}
			t.Setenv("TEST_DOCTOR_JSON", string(data))
			if _, err := runFreshDoctorArgs(
				context.Background(),
				root,
				executable,
				io.Discard,
				[]string{"--strict", "--scope", "runtime", "--setup-session", "session-id", "--json"},
				[]string{"codegen", "files", "fileops", "checks", "verification"},
			); err == nil {
				t.Fatal("accepted incomplete report from a zero-exit process")
			}
		})
	}
}

func TestSetupShellRequiresLockAndReturnsDiagnosticTail(t *testing.T) {
	root, _ := setupShellFixture(t)
	if err := os.Remove(filepath.Join(root, "flake.lock")); err != nil {
		t.Fatal(err)
	}
	if err := runSetupShell(context.Background(), root, io.Discard, "true"); err == nil ||
		!strings.Contains(err.Error(), "flake.lock") {
		t.Fatalf("expected missing-lock error, got %v", err)
	}
	root, _ = setupShellFixture(t)
	t.Setenv("TEST_NIX_FAILURE", "1")
	err := runSetupShell(context.Background(), root, io.Discard, "true")
	if err == nil || !strings.Contains(err.Error(), "fixture evaluation failure") {
		t.Fatalf("repair needs the actual failure diagnostic: %v", err)
	}
}

func TestSetupLockUpdatesWorkingCopyWithoutStaging(t *testing.T) {
	for _, mode := range []string{"new", "unchanged", "conflicting"} {
		t.Run(mode, func(t *testing.T) {
			root := setupGitFixture(t)
			lock := filepath.Join(root, "flake.lock")
			original := []byte("user lock\n")
			if mode != "new" {
				writeSetupGitFile(t, root, "flake.lock", string(original))
			}
			ctx := context.Background()
			bin := t.TempDir()
			script := `#!/bin/sh
test "$1 $2 $3 $4" = 'flake lock . --output-lock-file' || exit 1
case "$5" in "$PWD"/*) echo 'output is inside the repository' >&2; exit 1 ;; esac
test -z "${STACKPANEL_ROOT:-}" || exit 1
printf '%s\n' "$TEST_LOCK_CONTENT" > "$5"
`
			if err := os.WriteFile(
				filepath.Join(bin, "nix"),
				[]byte(script),
				0o755,
			); err != nil {
				t.Fatal(err)
			}
			t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
			t.Setenv("TEST_LOCK_CONTENT", "resolved lock")
			if mode == "unchanged" {
				t.Setenv("TEST_LOCK_CONTENT", "user lock")
			}
			before := setupGitTestRun(t, root, "ls-files", "--stage", "-z")
			if err := runSetupLock(ctx, root, t.TempDir(), io.Discard); err != nil {
				t.Fatal(err)
			}
			want := "resolved lock\n"
			if mode == "unchanged" {
				want = string(original)
			}
			if data, err := os.ReadFile(lock); err != nil || string(data) != want {
				t.Fatalf("want lock %q, got %q: %v", want, data, err)
			}
			if after := setupGitTestRun(t, root, "ls-files", "--stage", "-z"); !bytes.Equal(before, after) {
				t.Fatal("locking changed the Git index")
			}
		})
	}
}

func TestSetupLockWithRealNix(t *testing.T) {
	if os.Getenv("STACKPANEL_TEST_REAL_NIX") != "1" {
		t.Skip("set STACKPANEL_TEST_REAL_NIX=1 for the Nix daemon integration test")
	}
	if _, err := exec.LookPath("nix"); err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	setupGitTestRun(t, root, "init", "-q")
	ctx := context.Background()
	// No network or registry needed: exercise the actual daemon and Git-backed
	// flake machinery with a relative local input.
	writeSetupGitFile(t, root, "dependency/flake.nix", "{ outputs = _: {}; }\n")
	writeSetupGitFile(
		t,
		root,
		"flake.nix",
		"{ inputs.test.url = \"path:./dependency\"; outputs = _: {}; }\n",
	)
	if err := exposeSetupNixInputs(ctx, root); err != nil {
		t.Fatal(err)
	}
	before := setupGitTestRun(t, root, "ls-files", "--stage", "-z")
	var diagnostic bytes.Buffer
	if err := runSetupLock(ctx, root, t.TempDir(), &diagnostic); err != nil {
		t.Fatalf("host lock: %v\n%s", err, diagnostic.String())
	}
	if after := setupGitTestRun(t, root, "ls-files", "--stage", "-z"); !bytes.Equal(before, after) {
		t.Fatal("Nix changed the index")
	}
	data, err := os.ReadFile(filepath.Join(root, "flake.lock"))
	if err != nil || !json.Valid(data) {
		t.Fatalf("missing real lock: %s %v", data, err)
	}
	if err := exposeSetupNixInputs(ctx, root); err != nil {
		t.Fatal(err)
	}
	if string(setupGitTestRun(t, root, "ls-files", "--", "flake.lock")) != "flake.lock\n" {
		t.Fatal("host did not retain visibility of the generated lock")
	}
}

func TestExperimentalSetupRejectsPartialVerification(t *testing.T) {
	for _, opts := range []setupFlags{
		{experimentalAgent: "auto", only: []string{"files"}},
		{experimentalAgent: "auto", skip: []string{"checks"}},
		{experimentalAgent: "auto", reconsider: true},
	} {
		cmd := &cobra.Command{}
		cmd.SetContext(context.Background())
		if err := runSetupWith(
			cmd,
			opts,
		); err == nil ||
			!strings.Contains(err.Error(), "cannot be combined") {
			t.Fatalf("unexpected error: %v", err)
		}
	}
}

func TestExperimentalSetupDryRunDoesNotStartAgent(t *testing.T) {
	cmd := &cobra.Command{}
	cmd.SetContext(context.Background())
	// Ordinary setup rejects this combination before evaluating or writing.
	// The agent branch would instead try to discover this nonexistent agent.
	err := runSetupWith(
		cmd,
		setupFlags{experimentalAgent: "not-an-agent", tmp: true, dryRun: true},
	)
	if err == nil || !strings.Contains(err.Error(), "--tmp cannot be combined") {
		t.Fatalf("dry-run did not follow the read-only path: %v", err)
	}
}

func TestSetupLogTailBounded(t *testing.T) {
	var tail setupLogTail
	_, _ = tail.Write(bytes.Repeat([]byte("a"), 64*1024))
	_, _ = tail.Write([]byte("last diagnostic"))
	if len(tail.data) != 32*1024 ||
		!bytes.HasSuffix(tail.data, []byte("last diagnostic")) {
		t.Fatalf("invalid diagnostic tail: %d bytes", len(tail.data))
	}
}

func completeSetupReport() reconcile.Report {
	r := reconcile.Report{
		Reconcilers: []string{"codegen", "files", "fileops", "checks", "verification"},
	}
	for _, id := range r.Reconcilers {
		r.Coverage = append(
			r.Coverage,
			reconcile.Coverage{Reconciler: id, Status: "complete"},
		)
	}
	return r
}

func setupShellFixture(t *testing.T) (string, string) {
	t.Helper()
	dir := t.TempDir()
	root := filepath.Join(dir, "repo with spaces")
	if err := os.Mkdir(root, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(
		filepath.Join(root, "flake.lock"),
		[]byte("{}"),
		0o644,
	); err != nil {
		t.Fatal(err)
	}
	write := func(path, contents string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(contents), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	write(filepath.Join(dir, "nix"), `#!/bin/sh
set -eu
test "$1" = develop
test "$2" = .
test "$3" = --no-update-lock-file
test "$4" = --no-write-lock-file
test "$5" = --command
test -z "${STACKPANEL_ROOT+x}"
test -z "${__STACKPANEL_HOOK_RAN+x}"
test -z "${DIRENV_DIR+x}"
printf '%s\n' 'hook stdout noise: {not a doctor report}'
if test "${TEST_NIX_FAILURE:-}" = 1; then
  printf '%s\n' 'fixture evaluation failure' >&2
  exit 1
fi
shift 5
exec "$@"
`)
	executable := filepath.Join(dir, "stack 'quoted' $tool")
	write(executable, `#!/bin/sh
set -eu
if test "$1" = doctor; then
  test "$2" = --strict
  test "$3" = --scope
  test "$4" = runtime
  test "$5" = --setup-session
  test "$7" = --json
  printf '%s\n' "$TEST_DOCTOR_JSON"
fi
`)
	data, err := json.Marshal(completeSetupReport())
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("TEST_DOCTOR_JSON", string(data))
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("STACKPANEL_ROOT", "/wrong")
	t.Setenv("__STACKPANEL_HOOK_RAN", "1")
	t.Setenv("DIRENV_DIR", "/wrong")
	return root, executable
}
