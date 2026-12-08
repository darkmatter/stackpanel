package cmd

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/darkmatter/stackpanel/stackpanel-go/internal/setupagent"
	"github.com/darkmatter/stackpanel/stackpanel-go/internal/tui"
	"github.com/darkmatter/stackpanel/stackpanel-go/pkg/userconfig"
)

type setupCredentials struct {
	Providers    map[string]string `json:"providers,omitempty"`
	DefaultModel string            `json:"defaultModel,omitempty"`
}

// fetchProviderModelsFunc is overridable in tests.
var fetchProviderModelsFunc = setupagent.FetchProviderModels

func setupCredentialsPath() string {
	return filepath.Join(filepath.Dir(userconfig.GetConfigPath()), "credentials.json")
}

func loadSetupCredentials() (*setupCredentials, error) {
	creds := &setupCredentials{Providers: map[string]string{}}
	if err := readSetupJSON(setupCredentialsPath(), creds); err != nil {
		if os.IsNotExist(err) {
			return creds, nil
		}
		return nil, err
	}
	if creds.Providers == nil {
		creds.Providers = map[string]string{}
	}
	return creds, nil
}

func saveSetupCredential(envVar, value string) error {
	value = strings.TrimSpace(value)
	if envVar == "" || value == "" {
		return nil
	}
	creds, err := loadSetupCredentials()
	if err != nil {
		creds = &setupCredentials{Providers: map[string]string{}}
	}
	creds.Providers[envVar] = value
	return writeSetupJSON(setupCredentialsPath(), creds)
}

func saveSetupDefaultModel(spec string) error {
	spec = strings.TrimSpace(spec)
	if spec == "" {
		return nil
	}
	creds, err := loadSetupCredentials()
	if err != nil {
		creds = &setupCredentials{Providers: map[string]string{}}
	}
	creds.DefaultModel = spec
	return writeSetupJSON(setupCredentialsPath(), creds)
}

// applySavedSetupCredentials injects saved provider API keys into the current
// process environment without overriding keys already exported by the user.
func applySavedSetupCredentials() (*setupCredentials, error) {
	creds, err := loadSetupCredentials()
	if err != nil {
		return nil, err
	}
	for envVar, val := range creds.Providers {
		if strings.TrimSpace(val) != "" && strings.TrimSpace(os.Getenv(envVar)) == "" {
			_ = os.Setenv(envVar, strings.TrimSpace(val))
		}
	}
	return creds, nil
}

// ensureSetupAgentCredentials runs as the initial setup step: it loads any
// previously saved API key from ~/.config/stackpanel/credentials.json, prompts
// for a key when none is available yet in interactive mode, and queries live
// provider models so the user can choose which model to run.
func ensureSetupAgentCredentials(ctx context.Context, opts *setupFlags, interactive bool, ui *tui.SetupUI) error {
	creds, err := applySavedSetupCredentials()
	if err != nil {
		ui.Warning("Could not read saved API credentials: " + err.Error())
		creds = &setupCredentials{Providers: map[string]string{}}
	}

	// Explicit Pi mode with a model already chosen: only ensure its provider key.
	if opts.experimentalAgent == "pi" && opts.agentModel != "" {
		envVar, err := setupagent.RequiredPiEnvVar(opts.agentModel)
		if err != nil {
			return err
		}
		if strings.TrimSpace(os.Getenv(envVar)) != "" || !interactive {
			return nil
		}
		return promptAndSaveAPIKey(envVar, true, ui)
	}

	// Explicit Pi mode without --agent-model: ensure at least one provider key,
	// then query live models and let the user pick one.
	if opts.experimentalAgent == "pi" && opts.agentModel == "" {
		if !interactive {
			if creds.DefaultModel != "" {
				opts.agentModel = creds.DefaultModel
			}
			return nil
		}
		if !hasAnySetupAPIKey(creds) {
			provider, err := promptProviderChoice(ui, false)
			if err != nil {
				return err
			}
			envVar := providerEnvVar(provider)
			if err := promptAndSaveAPIKey(envVar, true, ui); err != nil {
				return err
			}
		}
		selected, err := queryAndSelectModel(ctx, activeAPIProviders(), creds.DefaultModel, false, ui)
		if err != nil {
			return err
		}
		opts.agentModel = selected
		_ = saveSetupDefaultModel(selected)
		return nil
	}

	if !interactive {
		return nil
	}

	// In auto/codex/claude mode, if a key is already configured:
	// - in auto mode, if no CLI agents are installed or the user previously
	//   selected an API model, query live models and let them pick (with a CLI
	//   option if codex/claude is available).
	if hasAnySetupAPIKey(creds) {
		if opts.experimentalAgent == "auto" {
			hasCLIs := len(setupagent.Discover()) > 0
			if !hasCLIs || creds.DefaultModel != "" {
				selected, err := queryAndSelectModel(ctx, activeAPIProviders(), creds.DefaultModel, hasCLIs, ui)
				if err != nil {
					return err
				}
				if selected != "" {
					opts.experimentalAgent = "pi"
					opts.agentModel = selected
					_ = saveSetupDefaultModel(selected)
				}
			}
		}
		return nil
	}

	const (
		optOpenAI    = "Enter OpenAI API key (OPENAI_API_KEY)"
		optAnthropic = "Enter Anthropic API key (ANTHROPIC_API_KEY)"
		optSkip      = "Skip (use existing CLI login)"
	)
	var options []string
	switch opts.experimentalAgent {
	case "codex":
		options = []string{optOpenAI, optSkip}
	case "claude":
		options = []string{optAnthropic, optSkip}
	default:
		options = []string{optOpenAI, optAnthropic, optSkip}
	}

	ui.Stage(tui.SetupInspect, "API key setup")
	choice, err := ui.Ask(
		"Save an LLM API key for setup so you won't be asked again?",
		"single",
		options,
		[]string{optSkip},
		true,
	)
	if err != nil {
		return err
	}
	if len(choice) == 0 || choice[0] == optSkip {
		return nil
	}
	provider := "openai"
	if choice[0] == optAnthropic {
		provider = "anthropic"
	}
	envVar := providerEnvVar(provider)
	key, err := ui.AskSecret(
		fmt.Sprintf("Paste your %s (leave blank to skip; saved to %s)", envVar, setupCredentialsPath()),
		false,
	)
	if err != nil || key == "" {
		return err
	}

	// Validate the key by querying live models before saving.
	ui.Progress("Querying available " + provider + " models…")
	models, fetchErr := fetchProviderModelsFunc(ctx, provider, key)
	if errors.Is(fetchErr, setupagent.ErrInvalidAPIKey) {
		return fmt.Errorf("%s was rejected by %s; please double-check the key and retry", envVar, provider)
	}
	if err := saveSetupCredential(envVar, key); err != nil {
		ui.Warning("Could not save API key: " + err.Error())
	} else {
		ui.Verified(envVar + " · saved for future runs")
	}
	if err := os.Setenv(envVar, key); err != nil {
		return err
	}

	if fetchErr != nil {
		ui.Warning("Could not query live " + provider + " models (" + firstLine(fetchErr.Error()) + "); showing built-in model catalog.")
		models = setupagent.CatalogModels(provider)
	}
	if opts.experimentalAgent == "auto" && len(models) > 0 {
		selected, err := promptModelPicker(models, creds.DefaultModel, len(setupagent.Discover()) > 0, ui)
		if err != nil {
			return err
		}
		if selected != "" {
			opts.experimentalAgent = "pi"
			opts.agentModel = selected
			_ = saveSetupDefaultModel(selected)
		}
	}
	return nil
}

func promptProviderChoice(ui *tui.SetupUI, allowSkip bool) (string, error) {
	options := []string{"Anthropic (ANTHROPIC_API_KEY)", "OpenAI (OPENAI_API_KEY)"}
	if allowSkip {
		options = append(options, "Skip")
	}
	ui.Stage(tui.SetupInspect, "Configure API provider")
	ans, err := ui.Ask("Which API provider would you like to use?", "single", options, options[:1], true)
	if err != nil {
		return "", err
	}
	if len(ans) == 0 || ans[0] == "Skip" {
		return "", nil
	}
	if strings.HasPrefix(ans[0], "OpenAI") {
		return "openai", nil
	}
	return "anthropic", nil
}

func promptAndSaveAPIKey(envVar string, required bool, ui *tui.SetupUI) error {
	ui.Stage(tui.SetupInspect, "Configure API key")
	key, err := ui.AskSecret(
		fmt.Sprintf("Enter your %s (saved to %s for future runs)", envVar, setupCredentialsPath()),
		required,
	)
	if err != nil || key == "" {
		return err
	}
	if err := saveSetupCredential(envVar, key); err != nil {
		ui.Warning("Could not save API key: " + err.Error())
	} else {
		ui.Verified(envVar + " · saved for future runs")
	}
	return os.Setenv(envVar, key)
}

func queryAndSelectModel(
	ctx context.Context,
	providers []string,
	defaultModel string,
	includeCLIOption bool,
	ui *tui.SetupUI,
) (string, error) {
	var all []setupagent.ModelOption
	for _, provider := range providers {
		envVar := providerEnvVar(provider)
		key := strings.TrimSpace(os.Getenv(envVar))
		if key == "" {
			continue
		}
		ui.Progress("Querying available " + provider + " models…")
		models, err := fetchProviderModelsFunc(ctx, provider, key)
		if errors.Is(err, setupagent.ErrInvalidAPIKey) {
			return "", fmt.Errorf("%s was rejected by %s; update %s or export a valid key", envVar, provider, setupCredentialsPath())
		}
		if err != nil {
			ui.Warning("Could not query live " + provider + " models (" + firstLine(err.Error()) + "); using built-in catalog.")
			models = setupagent.CatalogModels(provider)
		}
		all = append(all, models...)
	}
	if len(all) == 0 {
		return "", errors.New("no models available for configured API keys")
	}
	return promptModelPicker(all, defaultModel, includeCLIOption, ui)
}

func promptModelPicker(models []setupagent.ModelOption, defaultModel string, includeCLIOption bool, ui *tui.SetupUI) (string, error) {
	const optUseCLI = "Use installed CLI agent instead (codex / claude)"
	labels := make([]string, 0, len(models)+1)
	specByLabel := make(map[string]string, len(models))
	defaultLabel := ""
	for _, m := range models {
		label := m.Spec
		if m.Name != "" && m.Name != m.ID {
			label = fmt.Sprintf("%s · %s", m.Spec, m.Name)
		}
		labels = append(labels, label)
		specByLabel[label] = m.Spec
		if defaultModel != "" && m.Spec == defaultModel {
			defaultLabel = label
		}
	}
	if defaultLabel == "" && len(labels) > 0 {
		defaultLabel = labels[0]
	}
	if includeCLIOption {
		labels = append(labels, optUseCLI)
	}
	ans, err := ui.Ask("Choose a model for setup", "single", labels, []string{defaultLabel}, true)
	if err != nil {
		return "", err
	}
	if len(ans) == 0 || ans[0] == optUseCLI {
		return "", nil
	}
	return specByLabel[ans[0]], nil
}

func providerEnvVar(provider string) string {
	if provider == "anthropic" {
		return "ANTHROPIC_API_KEY"
	}
	return "OPENAI_API_KEY"
}

func activeAPIProviders() []string {
	var providers []string
	if strings.TrimSpace(os.Getenv("ANTHROPIC_API_KEY")) != "" {
		providers = append(providers, "anthropic")
	}
	if strings.TrimSpace(os.Getenv("OPENAI_API_KEY")) != "" {
		providers = append(providers, "openai")
	}
	return providers
}

func hasAnySetupAPIKey(creds *setupCredentials) bool {
	for _, envVar := range []string{"OPENAI_API_KEY", "ANTHROPIC_API_KEY"} {
		if strings.TrimSpace(os.Getenv(envVar)) != "" {
			return true
		}
		if creds != nil && strings.TrimSpace(creds.Providers[envVar]) != "" {
			return true
		}
	}
	return false
}
