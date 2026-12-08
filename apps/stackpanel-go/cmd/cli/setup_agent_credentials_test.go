package cmd

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/darkmatter/stackpanel/stackpanel-go/internal/setupagent"
	"github.com/darkmatter/stackpanel/stackpanel-go/internal/tui"
)

func TestSetupCredentialsSaveLoadAndApply(t *testing.T) {
	t.Setenv("STACKPANEL_USER_CONFIG", filepath.Join(t.TempDir(), "config.yaml"))
	t.Setenv("OPENAI_API_KEY", "")
	t.Setenv("ANTHROPIC_API_KEY", "from-env")

	if err := saveSetupCredential("OPENAI_API_KEY", "sk-saved-openai"); err != nil {
		t.Fatal(err)
	}
	if err := saveSetupCredential("ANTHROPIC_API_KEY", "sk-saved-anthropic"); err != nil {
		t.Fatal(err)
	}

	info, err := os.Stat(setupCredentialsPath())
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("credentials file mode = %o, want 0600", info.Mode().Perm())
	}

	creds, err := applySavedSetupCredentials()
	if err != nil {
		t.Fatal(err)
	}
	if !hasAnySetupAPIKey(creds) {
		t.Fatal("expected saved API keys to be detected")
	}
	if got := os.Getenv("OPENAI_API_KEY"); got != "sk-saved-openai" {
		t.Fatalf("OPENAI_API_KEY = %q, want saved key", got)
	}
	// Explicit environment variables must take precedence over saved credentials.
	if got := os.Getenv("ANTHROPIC_API_KEY"); got != "from-env" {
		t.Fatalf("ANTHROPIC_API_KEY = %q, want env override 'from-env'", got)
	}

	// Pi agent resolves directly from the saved credential without prompting again.
	agent, err := setupagent.NewPiAgent("openai/gpt-5")
	if err != nil || agent.ID != "pi" {
		t.Fatalf("NewPiAgent failed with saved key: agent=%+v err=%v", agent, err)
	}
}

func TestEnsureSetupAgentCredentialsSkipsPromptWhenAlreadySaved(t *testing.T) {
	t.Setenv("STACKPANEL_USER_CONFIG", filepath.Join(t.TempDir(), "config.yaml"))
	t.Setenv("OPENAI_API_KEY", "")
	if err := saveSetupCredential("OPENAI_API_KEY", "sk-saved-key"); err != nil {
		t.Fatal(err)
	}

	var out bytes.Buffer
	ui := tui.NewSetupUI(context.Background(), false, &out)
	defer ui.Close()

	// Even with interactive=true, having a saved key must not call ui.Ask.
	opts := setupFlags{experimentalAgent: "pi", agentModel: "openai/gpt-5"}
	if err := ensureSetupAgentCredentials(context.Background(), &opts, true, ui); err != nil {
		t.Fatalf("ensureSetupAgentCredentials failed with saved key: %v", err)
	}
	if got := os.Getenv("OPENAI_API_KEY"); got != "sk-saved-key" {
		t.Fatalf("OPENAI_API_KEY = %q, want sk-saved-key", got)
	}
}

func TestQueryAndSelectModelUsesSavedDefaultAndLiveResults(t *testing.T) {
	t.Setenv("STACKPANEL_USER_CONFIG", filepath.Join(t.TempDir(), "config.yaml"))
	t.Setenv("OPENAI_API_KEY", "sk-live")
	t.Setenv("ANTHROPIC_API_KEY", "")

	prevFetch := fetchProviderModelsFunc
	defer func() { fetchProviderModelsFunc = prevFetch }()
	fetchProviderModelsFunc = func(_ context.Context, provider, apiKey string) ([]setupagent.ModelOption, error) {
		if provider != "openai" || apiKey != "sk-live" {
			t.Fatalf("unexpected query: provider=%q key=%q", provider, apiKey)
		}
		return []setupagent.ModelOption{
			{Spec: "openai/gpt-5", Provider: "openai", ID: "gpt-5", Name: "GPT-5"},
			{Spec: "openai/gpt-4.1", Provider: "openai", ID: "gpt-4.1", Name: "GPT-4.1"},
		}, nil
	}

	if err := saveSetupDefaultModel("openai/gpt-4.1"); err != nil {
		t.Fatal(err)
	}
	creds, err := loadSetupCredentials()
	if err != nil {
		t.Fatal(err)
	}

	var out bytes.Buffer
	ui := tui.NewSetupUI(context.Background(), false, &out)
	defer ui.Close()

	// Non-interactive UI picks the default choice, which should match saved DefaultModel.
	got, err := queryAndSelectModel(context.Background(), []string{"openai"}, creds.DefaultModel, false, ui)
	if err != nil {
		t.Fatal(err)
	}
	if got != "openai/gpt-4.1" {
		t.Fatalf("selected model = %q, want saved default openai/gpt-4.1", got)
	}
}
