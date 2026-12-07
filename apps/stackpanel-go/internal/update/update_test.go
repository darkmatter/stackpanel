package update

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

const sampleFlakeLock = `{
  "nodes": {
    "nixpkgs": {
      "locked": {
        "lastModified": 1700000000,
        "owner": "NixOS",
        "repo": "nixpkgs",
        "rev": "1111111111111111111111111111111111111111",
        "type": "github"
      },
      "original": {
        "owner": "NixOS",
        "ref": "nixpkgs-unstable",
        "repo": "nixpkgs",
        "type": "github"
      }
    },
    "stackpanel": {
      "locked": {
        "lastModified": 1700000001,
        "owner": "darkmatter",
        "repo": "stackpanel",
        "rev": "2222222222222222222222222222222222222222",
        "type": "github"
      },
      "original": {
        "owner": "darkmatter",
        "repo": "stackpanel",
        "type": "github"
      }
    },
    "pinned": {
      "locked": {
        "lastModified": 1700000002,
        "owner": "example",
        "repo": "pinned",
        "rev": "3333333333333333333333333333333333333333",
        "type": "github"
      },
      "original": {
        "owner": "example",
        "repo": "pinned",
        "rev": "3333333333333333333333333333333333333333",
        "type": "github"
      }
    },
    "mod-a": {
      "locked": {
        "lastModified": 1700000003,
        "owner": "darkmatter",
        "repo": "stackpanel-registry",
        "rev": "4444444444444444444444444444444444444444",
        "type": "github"
      },
      "original": {
        "dir": "modules/a",
        "owner": "darkmatter",
        "repo": "stackpanel-registry",
        "type": "github"
      }
    },
    "mod-b": {
      "locked": {
        "lastModified": 1700000003,
        "owner": "darkmatter",
        "repo": "stackpanel-registry",
        "rev": "4444444444444444444444444444444444444444",
        "type": "github"
      },
      "original": {
        "dir": "modules/b",
        "owner": "darkmatter",
        "repo": "stackpanel-registry",
        "type": "github"
      }
    },
    "transitive-only": {
      "locked": {
        "owner": "someone",
        "repo": "dep",
        "rev": "9999999999999999999999999999999999999999",
        "type": "github"
      },
      "original": {
        "owner": "someone",
        "repo": "dep",
        "type": "github"
      }
    },
    "root": {
      "inputs": {
        "alias-follows": ["nixpkgs"],
        "mod-a": "mod-a",
        "mod-b": "mod-b",
        "nixpkgs": "nixpkgs",
        "pinned": "pinned",
        "stackpanel": "stackpanel"
      }
    }
  },
  "root": "root",
  "version": 7
}`

type fakeRunner struct {
	profileJSON string
	calls       [][]string
	onRun       func(dir string, name string, args ...string) error
}

func (f *fakeRunner) Output(_ context.Context, _ string, name string, args ...string) ([]byte, error) {
	f.calls = append(f.calls, append([]string{name}, args...))
	if f.profileJSON == "" {
		return nil, errors.New("no nix profile")
	}
	return []byte(f.profileJSON), nil
}

func (f *fakeRunner) Run(_ context.Context, dir string, _, _ io.Writer, name string, args ...string) error {
	f.calls = append(f.calls, append([]string{name}, args...))
	if f.onRun != nil {
		return f.onRun(dir, name, args...)
	}
	return nil
}

func TestParseFlakeLockAndDiff(t *testing.T) {
	before, err := ParseFlakeLock([]byte(sampleFlakeLock))
	if err != nil {
		t.Fatalf("ParseFlakeLock: %v", err)
	}

	inputs := before.DirectInputs()
	if len(inputs) != 5 {
		t.Fatalf("expected 5 direct inputs (excluding follows array & transitive), got %d: %+v", len(inputs), inputs)
	}

	var pinnedFound bool
	for _, in := range inputs {
		if in.Name == "pinned" {
			pinnedFound = true
			if !in.PinnedRev {
				t.Errorf("expected pinned input to have PinnedRev=true")
			}
		}
		if in.Name == "nixpkgs" && in.Ref != "nixpkgs-unstable" {
			t.Errorf("expected nixpkgs ref nixpkgs-unstable, got %q", in.Ref)
		}
	}
	if !pinnedFound {
		t.Fatalf("expected pinned input in DirectInputs")
	}

	updatedJSON := strings.ReplaceAll(
		sampleFlakeLock,
		"2222222222222222222222222222222222222222",
		"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
	)
	after, err := ParseFlakeLock([]byte(updatedJSON))
	if err != nil {
		t.Fatalf("ParseFlakeLock updated: %v", err)
	}

	diffs := DiffFlakeLocks(before, after)
	if len(diffs) != 1 {
		t.Fatalf("expected 1 diff, got %d: %+v", len(diffs), diffs)
	}
	if diffs[0].Name != "stackpanel" || diffs[0].OldRev != "2222222222222222222222222222222222222222" ||
		diffs[0].NewRev != "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa" {
		t.Errorf("unexpected diff: %+v", diffs[0])
	}
}

func TestParseNixProfileListV3AndV2(t *testing.T) {
	v3 := `{
	  "elements": {
	    "jq": {
	      "active": true,
	      "attrPath": "legacyPackages.x86_64-linux.jq",
	      "originalUrl": "flake:nixpkgs",
	      "storePaths": ["/nix/store/aaa-jq-1.7"],
	      "url": "path:/nix/store/bbb-source"
	    },
	    "stackpanel": {
	      "active": true,
	      "attrPath": "packages.x86_64-linux.default",
	      "originalUrl": "github:darkmatter/stackpanel",
	      "storePaths": ["/nix/store/ccc-stackpanel-0.1.0"],
	      "url": "github:darkmatter/stackpanel/3c58edf17d676db629faf4419d1057c47239e508"
	    }
	  },
	  "version": 3
	}`

	els, err := ParseNixProfileList([]byte(v3))
	if err != nil {
		t.Fatalf("ParseNixProfileList v3: %v", err)
	}
	sp := FindStackpanelElement(els)
	if sp == nil {
		t.Fatalf("expected to find stackpanel in v3 profile")
	}
	if sp.Target != "stackpanel" {
		t.Errorf("expected target stackpanel, got %q", sp.Target)
	}
	if rev := ExtractRevFromFlakeURL(sp.URL); rev != "3c58edf17d676db629faf4419d1057c47239e508" {
		t.Errorf("unexpected rev: %q", rev)
	}

	v2 := `{
	  "elements": [
	    {
	      "active": true,
	      "attrPath": "packages.x86_64-linux.stackpanel-cli",
	      "originalUrl": "github:darkmatter/stackpanel/main",
	      "storePaths": ["/nix/store/ddd-stackpanel-0.1.0"],
	      "url": "github:darkmatter/stackpanel/abcdef0123456789abcdef0123456789abcdef01"
	    }
	  ],
	  "version": 2
	}`
	els2, err := ParseNixProfileList([]byte(v2))
	if err != nil {
		t.Fatalf("ParseNixProfileList v2: %v", err)
	}
	sp2 := FindStackpanelElement(els2)
	if sp2 == nil || sp2.Target != "0" {
		t.Fatalf("expected target 0 in v2 profile, got %+v", sp2)
	}
	src, ok := ParseGitHubSource(sp2.OriginalURL)
	if !ok || src.Owner != "darkmatter" || src.Repo != "stackpanel" || src.Ref != "main" {
		t.Errorf("unexpected ParseGitHubSource: %+v, ok=%v", src, ok)
	}
}

func TestExtractRevAndParseGitHubSource(t *testing.T) {
	fhURL := "https://api.flakehub.com/f/pinned/darkmatter/stackpanel/0.1.100%2Brev-7a0f122f5090cf4c2ade2a13a0e229d4e19ba71f/01a10fba/source.tar.gz"
	if got := ExtractRevFromFlakeURL(fhURL); got != "7a0f122f5090cf4c2ade2a13a0e229d4e19ba71f" {
		t.Errorf("FlakeHub rev = %q", got)
	}
	if src, ok := ParseGitHubSource("https://flakehub.com/f/darkmatter/stackpanel/0.1.*"); !ok || src.Owner != "darkmatter" || src.Repo != "stackpanel" {
		t.Errorf("FlakeHub ParseGitHubSource = %+v, %v", src, ok)
	}
	if _, ok := ParseGitHubSource("github:darkmatter/stackpanel/3c58edf17d676db629faf4419d1057c47239e508"); ok {
		t.Errorf("expected rev-pinned github URL to return ok=false")
	}
	if _, ok := ParseGitHubSource("path:/home/user/stackpanel"); ok {
		t.Errorf("expected path: URL to return ok=false")
	}
}

func TestCheckerDeduplicationCacheAndInvalidation(t *testing.T) {
	projectRoot := t.TempDir()
	lockPath := filepath.Join(projectRoot, "flake.lock")
	if err := os.WriteFile(lockPath, []byte(sampleFlakeLock), 0o644); err != nil {
		t.Fatal(err)
	}

	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		switch r.URL.Path {
		case "/repos/NixOS/nixpkgs/commits/nixpkgs-unstable":
			_, _ = w.Write([]byte("1111111111111111111111111111111111111111\n")) // up to date
		case "/repos/darkmatter/stackpanel/commits/HEAD":
			_, _ = w.Write([]byte("aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa\n")) // newer
		case "/repos/darkmatter/stackpanel-registry/commits/HEAD":
			_, _ = w.Write([]byte("bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb\n")) // newer (shared by mod-a & mod-b)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	now := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
	runner := &fakeRunner{
		profileJSON: `{
		  "elements": {
		    "stackpanel": {
		      "active": true,
		      "attrPath": "packages.x86_64-linux.default",
		      "originalUrl": "github:darkmatter/stackpanel",
		      "storePaths": ["/nix/store/ccc-stackpanel-0.1.0"],
		      "url": "github:darkmatter/stackpanel/2222222222222222222222222222222222222222"
		    }
		  },
		  "version": 3
		}`,
	}

	checker := &Checker{
		HTTPClient:       srv.Client(),
		GitHubAPIBaseURL: srv.URL,
		Runner:           runner,
		CacheDir:         t.TempDir(),
		Interval:         4 * time.Hour,
		Now:              func() time.Time { return now },
	}

	// First check: should deduplicate mod-a+mod-b AND stackpanel profile+flake input => only 3 HTTP requests!
	res, err := checker.Check(context.Background(), CheckOptions{
		ProjectRoot: projectRoot,
		UseCache:    true,
	})
	if err != nil {
		t.Fatalf("Check: %v", err)
	}
	if res.Cached {
		t.Errorf("first check should not be cached")
	}
	if got := hits.Load(); got != 3 {
		t.Errorf("expected 3 deduplicated HTTP requests, got %d", got)
	}
	if !res.HasUpdates() {
		t.Fatalf("expected updates available")
	}
	if res.Self == nil || !res.Self.UpdateAvailable {
		t.Errorf("expected Self update available, got %+v", res.Self)
	}
	if outdated := res.OutdatedInputs(); len(outdated) != 3 { // mod-a, mod-b, stackpanel
		t.Errorf("expected 3 outdated flake inputs, got %d: %+v", len(outdated), outdated)
	}

	notice := FormatNotice(res)
	wantNotice := "Stackpanel update available (2222222 → aaaaaaa) and 2 flake inputs can be updated (mod-a, mod-b). Run `stack update` to update."
	if notice != wantNotice {
		t.Errorf("FormatNotice =\n  %q\nwant:\n  %q", notice, wantNotice)
	}

	// Second check within TTL: must use cache and make 0 additional HTTP requests.
	res2, err := checker.Check(context.Background(), CheckOptions{
		ProjectRoot: projectRoot,
		UseCache:    true,
	})
	if err != nil {
		t.Fatalf("second Check: %v", err)
	}
	if !res2.Cached {
		t.Errorf("second check should be served from cache")
	}
	if got := hits.Load(); got != 3 {
		t.Errorf("expected 0 new HTTP requests on cache hit, total hits=%d", got)
	}

	// Mutate flake.lock: cache must invalidate immediately.
	updatedLock := strings.ReplaceAll(sampleFlakeLock, "4444444444444444444444444444444444444444", "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb")
	if err := os.WriteFile(lockPath, []byte(updatedLock), 0o644); err != nil {
		t.Fatal(err)
	}
	res3, err := checker.Check(context.Background(), CheckOptions{
		ProjectRoot: projectRoot,
		UseCache:    true,
	})
	if err != nil {
		t.Fatalf("third Check: %v", err)
	}
	if res3.Cached {
		t.Errorf("expected cache miss after flake.lock changed")
	}
	if got := hits.Load(); got != 6 {
		t.Errorf("expected 6 total HTTP requests after lockfile change, got %d", got)
	}

	// Advance clock past TTL: cache must invalidate.
	now = now.Add(5 * time.Hour)
	res4, err := checker.Check(context.Background(), CheckOptions{
		ProjectRoot: projectRoot,
		UseCache:    true,
	})
	if err != nil {
		t.Fatalf("fourth Check: %v", err)
	}
	if res4.Cached {
		t.Errorf("expected cache miss after TTL expiry")
	}
}

func TestFormatNoticeVariants(t *testing.T) {
	tests := []struct {
		name string
		res  *CheckResult
		want string
	}{
		{
			name: "no updates",
			res:  &CheckResult{},
			want: "",
		},
		{
			name: "stackpanel only",
			res: &CheckResult{
				Self: &SelfUpdate{
					CurrentRev:      "1234567890abcdef1234567890abcdef12345678",
					LatestRev:       "fedcba0987654321fedcba0987654321fedcba09",
					UpdateAvailable: true,
				},
			},
			want: "Stackpanel update available (1234567 → fedcba0). Run `stack update` to update.",
		},
		{
			name: "single flake input",
			res: &CheckResult{
				FlakeInputs: []InputUpdate{
					{
						Name:            "nixpkgs",
						CurrentRev:      "1111111000000000000000000000000000000000",
						LatestRev:       "2222222000000000000000000000000000000000",
						UpdateAvailable: true,
					},
				},
			},
			want: "Flake input update available: nixpkgs (1111111 → 2222222). Run `stack update` to update.",
		},
		{
			name: "five flake inputs truncated",
			res: &CheckResult{
				FlakeInputs: []InputUpdate{
					{Name: "e", UpdateAvailable: true},
					{Name: "a", UpdateAvailable: true},
					{Name: "c", UpdateAvailable: true},
					{Name: "b", UpdateAvailable: true},
					{Name: "d", UpdateAvailable: true},
				},
			},
			want: "5 flake input updates available (a, b, c, and 2 more). Run `stack update` to update.",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := FormatNotice(tt.res); got != tt.want {
				t.Errorf("FormatNotice() = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestUpdaterRunUpdatesFlakeAndProfile(t *testing.T) {
	projectRoot := t.TempDir()
	if err := os.WriteFile(filepath.Join(projectRoot, "flake.nix"), []byte("{}"), 0o644); err != nil {
		t.Fatal(err)
	}
	lockPath := filepath.Join(projectRoot, "flake.lock")
	if err := os.WriteFile(lockPath, []byte(sampleFlakeLock), 0o644); err != nil {
		t.Fatal(err)
	}

	var runner *fakeRunner
	runner = &fakeRunner{
		profileJSON: `{
		  "elements": {
		    "stackpanel": {
		      "active": true,
		      "originalUrl": "github:darkmatter/stackpanel",
		      "storePaths": ["/nix/store/old-stackpanel-0.1.0"],
		      "url": "github:darkmatter/stackpanel/2222222222222222222222222222222222222222"
		    }
		  },
		  "version": 3
		}`,
		onRun: func(dir string, _ string, args ...string) error {
			joined := strings.Join(args, " ")
			if strings.Contains(joined, "flake update") {
				updated := strings.ReplaceAll(sampleFlakeLock, "2222222222222222222222222222222222222222", "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa")
				return os.WriteFile(filepath.Join(dir, "flake.lock"), []byte(updated), 0o644)
			}
			if strings.Contains(joined, "profile upgrade stackpanel") {
				runner.profileJSON = `{
				  "elements": {
				    "stackpanel": {
				      "active": true,
				      "originalUrl": "github:darkmatter/stackpanel",
				      "storePaths": ["/nix/store/new-stackpanel-0.1.0"],
				      "url": "github:darkmatter/stackpanel/aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
				    }
				  },
				  "version": 3
				}`
			}
			return nil
		},
	}

	cacheDir := t.TempDir()
	checker := &Checker{CacheDir: cacheDir}
	checker.writeCache(projectRoot, &CheckResult{ProjectRoot: projectRoot})
	if _, err := os.Stat(checker.cachePath(projectRoot)); err != nil {
		t.Fatalf("expected cache file to exist before update: %v", err)
	}

	updater := &Updater{
		Runner:  runner,
		Checker: checker,
		Stdout:  io.Discard,
		Stderr:  io.Discard,
	}

	res, err := updater.Run(context.Background(), UpdateOptions{ProjectRoot: projectRoot})
	if err != nil {
		t.Fatalf("Updater.Run: %v", err)
	}

	if !res.Flake.Attempted || !res.Flake.LockChanged || len(res.Flake.Changes) != 1 {
		t.Errorf("unexpected Flake result: %+v", res.Flake)
	}
	if !res.Self.Attempted || res.Self.ManagedBy != "nix-profile" || !res.Self.Updated {
		t.Errorf("unexpected Self result: %+v", res.Self)
	}
	if res.Self.OldRev != "2222222222222222222222222222222222222222" || res.Self.NewRev != "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa" {
		t.Errorf("unexpected Self revs: %+v", res.Self)
	}

	// Cache must be invalidated after update.
	if _, err := os.Stat(checker.cachePath(projectRoot)); !os.IsNotExist(err) {
		t.Errorf("expected cache file to be removed after update, err=%v", err)
	}

	// Verify JSON serialization works cleanly.
	if _, err := json.Marshal(res); err != nil {
		t.Errorf("json.Marshal(UpdateResult): %v", err)
	}
}

func TestUpdaterFlagsAndModes(t *testing.T) {
	t.Run("flake-only and self-only conflict", func(t *testing.T) {
		u := &Updater{Runner: &fakeRunner{}}
		if _, err := u.Run(context.Background(), UpdateOptions{FlakeOnly: true, SelfOnly: true}); err == nil {
			t.Fatalf("expected conflict error")
		}
	})

	t.Run("self-only updates stackpanel flake input and profile", func(t *testing.T) {
		projectRoot := t.TempDir()
		_ = os.WriteFile(filepath.Join(projectRoot, "flake.nix"), []byte("{}"), 0o644)
		_ = os.WriteFile(filepath.Join(projectRoot, "flake.lock"), []byte(sampleFlakeLock), 0o644)

		runner := &fakeRunner{
			profileJSON: `{
			  "elements": {
			    "stackpanel": {
			      "active": true,
			      "originalUrl": "github:darkmatter/stackpanel",
			      "storePaths": ["/nix/store/old-stackpanel-0.1.0"],
			      "url": "github:darkmatter/stackpanel/2222222222222222222222222222222222222222"
			    }
			  },
			  "version": 3
			}`,
		}
		u := &Updater{Runner: runner, Stdout: io.Discard, Stderr: io.Discard}
		res, err := u.Run(context.Background(), UpdateOptions{ProjectRoot: projectRoot, SelfOnly: true})
		if err != nil {
			t.Fatalf("Run: %v", err)
		}
		if !res.Flake.Attempted || len(res.Flake.TargetInputs) != 1 || res.Flake.TargetInputs[0] != "stackpanel" {
			t.Errorf("expected only stackpanel flake input to be updated, got %+v", res.Flake)
		}
		if !res.Self.Attempted || res.Self.ElementName != "stackpanel" {
			t.Errorf("expected stackpanel profile upgrade, got %+v", res.Self)
		}
	})

	t.Run("named input nixpkgs skips profile self-update", func(t *testing.T) {
		projectRoot := t.TempDir()
		_ = os.WriteFile(filepath.Join(projectRoot, "flake.nix"), []byte("{}"), 0o644)
		_ = os.WriteFile(filepath.Join(projectRoot, "flake.lock"), []byte(sampleFlakeLock), 0o644)

		runner := &fakeRunner{}
		u := &Updater{Runner: runner, Stdout: io.Discard, Stderr: io.Discard}
		res, err := u.Run(context.Background(), UpdateOptions{ProjectRoot: projectRoot, Inputs: []string{"nixpkgs"}})
		if err != nil {
			t.Fatalf("Run: %v", err)
		}
		if res.Self.Attempted {
			t.Errorf("did not expect self update when updating specific input nixpkgs")
		}
		if !res.Flake.Attempted || len(res.Flake.TargetInputs) != 1 || res.Flake.TargetInputs[0] != "nixpkgs" {
			t.Errorf("expected nixpkgs update, got %+v", res.Flake)
		}
	})

	t.Run("outside project updates nix profile only", func(t *testing.T) {
		runner := &fakeRunner{
			profileJSON: `{
			  "elements": {
			    "stackpanel": {
			      "active": true,
			      "originalUrl": "github:darkmatter/stackpanel",
			      "storePaths": ["/nix/store/old-stackpanel-0.1.0"],
			      "url": "github:darkmatter/stackpanel/2222222222222222222222222222222222222222"
			    }
			  },
			  "version": 3
			}`,
		}
		u := &Updater{Runner: runner, Stdout: io.Discard, Stderr: io.Discard}
		res, err := u.Run(context.Background(), UpdateOptions{})
		if err != nil {
			t.Fatalf("Run: %v", err)
		}
		if res.Flake.Attempted {
			t.Errorf("did not expect flake update outside project")
		}
		if !res.Self.Attempted || res.Self.ElementName != "stackpanel" {
			t.Errorf("expected nix profile upgrade outside project, got %+v", res.Self)
		}
	})

	t.Run("detects commit-pinned stackpanel input in flake.lock", func(t *testing.T) {
		projectRoot := t.TempDir()
		_ = os.WriteFile(filepath.Join(projectRoot, "flake.nix"), []byte("{}"), 0o644)
		pinnedLock := `{
		  "nodes": {
		    "stackpanel": {
		      "locked": {
		        "owner": "darkmatter",
		        "repo": "stackpanel",
		        "rev": "3c58edf17d676db629faf4419d1057c47239e508",
		        "type": "github"
		      },
		      "original": {
		        "owner": "darkmatter",
		        "repo": "stackpanel",
		        "rev": "3c58edf17d676db629faf4419d1057c47239e508",
		        "type": "github"
		      }
		    },
		    "root": { "inputs": { "stackpanel": "stackpanel" } }
		  },
		  "root": "root",
		  "version": 7
		}`
		_ = os.WriteFile(filepath.Join(projectRoot, "flake.lock"), []byte(pinnedLock), 0o644)

		u := &Updater{Runner: &fakeRunner{}, Stdout: io.Discard, Stderr: io.Discard}
		res, err := u.Run(context.Background(), UpdateOptions{ProjectRoot: projectRoot, FlakeOnly: true})
		if err != nil {
			t.Fatalf("Run: %v", err)
		}
		if res.Flake.PinnedStackpanelRev != "3c58edf17d676db629faf4419d1057c47239e508" {
			t.Errorf("expected PinnedStackpanelRev to be detected, got %q", res.Flake.PinnedStackpanelRev)
		}
	})
}
