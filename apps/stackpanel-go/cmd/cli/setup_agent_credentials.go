package cmd

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/darkmatter/stackpanel/stackpanel-go/internal/setupagent"
	"github.com/darkmatter/stackpanel/stackpanel-go/internal/tui"
	"github.com/darkmatter/stackpanel/stackpanel-go/pkg/userconfig"
)

type setupCredentials struct {
	Providers map[string]string `json:"providers,omitempty"`
}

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
// previously saved API key from ~/.config/stackpanel/credentials.json, and if
// no key is available yet in interactive mode, prompts the user to enter and
// save one so future runs do not have to ask again.
func ensureSetupAgentCredentials(opts setupFlags, interactive bool, ui *tui.SetupUI) error {
	creds, err := applySavedSetupCredentials()
	if err != nil {
		ui.Warning("Could not read saved API credentials: " + err.Error())
		creds = &setupCredentials{Providers: map[string]string{}}
	}

	if opts.experimentalAgent == "pi" {
		envVar, err := setupagent.RequiredPiEnvVar(opts.agentModel)
		if err != nil {
			return err
		}
		if strings.TrimSpace(os.Getenv(envVar)) != "" {
			return nil
		}
		if !interactive {
			return nil
		}
		ui.Stage(tui.SetupInspect, "Configure API key for "+opts.agentModel)
		key, err := ui.AskSecret(
			fmt.Sprintf("Enter your %s (saved to %s for future runs)", envVar, setupCredentialsPath()),
			true,
		)
		if err != nil {
			return err
		}
		if err := saveSetupCredential(envVar, key); err != nil {
			ui.Warning("Could not save API key: " + err.Error())
		} else {
			ui.Verified(envVar + " · saved for future runs")
		}
		return os.Setenv(envVar, key)
	}

	if !interactive {
		return nil
	}

	// If any provider key is already present in env or saved on disk, skip prompting.
	if hasAnySetupAPIKey(creds) {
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
	envVar := "OPENAI_API_KEY"
	if choice[0] == optAnthropic {
		envVar = "ANTHROPIC_API_KEY"
	}
	key, err := ui.AskSecret(
		fmt.Sprintf("Paste your %s (leave blank to skip; saved to %s)", envVar, setupCredentialsPath()),
		false,
	)
	if err != nil {
		return err
	}
	if key == "" {
		return nil
	}
	if err := saveSetupCredential(envVar, key); err != nil {
		ui.Warning("Could not save API key: " + err.Error())
	} else {
		ui.Verified(envVar + " · saved for future runs")
	}
	return os.Setenv(envVar, key)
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
