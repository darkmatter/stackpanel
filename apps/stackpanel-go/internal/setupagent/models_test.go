package setupagent

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestFetchProviderModelsOpenAIAndAnthropic(t *testing.T) {
	openaiCatalog := CatalogModels("openai")
	anthropicCatalog := CatalogModels("anthropic")
	if len(openaiCatalog) == 0 || len(anthropicCatalog) == 0 {
		t.Fatalf("expected non-empty built-in catalogs: openai=%d anthropic=%d", len(openaiCatalog), len(anthropicCatalog))
	}

	openaiSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/models" {
			http.NotFound(w, r)
			return
		}
		if r.Header.Get("Authorization") != "Bearer sk-valid-openai" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"data": []map[string]string{
				{"id": "text-embedding-3-small"},
				{"id": openaiCatalog[0].ID},
			},
		})
	}))
	defer openaiSrv.Close()

	anthropicSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("x-api-key") != "sk-valid-anthropic" || r.Header.Get("anthropic-version") == "" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"data": []map[string]string{
				{"id": anthropicCatalog[0].ID, "display_name": "Claude Test"},
			},
		})
	}))
	defer anthropicSrv.Close()

	prevOpenAI, prevAnthropic := openAIBaseURL, anthropicBaseURL
	openAIBaseURL, anthropicBaseURL = openaiSrv.URL, anthropicSrv.URL
	defer func() {
		openAIBaseURL, anthropicBaseURL = prevOpenAI, prevAnthropic
	}()

	gotOpenAI, err := FetchProviderModels(context.Background(), "openai", "sk-valid-openai")
	if err != nil {
		t.Fatal(err)
	}
	if len(gotOpenAI) != 1 || gotOpenAI[0].Spec != openaiCatalog[0].Spec {
		t.Fatalf("expected only runnable catalog match (filtered out embedding model), got %+v", gotOpenAI)
	}

	gotAnthropic, err := FetchProviderModels(context.Background(), "anthropic", "sk-valid-anthropic")
	if err != nil {
		t.Fatal(err)
	}
	if len(gotAnthropic) != 1 || gotAnthropic[0].Spec != anthropicCatalog[0].Spec || gotAnthropic[0].Name != "Claude Test" {
		t.Fatalf("unexpected anthropic models: %+v", gotAnthropic)
	}

	_, err = FetchProviderModels(context.Background(), "openai", "sk-bad-key")
	if !errors.Is(err, ErrInvalidAPIKey) {
		t.Fatalf("expected ErrInvalidAPIKey for 401, got %v", err)
	}
}
