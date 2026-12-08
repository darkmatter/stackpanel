package cmd

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/darkmatter/stackpanel/stackpanel-go/internal/setupsession"
)

func TestEnsureGlobalAgentServiceReusesMultiProjectDaemon(t *testing.T) {
	health := setupsession.Health{
		Status:       "ok",
		AgentID:      "global-agent-1",
		SetupVersion: 1,
		MultiProject: true,
		ProjectRoot:  "/some/other/repo",
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/health" {
			_ = json.NewEncoder(w).Encode(health)
			return
		}
		http.NotFound(w, r)
	}))
	defer srv.Close()

	u, err := url.Parse(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	port, err := strconv.Atoi(u.Port())
	if err != nil {
		t.Fatal(err)
	}

	got, status, err := ensureGlobalAgentService(
		context.Background(),
		filepath.Join(t.TempDir(), "new-repo"),
		"stack",
		srv.URL,
		"https://stackpanel.com",
		port,
		true,
		nil,
	)
	if err != nil {
		t.Fatalf("expected global multi-project agent to be reused for new repo: %v", err)
	}
	if got.AgentID != "global-agent-1" || !strings.Contains(status, "all repos") {
		t.Fatalf("unexpected result: health=%+v status=%q", got, status)
	}
}

func TestEnsureGlobalAgentServiceRejectsLegacySingleProjectAgentForOtherRepo(t *testing.T) {
	health := setupsession.Health{
		Status:       "ok",
		AgentID:      "legacy-agent",
		SetupVersion: 1,
		MultiProject: false,
		ProjectRoot:  "/some/other/repo",
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(health)
	}))
	defer srv.Close()

	u, _ := url.Parse(srv.URL)
	port, _ := strconv.Atoi(u.Port())

	_, _, err := ensureGlobalAgentService(
		context.Background(),
		filepath.Join(t.TempDir(), "new-repo"),
		"stack",
		srv.URL,
		"https://stackpanel.com",
		port,
		true,
		nil,
	)
	if err == nil || !strings.Contains(err.Error(), "single-project agent") {
		t.Fatalf("expected legacy single-project error, got %v", err)
	}
}
