// Package repomatch evaluates declarative module/option matchers against a
// repository profile detected by an agent. The agent produces structured facts;
// matching itself is deterministic.
package repomatch

import (
	"slices"
	"strings"
)

// Profile holds structured repository attributes observed during onboarding.
type Profile struct {
	Languages  []string `json:"languages,omitempty"`
	Frameworks []string `json:"frameworks,omitempty"`
	Tools      []string `json:"tools,omitempty"`
	Services   []string `json:"services,omitempty"`
	Deployment []string `json:"deployment,omitempty"`
}

// IsEmpty reports whether the profile has no detected values.
func (p Profile) IsEmpty() bool {
	return len(p.Languages) == 0 &&
		len(p.Frameworks) == 0 &&
		len(p.Tools) == 0 &&
		len(p.Services) == 0 &&
		len(p.Deployment) == 0
}

// Matcher declares which repository profile attributes make an option, addon,
// or extension module relevant. Values within each list are OR'd; non-empty
// fields across dimensions are AND'd. An empty Matcher never matches.
type Matcher struct {
	Languages  []string `json:"languages,omitempty"`
	Frameworks []string `json:"frameworks,omitempty"`
	Tools      []string `json:"tools,omitempty"`
	Services   []string `json:"services,omitempty"`
	Deployment []string `json:"deployment,omitempty"`
}

// IsEmpty reports whether no matcher dimensions are specified.
func (m Matcher) IsEmpty() bool {
	return len(m.Languages) == 0 &&
		len(m.Frameworks) == 0 &&
		len(m.Tools) == 0 &&
		len(m.Services) == 0 &&
		len(m.Deployment) == 0
}

// Recommendation records a deterministically matched module or addon.
type Recommendation struct {
	ID             string   `json:"id"`
	Kind           string   `json:"kind"` // "module" or "addon"
	Name           string   `json:"name,omitempty"`
	Description    string   `json:"description,omitempty"`
	FlakeURL       string   `json:"flakeUrl,omitempty"`
	FlakePath      string   `json:"flakePath,omitempty"`
	FollowsNixpkgs bool     `json:"followsNixpkgs,omitempty"`
	Reasons        []string `json:"reasons"`
}

var aliases = map[string]string{
	"typescript": "ts",
	"javascript": "js",
	"python":     "py",
	"python3":    "py",
	"golang":     "go",
	"rs":         "rust",
	"rb":         "ruby",
	"kt":         "kotlin",
	"hs":         "haskell",
	"ex":         "elixir",
	"exs":        "elixir",
	"pl":         "perl",
	"ml":         "ocaml",
	"sml":        "standardml",
	"c++":        "cplusplus",
	"cpp":        "cplusplus",
	"cxx":        "cplusplus",
	"c#":         "dotnet",
	"csharp":     "dotnet",
	".net":       "dotnet",
	"sh":         "shell",
	"bash":       "shell",
	"zsh":        "shell",
	"next":       "nextjs",
	"next.js":    "nextjs",
	"nuxt.js":    "nuxt",
	"react.js":   "react",
	"postgresql": "postgres",
	"pg":         "postgres",
	"fly.io":     "fly",
	"tf":         "terraform",
	"tofu":       "opentofu",
	"k8s":        "kubernetes",
	"tex":        "texlive",
	"latex":      "texlive",
}

// Canonicalize normalizes a token so authors and agents can use common aliases
// (e.g. "ts"/"typescript", "py"/"python") interchangeably.
func Canonicalize(raw string) string {
	key := strings.ToLower(strings.TrimSpace(raw))
	if key == "" {
		return ""
	}
	if canonical, ok := aliases[key]; ok {
		return canonical
	}
	return key
}

// NormalizeProfile returns a copy of p with canonicalized, deduplicated,
// sorted values in each dimension.
func NormalizeProfile(p Profile) Profile {
	return Profile{
		Languages:  normalizeList(p.Languages),
		Frameworks: normalizeList(p.Frameworks),
		Tools:      normalizeList(p.Tools),
		Services:   normalizeList(p.Services),
		Deployment: normalizeList(p.Deployment),
	}
}

// Evaluate checks m against p deterministically. Each non-empty dimension in m
// must share at least one canonical token with p. Returned reasons are sorted.
func Evaluate(m Matcher, p Profile) (bool, []string) {
	if m.IsEmpty() {
		return false, nil
	}
	dimensions := []struct {
		label string
		want  []string
		have  []string
	}{
		{"language", m.Languages, p.Languages},
		{"framework", m.Frameworks, p.Frameworks},
		{"tool", m.Tools, p.Tools},
		{"service", m.Services, p.Services},
		{"deployment", m.Deployment, p.Deployment},
	}
	var reasons []string
	for _, dim := range dimensions {
		if len(dim.want) == 0 {
			continue
		}
		hits := intersect(dim.want, dim.have)
		if len(hits) == 0 {
			return false, nil
		}
		for _, hit := range hits {
			reasons = append(reasons, dim.label+":"+hit)
		}
	}
	slices.Sort(reasons)
	return true, reasons
}

func normalizeList(items []string) []string {
	if len(items) == 0 {
		return nil
	}
	seen := make(map[string]bool, len(items))
	out := make([]string, 0, len(items))
	for _, item := range items {
		c := Canonicalize(item)
		if c == "" || seen[c] {
			continue
		}
		seen[c] = true
		out = append(out, c)
	}
	slices.Sort(out)
	return out
}

func intersect(want, have []string) []string {
	haveSet := make(map[string]bool, len(have))
	for _, item := range have {
		if c := Canonicalize(item); c != "" {
			haveSet[c] = true
		}
	}
	seen := make(map[string]bool)
	var hits []string
	for _, item := range want {
		c := Canonicalize(item)
		if c != "" && haveSet[c] && !seen[c] {
			seen[c] = true
			hits = append(hits, c)
		}
	}
	slices.Sort(hits)
	return hits
}
