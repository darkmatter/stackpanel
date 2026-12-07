// Package update implements update detection and application for Nix flake
// inputs and the Stackpanel CLI itself.
package update

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
)

// FlakeLock mirrors the JSON schema of Nix's flake.lock file (v7).
type FlakeLock struct {
	Nodes   map[string]FlakeLockNode `json:"nodes"`
	Root    string                   `json:"root"`
	Version int                      `json:"version"`
}

// FlakeLockNode represents one entry in flake.lock's nodes map.
type FlakeLockNode struct {
	Inputs   map[string]json.RawMessage `json:"inputs,omitempty"`
	Locked   *FlakeLockRef              `json:"locked,omitempty"`
	Original *FlakeLockRef              `json:"original,omitempty"`
}

// FlakeLockRef represents either the "locked" or "original" reference of a node.
type FlakeLockRef struct {
	Type         string `json:"type"`
	Owner        string `json:"owner,omitempty"`
	Repo         string `json:"repo,omitempty"`
	Ref          string `json:"ref,omitempty"`
	Rev          string `json:"rev,omitempty"`
	URL          string `json:"url,omitempty"`
	Dir          string `json:"dir,omitempty"`
	Host         string `json:"host,omitempty"`
	NarHash      string `json:"narHash,omitempty"`
	LastModified int64  `json:"lastModified,omitempty"`
}

// LockedInput summarizes a direct root flake input from flake.lock.
type LockedInput struct {
	Name         string
	NodeKey      string
	Type         string
	Owner        string
	Repo         string
	Ref          string
	Rev          string
	URL          string
	PinnedRev    bool // true when original.rev is explicitly pinned in flake.nix
	LastModified int64
}

// InputDiff describes a single direct input change between two flake.lock snapshots.
type InputDiff struct {
	Name   string `json:"name"`
	OldRev string `json:"oldRev,omitempty"`
	NewRev string `json:"newRev,omitempty"`
	Added  bool   `json:"added,omitempty"`
}

// ParseFlakeLock parses raw flake.lock JSON bytes.
func ParseFlakeLock(data []byte) (*FlakeLock, error) {
	var lock FlakeLock
	if err := json.Unmarshal(data, &lock); err != nil {
		return nil, fmt.Errorf("parse flake.lock: %w", err)
	}
	if lock.Root == "" {
		lock.Root = "root"
	}
	return &lock, nil
}

// LoadFlakeLock reads and parses <projectRoot>/flake.lock.
// Returns (nil, nil) if flake.lock does not exist.
func LoadFlakeLock(projectRoot string) (*FlakeLock, error) {
	path := filepath.Join(projectRoot, "flake.lock")
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, fmt.Errorf("read %s: %w", path, err)
	}
	return ParseFlakeLock(data)
}

// FlakeLockFingerprint returns a hex SHA-256 digest of <projectRoot>/flake.lock,
// or "" if the file does not exist.
func FlakeLockFingerprint(projectRoot string) string {
	if projectRoot == "" {
		return ""
	}
	data, err := os.ReadFile(filepath.Join(projectRoot, "flake.lock"))
	if err != nil {
		return ""
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// DirectInputs returns the sorted list of direct inputs declared on the root node.
// Follows-only entries (JSON arrays like ["nixpkgs"]) are skipped because they
// alias another input rather than owning their own locked source.
func (l *FlakeLock) DirectInputs() []LockedInput {
	if l == nil {
		return nil
	}
	rootNode, ok := l.Nodes[l.Root]
	if !ok {
		return nil
	}

	names := make([]string, 0, len(rootNode.Inputs))
	for name := range rootNode.Inputs {
		names = append(names, name)
	}
	sort.Strings(names)

	var out []LockedInput
	for _, name := range names {
		raw := rootNode.Inputs[name]
		var nodeKey string
		if err := json.Unmarshal(raw, &nodeKey); err != nil {
			// Array form (follows alias) — skip.
			continue
		}
		node, ok := l.Nodes[nodeKey]
		if !ok || node.Locked == nil {
			continue
		}

		item := LockedInput{
			Name:         name,
			NodeKey:      nodeKey,
			Type:         node.Locked.Type,
			Owner:        node.Locked.Owner,
			Repo:         node.Locked.Repo,
			Rev:          node.Locked.Rev,
			URL:          node.Locked.URL,
			LastModified: node.Locked.LastModified,
		}
		if node.Original != nil {
			if item.Owner == "" {
				item.Owner = node.Original.Owner
			}
			if item.Repo == "" {
				item.Repo = node.Original.Repo
			}
			if item.URL == "" {
				item.URL = node.Original.URL
			}
			item.Ref = node.Original.Ref
			item.PinnedRev = node.Original.Rev != ""
		}
		out = append(out, item)
	}

	return out
}

// HasDirectInput reports whether the root flake declares a direct input with name.
func (l *FlakeLock) HasDirectInput(name string) bool {
	if l == nil {
		return false
	}
	rootNode, ok := l.Nodes[l.Root]
	if !ok {
		return false
	}
	_, exists := rootNode.Inputs[name]
	return exists
}

// DiffFlakeLocks compares direct root inputs between before and after lockfiles
// and returns every input that was added or changed revision/hash.
func DiffFlakeLocks(before, after *FlakeLock) []InputDiff {
	beforeMap := map[string]LockedInput{}
	for _, in := range before.DirectInputs() {
		beforeMap[in.Name] = in
	}

	var diffs []InputDiff
	for _, cur := range after.DirectInputs() {
		prev, existed := beforeMap[cur.Name]
		if !existed {
			diffs = append(diffs, InputDiff{
				Name:   cur.Name,
				NewRev: cur.Rev,
				Added:  true,
			})
			continue
		}
		if prev.Rev != cur.Rev || (cur.Rev == "" && prev.LastModified != cur.LastModified) {
			diffs = append(diffs, InputDiff{
				Name:   cur.Name,
				OldRev: prev.Rev,
				NewRev: cur.Rev,
			})
		}
	}

	return diffs
}

// ShortRev returns a compact 7-character git revision for human display.
func ShortRev(rev string) string {
	if len(rev) > 7 {
		return rev[:7]
	}
	return rev
}
