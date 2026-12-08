// nix_config.go manages evaluation and caching of the Stackpanel Nix config.
//
// Config is resolved through a waterfall of strategies:
//  1. FlakeWatcher (preferred — watches files and caches intelligently)
//  2. Direct `nix eval` on the flake output (slow but fresh)
//  3. STACKPANEL_CONFIG_JSON env var (pre-computed JSON from devshell)
//  4. .stack/gen/config.json on disk (last resort)
//
// The in-memory globalConfigCache provides a fast fallback when FlakeWatcher
// is unavailable. A refresh can be forced via POST /api/nix/config.
package server

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/darkmatter/stackpanel/stackpanel-go/pkg/nixeval"
	"github.com/rs/zerolog/log"
)

// configCacheEntry holds the cached config and metadata for a single project.
type configCacheEntry struct {
	config      map[string]any
	lastUpdated time.Time
	configPath  string
}

// configCache stores fallback configs keyed by cleaned project root so
// concurrent multi-project requests never leak configs across repositories.
type configCache struct {
	mu      sync.RWMutex
	entries map[string]configCacheEntry
}

var globalConfigCache = &configCache{
	entries: make(map[string]configCacheEntry),
}

func (s *Server) configCacheKey() string {
	if s.config == nil || s.config.ProjectRoot == "" {
		return ""
	}
	return filepath.Clean(s.config.ProjectRoot)
}

// handleNixConfig returns the current Stackpanel config.
// GET: Returns cached config (fast)
// POST: Forces a refresh by re-evaluating the flake (slow but fresh)
func (s *Server) handleNixConfig(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodGet && r.URL.Query().Get("setup") != "" {
		s.handleSetupConfig(w, r)
		return
	}
	switch r.Method {
	case http.MethodGet:
		s.handleNixConfigGet(w, r)
	case http.MethodPost:
		s.handleNixConfigRefresh(w, r)
	default:
		s.writeAPIError(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}

// handleNixConfigGet returns the current config, either from cache or by evaluating
func (s *Server) handleNixConfigGet(w http.ResponseWriter, r *http.Request) {
	// Check if force refresh is requested via query param
	forceRefresh := r.URL.Query().Get("refresh") == "true"

	// Try FlakeWatcher first (preferred - has file watching and smart caching)
	if s.flakeWatcher != nil {
		ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
		defer cancel()

		if forceRefresh {
			s.flakeWatcher.InvalidateAll()
		}

		config, err := s.flakeWatcher.GetConfig(ctx)
		if err == nil {
			updated, cached := s.flakeWatcher.ConfigStatus()
			s.writeAPI(w, http.StatusOK, map[string]any{
				"config":       config,
				"last_updated": updated.Format(time.RFC3339),
				"cached":       cached,
				"source":       "flake_watcher",
			})
			return
		}
		log.Debug().
			Err(err).
			Msg("FlakeWatcher config evaluation failed, falling back to legacy")
	}

	// Fallback to legacy cache/evaluation
	if !forceRefresh {
		cacheKey := s.configCacheKey()
		// Try to get from cache first
		globalConfigCache.mu.RLock()
		entry, ok := globalConfigCache.entries[cacheKey]
		globalConfigCache.mu.RUnlock()
		if ok && entry.config != nil {
			s.writeAPI(w, http.StatusOK, map[string]any{
				"config":       entry.config,
				"last_updated": entry.lastUpdated.Format(time.RFC3339),
				"cached":       true,
				"source":       "legacy_cache",
			})
			return
		}
	}

	// No cache or force refresh - evaluate config
	config, err := s.evaluateConfig()
	if err != nil {
		s.writeAPIError(
			w,
			http.StatusInternalServerError,
			"failed to evaluate config: "+err.Error(),
		)
		return
	}

	s.writeAPI(w, http.StatusOK, map[string]any{
		"config":       config,
		"last_updated": time.Now().Format(time.RFC3339),
		"cached":       false,
		"source":       "fresh_eval",
	})
}

// handleNixConfigRefresh forces a config refresh by re-evaluating the flake
func (s *Server) handleNixConfigRefresh(w http.ResponseWriter, r *http.Request) {
	log.Info().Msg("Refreshing Stackpanel config from flake")

	// 5 minutes allows time for Nix to download packages from caches
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Minute)
	defer cancel()

	// Try FlakeWatcher first
	if s.flakeWatcher != nil {
		if err := s.flakeWatcher.ForceRefresh(ctx); err != nil {
			log.Warn().Err(err).Msg("FlakeWatcher refresh failed, falling back to legacy")
		} else {
			config, _ := s.flakeWatcher.GetConfig(ctx)
			s.writeAPI(w, http.StatusOK, map[string]any{
				"config":       config,
				"last_updated": time.Now().Format(time.RFC3339),
				"refreshed":    true,
				"source":       "flake_watcher",
			})

			// Notify SSE subscribers that config has changed
			s.broadcastSSE(SSEEvent{
				ProjectRoot: s.config.ProjectRoot,
				Event:       "config.refreshed",
				Data: map[string]any{
					"timestamp": time.Now().Format(time.RFC3339),
				},
			})
			return
		}
	}

	// Fallback to legacy evaluation
	config, err := s.evaluateConfig()
	if err != nil {
		s.writeAPIError(
			w,
			http.StatusInternalServerError,
			"failed to evaluate config: "+err.Error(),
		)
		return
	}

	s.writeAPI(w, http.StatusOK, map[string]any{
		"config":       config,
		"last_updated": time.Now().Format(time.RFC3339),
		"refreshed":    true,
		"source":       "fresh_eval",
	})

	// Notify SSE subscribers that config has changed
	s.broadcastSSE(SSEEvent{
		ProjectRoot: s.config.ProjectRoot,
		Event:       "config.refreshed",
		Data: map[string]any{
			"timestamp": time.Now().Format(time.RFC3339),
		},
	})
}

// evaluateConfig evaluates the Stackpanel config from the flake or config file
func (s *Server) evaluateConfig() (map[string]any, error) {
	var config map[string]any
	var err error

	// Strategy 1: Try to evaluate from flake output
	config, err = s.evaluateConfigFromFlake()
	if err == nil {
		s.cacheConfig(config)
		return config, nil
	}
	log.Debug().
		Err(err).
		Msg("Failed to evaluate config from flake, trying STACKPANEL_CONFIG_JSON")

	// Strategy 2: Try STACKPANEL_CONFIG_JSON env var (pre-computed JSON)
	var jsonPath string
	if s.exec != nil {
		jsonPath = s.exec.GetDevshellEnv("STACKPANEL_CONFIG_JSON")
	}
	if jsonPath == "" {
		envRoot := strings.TrimSpace(os.Getenv("STACKPANEL_ROOT"))
		if s.config.ProjectRoot == "" || envRoot == "" ||
			filepath.Clean(s.config.ProjectRoot) == filepath.Clean(envRoot) {
			jsonPath = os.Getenv("STACKPANEL_CONFIG_JSON")
		}
	}
	if jsonPath != "" {
		config, err = s.loadConfigFromJSON(jsonPath)
		if err == nil {
			s.cacheConfig(config)
			return config, nil
		}
		log.Debug().
			Err(err).
			Str("path", jsonPath).
			Msg("Failed to load config from STACKPANEL_CONFIG_JSON")
	}

	// Strategy 3: Try to find a cached config in the project
	cachedPath := filepath.Join(s.config.ProjectRoot, ".stack", "gen", "config.json")
	if config, err = s.loadConfigFromJSON(cachedPath); err == nil {
		s.cacheConfig(config)
		return config, nil
	}

	return nil, err
}

// Read the editor configuration, not the module capability projection.
func (s *Server) evaluateConfigFromFlake() (map[string]any, error) {
	res, err := s.exec.RunNix("eval", "--no-update-lock-file", "--no-write-lock-file", "--json", nixeval.ProjectAttr("stackpanelConfig"))
	if err != nil {
		return nil, err
	}
	if res.ExitCode != 0 {
		return nil, &evalError{stderr: strings.TrimSpace(res.Stderr)}
	}

	var config map[string]any
	if err := json.Unmarshal([]byte(res.Stdout), &config); err != nil {
		return nil, err
	}

	// Also save to a local cache file for faster subsequent loads
	s.saveConfigToCache(config)

	return config, nil
}

// loadConfigFromJSON loads config from a JSON file
func (s *Server) loadConfigFromJSON(path string) (map[string]any, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}

	var config map[string]any
	if err := json.Unmarshal(data, &config); err != nil {
		return nil, err
	}

	return config, nil
}

// cacheConfig stores the config in the in-memory cache for the current project.
func (s *Server) cacheConfig(config map[string]any) {
	cacheKey := s.configCacheKey()
	globalConfigCache.mu.Lock()
	defer globalConfigCache.mu.Unlock()

	entry := globalConfigCache.entries[cacheKey]
	entry.config = config
	entry.lastUpdated = time.Now()
	globalConfigCache.entries[cacheKey] = entry
}

// saveConfigToCache saves the config to a local JSON file for persistence
func (s *Server) saveConfigToCache(config map[string]any) {
	cacheDir := filepath.Join(s.config.ProjectRoot, ".stack", "gen")
	if err := os.MkdirAll(cacheDir, 0o755); err != nil {
		log.Warn().Err(err).Msg("Failed to create cache directory")
		return
	}

	cachePath := filepath.Join(cacheDir, "config.json")
	data, err := json.MarshalIndent(config, "", "  ")
	if err != nil {
		log.Warn().Err(err).Msg("Failed to marshal config for cache")
		return
	}

	if err := os.WriteFile(cachePath, data, 0o644); err != nil {
		log.Warn().Err(err).Str("path", cachePath).Msg("Failed to write config cache")
		return
	}

	cacheKey := s.configCacheKey()
	globalConfigCache.mu.Lock()
	entry := globalConfigCache.entries[cacheKey]
	entry.configPath = cachePath
	globalConfigCache.entries[cacheKey] = entry
	globalConfigCache.mu.Unlock()

	log.Debug().Str("path", cachePath).Msg("Saved config to cache file")
}

// getCurrentSystem returns the current Nix system (e.g., "x86_64-linux", "aarch64-darwin")
func getCurrentSystem() string {
	// Try to get from environment first (allows override)
	if system := os.Getenv("NIX_SYSTEM"); system != "" {
		return system
	}

	// Use runtime values (not env vars which may not be set)
	goos := runtime.GOOS
	goarch := runtime.GOARCH

	// Map Go arch to Nix arch
	nixArch := goarch
	switch goarch {
	case "amd64":
		nixArch = "x86_64"
	case "arm64":
		nixArch = "aarch64"
	}

	// Map Go OS to Nix OS
	nixOS := goos
	switch goos {
	case "darwin":
		nixOS = "darwin"
	case "linux":
		nixOS = "linux"
	}

	return nixArch + "-" + nixOS
}

// evalError wraps nix eval errors
type evalError struct {
	stderr string
}

func (e *evalError) Error() string {
	return e.stderr
}

// InvalidateConfigCache clears the config cache, forcing a refresh on next access
func InvalidateConfigCache() {
	globalConfigCache.mu.Lock()
	defer globalConfigCache.mu.Unlock()

	globalConfigCache.entries = make(map[string]configCacheEntry)
}
