package setupagent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/sky-valley/pi/ai"
)

// ErrInvalidAPIKey indicates the provider rejected the supplied API key (401/403).
var ErrInvalidAPIKey = errors.New("API key rejected by provider")

// ModelOption describes a selectable model supported by Pi.
type ModelOption struct {
	Spec     string // e.g. "anthropic/claude-sonnet-4-5" or "openai/gpt-5"
	Provider string // "openai" or "anthropic"
	ID       string
	Name     string
}

var (
	modelsHTTPClient = &http.Client{Timeout: 10 * time.Second}
	openAIBaseURL    = "https://api.openai.com"
	anthropicBaseURL = "https://api.anthropic.com"
)

// CatalogModels returns Pi's built-in runnable models for provider ("openai" or "anthropic").
func CatalogModels(provider string) []ModelOption {
	ai.LoadBuiltinModels()
	raw := ai.GetModels(provider)
	opts := make([]ModelOption, 0, len(raw))
	for _, m := range raw {
		if m == nil || m.ID == "" {
			continue
		}
		name := m.Name
		if name == "" {
			name = m.ID
		}
		opts = append(opts, ModelOption{
			Spec:     provider + "/" + m.ID,
			Provider: provider,
			ID:       m.ID,
			Name:     name,
		})
	}
	sortModelOptions(opts)
	return opts
}

// FetchProviderModels queries the live OpenAI or Anthropic models endpoint using
// apiKey, then intersects with Pi's supported model catalog so every returned
// model is both accessible to the user's key and runnable by Pi.
func FetchProviderModels(ctx context.Context, provider, apiKey string) ([]ModelOption, error) {
	apiKey = strings.TrimSpace(apiKey)
	if apiKey == "" {
		return nil, fmt.Errorf("%s API key is required", provider)
	}

	var reqURL string
	switch provider {
	case "openai":
		reqURL = strings.TrimRight(openAIBaseURL, "/") + "/v1/models"
	case "anthropic":
		reqURL = strings.TrimRight(anthropicBaseURL, "/") + "/v1/models?limit=100"
	default:
		return nil, fmt.Errorf("unsupported provider %q", provider)
	}

	reqCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, reqURL, nil)
	if err != nil {
		return nil, err
	}
	switch provider {
	case "openai":
		req.Header.Set("Authorization", "Bearer "+apiKey)
	case "anthropic":
		req.Header.Set("x-api-key", apiKey)
		req.Header.Set("anthropic-version", "2023-06-01")
	}

	resp, err := modelsHTTPClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("query %s models: %w", provider, err)
	}
	defer resp.Body.Close()

	if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
		return nil, fmt.Errorf("%w (%s HTTP %d)", ErrInvalidAPIKey, provider, resp.StatusCode)
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("%s models endpoint returned HTTP %d", provider, resp.StatusCode)
	}

	var payload struct {
		Data []struct {
			ID          string `json:"id"`
			DisplayName string `json:"display_name"`
		} `json:"data"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 4<<20)).Decode(&payload); err != nil {
		return nil, fmt.Errorf("decode %s models response: %w", provider, err)
	}

	// Map Pi's runnable catalog by ID so we filter out embeddings/audio/moderation
	// models and guarantee coding.ResolveModel accepts every returned choice.
	catalog := CatalogModels(provider)
	byID := make(map[string]ModelOption, len(catalog))
	for _, opt := range catalog {
		byID[opt.ID] = opt
	}

	seen := map[string]bool{}
	var matched []ModelOption
	for _, item := range payload.Data {
		id := strings.TrimSpace(item.ID)
		if id == "" || seen[id] {
			continue
		}
		if opt, ok := byID[id]; ok {
			if item.DisplayName != "" {
				opt.Name = item.DisplayName
			}
			matched = append(matched, opt)
			seen[id] = true
		}
	}
	if len(matched) == 0 {
		// Key is valid (HTTP 200), but none matched exact catalog IDs — fall back
		// to Pi's built-in catalog for this provider.
		return catalog, nil
	}
	sortModelOptions(matched)
	return matched, nil
}

func sortModelOptions(opts []ModelOption) {
	sort.Slice(opts, func(i, j int) bool {
		pi, pj := modelPriority(opts[i].ID), modelPriority(opts[j].ID)
		if pi != pj {
			return pi < pj
		}
		// Reverse lexicographical keeps newer version numbers (e.g. 5.4 before 5.1, 4-6 before 4-5) higher.
		return opts[i].Spec > opts[j].Spec
	})
}

func modelPriority(id string) int {
	lower := strings.ToLower(id)
	switch {
	case strings.Contains(lower, "sonnet"):
		return 1
	case strings.Contains(lower, "opus"):
		return 2
	case strings.HasPrefix(lower, "gpt-5"):
		return 1
	case strings.HasPrefix(lower, "gpt-4"):
		return 2
	case strings.HasPrefix(lower, "o3") || strings.HasPrefix(lower, "o4"):
		return 3
	case strings.Contains(lower, "haiku"):
		return 4
	default:
		return 5
	}
}
