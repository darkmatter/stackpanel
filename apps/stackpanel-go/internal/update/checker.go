package update

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

const (
	// DefaultGitHubAPIBaseURL is the default GitHub REST API base URL.
	DefaultGitHubAPIBaseURL = "https://api.github.com"

	// DefaultCheckInterval is how long cached update checks remain valid.
	DefaultCheckInterval = 4 * time.Hour

	// DefaultStackpanelOwner and DefaultStackpanelRepo identify Stackpanel upstream.
	DefaultStackpanelOwner = "darkmatter"
	DefaultStackpanelRepo  = "stackpanel"
)

// CommandRunner executes external commands (abstracted for testing).
type CommandRunner interface {
	Output(ctx context.Context, dir string, name string, args ...string) ([]byte, error)
	Run(ctx context.Context, dir string, stdout, stderr io.Writer, name string, args ...string) error
}

// ExecRunner executes commands via os/exec.
type ExecRunner struct{}

func (ExecRunner) Output(ctx context.Context, dir string, name string, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, name, args...)
	if dir != "" {
		cmd.Dir = dir
	}
	return cmd.Output()
}

func (ExecRunner) Run(ctx context.Context, dir string, stdout, stderr io.Writer, name string, args ...string) error {
	cmd := exec.CommandContext(ctx, name, args...)
	if dir != "" {
		cmd.Dir = dir
	}
	cmd.Stdout = stdout
	cmd.Stderr = stderr
	return cmd.Run()
}

// InputUpdate holds update check status for a single direct flake input.
type InputUpdate struct {
	Name            string `json:"name"`
	Owner           string `json:"owner,omitempty"`
	Repo            string `json:"repo,omitempty"`
	Ref             string `json:"ref,omitempty"`
	CurrentRev      string `json:"currentRev"`
	LatestRev       string `json:"latestRev,omitempty"`
	UpdateAvailable bool   `json:"updateAvailable"`
}

// SelfUpdate holds update check status for Stackpanel itself (nix profile or CLI binary).
type SelfUpdate struct {
	Source          string `json:"source"` // "nix-profile" or "binary"
	ElementName     string `json:"elementName,omitempty"`
	OriginalURL     string `json:"originalUrl,omitempty"`
	CurrentRev      string `json:"currentRev"`
	LatestRev       string `json:"latestRev,omitempty"`
	UpdateAvailable bool   `json:"updateAvailable"`
}

// CheckResult is the complete result of checking flake inputs and Stackpanel for updates.
type CheckResult struct {
	ProjectRoot          string        `json:"projectRoot,omitempty"`
	CheckedAt            time.Time     `json:"checkedAt"`
	Cached               bool          `json:"cached,omitempty"`
	FlakeLockFingerprint string        `json:"flakeLockFingerprint,omitempty"`
	SelfRevFingerprint   string        `json:"selfRevFingerprint,omitempty"`
	Self                 *SelfUpdate   `json:"self,omitempty"`
	FlakeInputs          []InputUpdate `json:"flakeInputs,omitempty"`
}

// HasUpdates reports whether Stackpanel itself or any flake input has an update available.
func (r *CheckResult) HasUpdates() bool {
	if r == nil {
		return false
	}
	if r.Self != nil && r.Self.UpdateAvailable {
		return true
	}
	for _, in := range r.FlakeInputs {
		if in.UpdateAvailable {
			return true
		}
	}
	return false
}

// OutdatedInputs returns all direct flake inputs that have updates available.
func (r *CheckResult) OutdatedInputs() []InputUpdate {
	if r == nil {
		return nil
	}
	var out []InputUpdate
	for _, in := range r.FlakeInputs {
		if in.UpdateAvailable {
			out = append(out, in)
		}
	}
	return out
}

// CheckOptions configures an update check invocation.
type CheckOptions struct {
	ProjectRoot  string
	BinaryCommit string // current CLI binary's GitCommit (fallback if not in nix profile)
	UseCache     bool
	ForceRefresh bool
	FlakeOnly    bool
	SelfOnly     bool
	FilterInputs []string // optional subset of flake input names
}

// Checker checks GitHub / nix profile / flake.lock for available updates.
type Checker struct {
	HTTPClient       *http.Client
	GitHubAPIBaseURL string
	Runner           CommandRunner
	CacheDir         string
	Interval         time.Duration
	Now              func() time.Time
}

// NewChecker returns a Checker with sensible production defaults.
func NewChecker() *Checker {
	interval := DefaultCheckInterval
	if raw := strings.TrimSpace(os.Getenv("STACKPANEL_UPDATE_CHECK_INTERVAL")); raw != "" {
		if d, err := time.ParseDuration(raw); err == nil && d >= 0 {
			interval = d
		}
	}
	return &Checker{
		HTTPClient:       &http.Client{Timeout: 5 * time.Second},
		GitHubAPIBaseURL: DefaultGitHubAPIBaseURL,
		Runner:           ExecRunner{},
		CacheDir:         DefaultCacheDir(),
		Interval:         interval,
		Now:              time.Now,
	}
}

// DefaultCacheDir returns the XDG cache directory for update-check state.
func DefaultCacheDir() string {
	if base := os.Getenv("XDG_CACHE_HOME"); base != "" {
		return filepath.Join(base, "stackpanel", "update-check")
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return filepath.Join(os.TempDir(), "stackpanel-update-check")
	}
	return filepath.Join(home, ".cache", "stackpanel", "update-check")
}

func (c *Checker) now() time.Time {
	if c.Now != nil {
		return c.Now()
	}
	return time.Now()
}

func (c *Checker) apiBase() string {
	if c.GitHubAPIBaseURL != "" {
		return strings.TrimRight(c.GitHubAPIBaseURL, "/")
	}
	return DefaultGitHubAPIBaseURL
}

func (c *Checker) httpClient() *http.Client {
	if c.HTTPClient != nil {
		return c.HTTPClient
	}
	return &http.Client{Timeout: 5 * time.Second}
}

func (c *Checker) runner() CommandRunner {
	if c.Runner != nil {
		return c.Runner
	}
	return ExecRunner{}
}

func (c *Checker) interval() time.Duration {
	if c.Interval > 0 {
		return c.Interval
	}
	return DefaultCheckInterval
}

func (c *Checker) cachePath(projectRoot string) string {
	key := projectRoot
	if key == "" {
		key = "__global__"
	}
	sum := sha256.Sum256([]byte(key))
	return filepath.Join(c.CacheDir, hex.EncodeToString(sum[:8])+".json")
}

// InvalidateCache removes the cached check result for projectRoot.
func (c *Checker) InvalidateCache(projectRoot string) {
	if c.CacheDir == "" {
		return
	}
	_ = os.Remove(c.cachePath(projectRoot))
}

func (c *Checker) readCache(projectRoot, lockFP, selfFP string) *CheckResult {
	if c.CacheDir == "" {
		return nil
	}
	data, err := os.ReadFile(c.cachePath(projectRoot))
	if err != nil {
		return nil
	}
	var cached CheckResult
	if err := json.Unmarshal(data, &cached); err != nil {
		return nil
	}
	if cached.FlakeLockFingerprint != lockFP || cached.SelfRevFingerprint != selfFP {
		return nil
	}
	if c.now().Sub(cached.CheckedAt) > c.interval() {
		return nil
	}
	cached.Cached = true
	return &cached
}

func (c *Checker) writeCache(projectRoot string, res *CheckResult) {
	if c.CacheDir == "" || res == nil {
		return
	}
	if err := os.MkdirAll(c.CacheDir, 0o700); err != nil {
		return
	}
	toSave := *res
	toSave.Cached = false
	data, err := json.MarshalIndent(&toSave, "", "  ")
	if err != nil {
		return
	}
	target := c.cachePath(projectRoot)
	tmp, err := os.CreateTemp(c.CacheDir, ".check-*")
	if err != nil {
		return
	}
	tmpName := tmp.Name()
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		_ = os.Remove(tmpName)
		return
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpName)
		return
	}
	_ = os.Rename(tmpName, target)
}

// Check inspects flake.lock and the installed Stackpanel CLI for updates.
// Network errors are tolerated gracefully: unreachable inputs are skipped
// instead of failing the whole check.
func (c *Checker) Check(ctx context.Context, opts CheckOptions) (*CheckResult, error) {
	lockFP := FlakeLockFingerprint(opts.ProjectRoot)

	var profileEl *ProfileElement
	if !opts.FlakeOnly {
		profileEl = c.detectStackpanelProfileElement(ctx)
	}

	selfFP := computeSelfFingerprint(profileEl, opts.BinaryCommit)

	canCache := opts.UseCache && !opts.ForceRefresh && !opts.FlakeOnly && !opts.SelfOnly && len(opts.FilterInputs) == 0
	if canCache {
		if cached := c.readCache(opts.ProjectRoot, lockFP, selfFP); cached != nil {
			return cached, nil
		}
	}

	result := &CheckResult{
		ProjectRoot:          opts.ProjectRoot,
		CheckedAt:            c.now().UTC(),
		FlakeLockFingerprint: lockFP,
		SelfRevFingerprint:   selfFP,
	}

	type fetchKey struct {
		owner string
		repo  string
		ref   string
	}

	needed := map[fetchKey]struct{}{}

	// 1. Collect direct flake inputs to check.
	var inputsToCheck []LockedInput
	hasStackpanelFlakeInput := false
	if opts.ProjectRoot != "" && !opts.SelfOnly {
		lock, err := LoadFlakeLock(opts.ProjectRoot)
		if err == nil && lock != nil {
			filterSet := map[string]bool{}
			for _, name := range opts.FilterInputs {
				filterSet[name] = true
			}
			for _, in := range lock.DirectInputs() {
				if in.Name == "stackpanel" {
					hasStackpanelFlakeInput = true
				}
				if len(filterSet) > 0 && !filterSet[in.Name] {
					continue
				}
				if in.Type != "github" || in.PinnedRev || in.Owner == "" || in.Repo == "" || in.Rev == "" {
					continue
				}
				inputsToCheck = append(inputsToCheck, in)
				needed[fetchKey{owner: in.Owner, repo: in.Repo, ref: in.Ref}] = struct{}{}
			}
		}
	} else if opts.ProjectRoot != "" && opts.SelfOnly {
		// In --self-only mode, still check the project's `stackpanel` flake input if present.
		lock, err := LoadFlakeLock(opts.ProjectRoot)
		if err == nil && lock != nil {
			for _, in := range lock.DirectInputs() {
				if in.Name != "stackpanel" {
					continue
				}
				hasStackpanelFlakeInput = true
				if in.Type == "github" && !in.PinnedRev && in.Owner != "" && in.Repo != "" && in.Rev != "" {
					inputsToCheck = append(inputsToCheck, in)
					needed[fetchKey{owner: in.Owner, repo: in.Repo, ref: in.Ref}] = struct{}{}
				}
			}
		}
	}

	// 2. Collect Stackpanel CLI self-update check target.
	var selfKey *fetchKey
	var selfCurrentRev string
	var selfSource string
	var selfElementName string
	var selfOriginalURL string

	if !opts.FlakeOnly {
		if profileEl != nil {
			rev := ExtractRevFromFlakeURL(profileEl.URL)
			src, ok := ParseGitHubSource(profileEl.OriginalURL)
			if !ok {
				src = GitHubSource{Owner: DefaultStackpanelOwner, Repo: DefaultStackpanelRepo}
				ok = !strings.HasPrefix(profileEl.OriginalURL, "path:")
			}
			if ok && rev != "" {
				k := fetchKey{owner: src.Owner, repo: src.Repo, ref: src.Ref}
				selfKey = &k
				selfCurrentRev = rev
				selfSource = "nix-profile"
				selfElementName = profileEl.Target
				selfOriginalURL = profileEl.OriginalURL
				needed[k] = struct{}{}
			}
		} else if !hasStackpanelFlakeInput && hexSHA40Re.MatchString(opts.BinaryCommit) {
			k := fetchKey{owner: DefaultStackpanelOwner, repo: DefaultStackpanelRepo}
			selfKey = &k
			selfCurrentRev = opts.BinaryCommit
			selfSource = "binary"
			needed[k] = struct{}{}
		}
	}

	// 3. Fetch latest commit SHAs concurrently (deduplicated, bounded concurrency).
	latestByKey := map[fetchKey]string{}
	if len(needed) > 0 {
		var mu sync.Mutex
		var wg sync.WaitGroup
		sem := make(chan struct{}, 6)

		for k := range needed {
			k := k
			wg.Add(1)
			go func() {
				defer wg.Done()
				select {
				case sem <- struct{}{}:
					defer func() { <-sem }()
				case <-ctx.Done():
					return
				}
				sha, err := c.fetchLatestCommitSHA(ctx, k.owner, k.repo, k.ref)
				if err != nil || sha == "" {
					return
				}
				mu.Lock()
				latestByKey[k] = sha
				mu.Unlock()
			}()
		}
		wg.Wait()
	}

	// 4. Populate results.
	for _, in := range inputsToCheck {
		k := fetchKey{owner: in.Owner, repo: in.Repo, ref: in.Ref}
		latest := latestByKey[k]
		result.FlakeInputs = append(result.FlakeInputs, InputUpdate{
			Name:            in.Name,
			Owner:           in.Owner,
			Repo:            in.Repo,
			Ref:             in.Ref,
			CurrentRev:      in.Rev,
			LatestRev:       latest,
			UpdateAvailable: latest != "" && !strings.EqualFold(latest, in.Rev),
		})
	}

	if selfKey != nil {
		latest := latestByKey[*selfKey]
		result.Self = &SelfUpdate{
			Source:          selfSource,
			ElementName:     selfElementName,
			OriginalURL:     selfOriginalURL,
			CurrentRev:      selfCurrentRev,
			LatestRev:       latest,
			UpdateAvailable: latest != "" && !strings.EqualFold(latest, selfCurrentRev),
		}
	}

	if canCache && (len(latestByKey) > 0 || len(needed) == 0) {
		c.writeCache(opts.ProjectRoot, result)
	}

	return result, nil
}

func computeSelfFingerprint(profileEl *ProfileElement, binaryCommit string) string {
	if profileEl != nil {
		return "profile:" + profileEl.Target + ":" + ExtractRevFromFlakeURL(profileEl.URL) + ":" + strings.Join(profileEl.StorePaths, ",")
	}
	return "bin:" + binaryCommit
}

func (c *Checker) detectStackpanelProfileElement(ctx context.Context) *ProfileElement {
	out, err := c.runner().Output(ctx, "", "nix", "--extra-experimental-features", "nix-command flakes", "profile", "list", "--json")
	if err != nil {
		return nil
	}
	elements, err := ParseNixProfileList(out)
	if err != nil {
		return nil
	}
	return FindStackpanelElement(elements)
}

func (c *Checker) fetchLatestCommitSHA(ctx context.Context, owner, repo, ref string) (string, error) {
	targetRef := ref
	if targetRef == "" {
		targetRef = "HEAD"
	}
	endpoint := fmt.Sprintf(
		"%s/repos/%s/%s/commits/%s",
		c.apiBase(),
		url.PathEscape(owner),
		url.PathEscape(repo),
		url.PathEscape(targetRef),
	)

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("Accept", "application/vnd.github.sha")
	req.Header.Set("User-Agent", "stackpanel-cli")
	if token := githubAuthToken(); token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}

	resp, err := c.httpClient().Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("github api HTTP %d", resp.StatusCode)
	}

	body, err := io.ReadAll(io.LimitReader(resp.Body, 4096))
	if err != nil {
		return "", err
	}

	sha := strings.TrimSpace(string(body))
	if hexSHA40Re.MatchString(sha) {
		return sha, nil
	}

	// Fallback in case the endpoint returned JSON {"sha": "..."} instead of plain text.
	var payload struct {
		SHA string `json:"sha"`
	}
	if err := json.Unmarshal(body, &payload); err == nil && hexSHA40Re.MatchString(payload.SHA) {
		return payload.SHA, nil
	}

	return "", fmt.Errorf("unexpected commit SHA response")
}

func githubAuthToken() string {
	if tok := strings.TrimSpace(os.Getenv("GITHUB_TOKEN")); tok != "" {
		return tok
	}
	return strings.TrimSpace(os.Getenv("GH_TOKEN"))
}

// FormatNotice renders a concise, single-line update notification suitable for
// direnv / shell hooks. Returns "" when everything is up to date.
func FormatNotice(res *CheckResult) string {
	if res == nil || !res.HasUpdates() {
		return ""
	}

	stackpanelUpdated := false
	var spCurrent, spLatest string

	if res.Self != nil && res.Self.UpdateAvailable {
		stackpanelUpdated = true
		spCurrent = res.Self.CurrentRev
		spLatest = res.Self.LatestRev
	}

	var otherInputs []InputUpdate
	for _, in := range res.FlakeInputs {
		if !in.UpdateAvailable {
			continue
		}
		if in.Name == "stackpanel" {
			if !stackpanelUpdated {
				stackpanelUpdated = true
				spCurrent = in.CurrentRev
				spLatest = in.LatestRev
			}
			continue
		}
		otherInputs = append(otherInputs, in)
	}

	sort.Slice(otherInputs, func(i, j int) bool {
		return otherInputs[i].Name < otherInputs[j].Name
	})

	switch {
	case stackpanelUpdated && len(otherInputs) > 0:
		revNote := formatRevTransition(spCurrent, spLatest)
		noun := "flake inputs"
		if len(otherInputs) == 1 {
			noun = "flake input"
		}
		return fmt.Sprintf(
			"Stackpanel update available%s and %d %s can be updated (%s). Run `stack update` to update.",
			revNote,
			len(otherInputs),
			noun,
			summarizeInputNames(otherInputs, 3),
		)

	case stackpanelUpdated:
		return fmt.Sprintf(
			"Stackpanel update available%s. Run `stack update` to update.",
			formatRevTransition(spCurrent, spLatest),
		)

	case len(otherInputs) == 1:
		in := otherInputs[0]
		return fmt.Sprintf(
			"Flake input update available: %s%s. Run `stack update` to update.",
			in.Name,
			formatRevTransition(in.CurrentRev, in.LatestRev),
		)

	default:
		return fmt.Sprintf(
			"%d flake input updates available (%s). Run `stack update` to update.",
			len(otherInputs),
			summarizeInputNames(otherInputs, 3),
		)
	}
}

func formatRevTransition(oldRev, newRev string) string {
	if oldRev == "" || newRev == "" {
		return ""
	}
	return fmt.Sprintf(" (%s → %s)", ShortRev(oldRev), ShortRev(newRev))
}

func summarizeInputNames(inputs []InputUpdate, maxShown int) string {
	names := make([]string, 0, len(inputs))
	for _, in := range inputs {
		names = append(names, in.Name)
	}
	if len(names) <= maxShown {
		return strings.Join(names, ", ")
	}
	shown := strings.Join(names[:maxShown], ", ")
	return fmt.Sprintf("%s, and %d more", shown, len(names)-maxShown)
}
