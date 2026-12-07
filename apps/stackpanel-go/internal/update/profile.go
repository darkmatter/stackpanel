package update

import (
	"encoding/json"
	"fmt"
	"net/url"
	"path"
	"regexp"
	"strconv"
	"strings"
)

var (
	hexSHA40Re     = regexp.MustCompile(`^[0-9a-fA-F]{40}$`)
	flakeHubRevRe  = regexp.MustCompile(`(?:\+|%2B)rev-([0-9a-fA-F]{40})`)
	flakeHubRepoRe = regexp.MustCompile(`^https?://(?:api\.)?flakehub\.com/f/(?:pinned/)?([^/]+)/([^/]+)/`)
)

// ProfileElement describes an installed package entry from `nix profile list --json`.
type ProfileElement struct {
	// Target is the identifier to pass to `nix profile upgrade <Target>`:
	// the element name in Nix v3 profiles, or the numeric index in Nix v2.
	Target      string   `json:"target"`
	Name        string   `json:"name,omitempty"`
	Active      bool     `json:"active"`
	AttrPath    string   `json:"attrPath,omitempty"`
	OriginalURL string   `json:"originalUrl,omitempty"`
	URL         string   `json:"url,omitempty"`
	StorePaths  []string `json:"storePaths,omitempty"`
}

// GitHubSource identifies a GitHub repository and optional git ref.
type GitHubSource struct {
	Owner string
	Repo  string
	Ref   string
}

type rawProfileList struct {
	Elements json.RawMessage `json:"elements"`
	Version  int             `json:"version"`
}

type rawProfileElement struct {
	Active      bool     `json:"active"`
	AttrPath    string   `json:"attrPath"`
	OriginalURL string   `json:"originalUrl"`
	URL         string   `json:"url"`
	StorePaths  []string `json:"storePaths"`
}

// ParseNixProfileList parses JSON output from `nix profile list --json`.
// Supports both Nix v3 (map[name]element) and Nix v2 ([]element) formats.
func ParseNixProfileList(data []byte) ([]ProfileElement, error) {
	trimmed := strings.TrimSpace(string(data))
	if trimmed == "" {
		return nil, nil
	}

	var raw rawProfileList
	if err := json.Unmarshal(data, &raw); err != nil {
		return nil, fmt.Errorf("parse nix profile list: %w", err)
	}
	if len(raw.Elements) == 0 || string(raw.Elements) == "null" {
		return nil, nil
	}

	// Nix v3: elements is a JSON object keyed by element name.
	var byName map[string]rawProfileElement
	if err := json.Unmarshal(raw.Elements, &byName); err == nil {
		out := make([]ProfileElement, 0, len(byName))
		for name, el := range byName {
			out = append(out, ProfileElement{
				Target:      name,
				Name:        name,
				Active:      el.Active,
				AttrPath:    el.AttrPath,
				OriginalURL: el.OriginalURL,
				URL:         el.URL,
				StorePaths:  el.StorePaths,
			})
		}
		return out, nil
	}

	// Nix v2: elements is a JSON array addressed by 0-based index.
	var byIndex []rawProfileElement
	if err := json.Unmarshal(raw.Elements, &byIndex); err == nil {
		out := make([]ProfileElement, 0, len(byIndex))
		for i, el := range byIndex {
			out = append(out, ProfileElement{
				Target:      strconv.Itoa(i),
				Active:      el.Active,
				AttrPath:    el.AttrPath,
				OriginalURL: el.OriginalURL,
				URL:         el.URL,
				StorePaths:  el.StorePaths,
			})
		}
		return out, nil
	}

	return nil, fmt.Errorf("unrecognized nix profile elements format")
}

// FindStackpanelElement returns the first active nix profile element that
// installs Stackpanel, or nil if Stackpanel is not in the user's nix profile.
func FindStackpanelElement(elements []ProfileElement) *ProfileElement {
	for i := range elements {
		el := &elements[i]
		if !el.Active {
			continue
		}
		if isStackpanelProfileElement(*el) {
			return el
		}
	}
	return nil
}

func isStackpanelProfileElement(el ProfileElement) bool {
	lowerName := strings.ToLower(el.Name)
	if lowerName == "stackpanel" || lowerName == "stackpanel-cli" {
		return true
	}

	for _, candidate := range []string{el.OriginalURL, el.URL} {
		lower := strings.ToLower(candidate)
		if strings.Contains(lower, "darkmatter/stackpanel") {
			return true
		}
	}

	lowerAttr := strings.ToLower(el.AttrPath)
	if strings.HasSuffix(lowerAttr, ".stackpanel-cli") || strings.HasSuffix(lowerAttr, ".stackpanel") {
		return true
	}

	for _, sp := range el.StorePaths {
		base := strings.ToLower(path.Base(sp))
		// Store paths look like "<32-char-hash>-stackpanel-0.1.0" or "<hash>-stackpanel-cli-0.1.0".
		if idx := strings.IndexByte(base, '-'); idx >= 0 {
			pkg := base[idx+1:]
			if strings.HasPrefix(pkg, "stackpanel-") || pkg == "stackpanel" {
				return true
			}
		}
	}

	return false
}

// ExtractRevFromFlakeURL extracts a locked 40-character git commit hash from
// a Nix flake URL (github:owner/repo/<rev>, ?rev=<rev>, or FlakeHub pinned URL).
func ExtractRevFromFlakeURL(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}

	if m := flakeHubRevRe.FindStringSubmatch(raw); len(m) == 2 {
		return m[1]
	}

	u, err := url.Parse(raw)
	if err != nil {
		return ""
	}
	if rev := u.Query().Get("rev"); hexSHA40Re.MatchString(rev) {
		return rev
	}

	if u.Scheme == "github" {
		parts := strings.Split(strings.TrimPrefix(u.Opaque, "/"), "/")
		if len(parts) >= 3 && hexSHA40Re.MatchString(parts[2]) {
			return parts[2]
		}
	}

	return ""
}

// ParseGitHubSource extracts (owner, repo, optional ref) from a flake URL such
// as "github:darkmatter/stackpanel", "github:darkmatter/stackpanel/main",
// "https://flakehub.com/f/darkmatter/stackpanel/...", or git+https GitHub URLs.
// Returns (source, false) for local paths or explicitly rev-pinned URLs.
func ParseGitHubSource(raw string) (GitHubSource, bool) {
	raw = strings.TrimSpace(raw)
	if raw == "" || strings.HasPrefix(raw, "path:") {
		return GitHubSource{}, false
	}

	if m := flakeHubRepoRe.FindStringSubmatch(raw); len(m) == 3 {
		return GitHubSource{Owner: m[1], Repo: m[2]}, true
	}

	u, err := url.Parse(raw)
	if err != nil {
		return GitHubSource{}, false
	}

	if u.Query().Get("rev") != "" {
		// Explicitly pinned to a commit rev.
		return GitHubSource{}, false
	}

	if u.Scheme == "github" {
		parts := strings.Split(strings.TrimPrefix(u.Opaque, "/"), "/")
		if len(parts) < 2 || parts[0] == "" || parts[1] == "" {
			return GitHubSource{}, false
		}
		src := GitHubSource{
			Owner: parts[0],
			Repo:  parts[1],
			Ref:   u.Query().Get("ref"),
		}
		if len(parts) >= 3 && parts[2] != "" {
			if hexSHA40Re.MatchString(parts[2]) {
				// Explicitly pinned to a commit rev.
				return GitHubSource{}, false
			}
			src.Ref = strings.Join(parts[2:], "/")
		}
		return src, true
	}

	if (u.Scheme == "git+https" || u.Scheme == "https") && strings.EqualFold(u.Host, "github.com") {
		parts := strings.Split(strings.Trim(u.Path, "/"), "/")
		if len(parts) >= 2 {
			repo := strings.TrimSuffix(parts[1], ".git")
			return GitHubSource{
				Owner: parts[0],
				Repo:  repo,
				Ref:   u.Query().Get("ref"),
			}, true
		}
	}

	return GitHubSource{}, false
}
