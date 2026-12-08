package cmd

import (
	"bufio"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"unicode"

	"github.com/darkmatter/stackpanel/stackpanel-go/internal/setupagent"
	"github.com/darkmatter/stackpanel/stackpanel-go/internal/tui"
)

type setupSOPSConfig struct {
	Skipped              bool     `json:"skipped"`
	KeepExisting         bool     `json:"keepExisting,omitempty"`
	RecipientName        string   `json:"recipientName,omitempty"`
	PublicKey            string   `json:"publicKey,omitempty"`
	KeySourceType        string   `json:"keySourceType,omitempty"` // "user-key-path", "repo-key-path", "ssh-ed25519", "manual"
	KeySourcePath        string   `json:"keySourcePath,omitempty"`
	AutoGenerateLocalKey bool     `json:"autoGenerateLocalKey,omitempty"`
	Environments         []string `json:"environments,omitempty"`
	KMSKeyARN            string   `json:"kmsKeyArn,omitempty"`
}

type detectedSOPSKey struct {
	publicKey  string
	sourceType string
	sourcePath string
	label      string
}

// runSetupSOPSWalkthrough always walks the user through SOPS secrets setup
// (with an option to skip) before inspection/planning, and records the result
// in state.SOPS, conversation history, and agent constraints.
func runSetupSOPSWalkthrough(
	ctx context.Context,
	root string,
	ui *tui.SetupUI,
	state *setupManifest,
) error {
	ui.Stage(tui.SetupInspect, "Configuring SOPS encrypted secrets…")

	existingSOPS := false
	if _, err := os.Stat(filepath.Join(root, ".sops.yaml")); err == nil {
		existingSOPS = true
	}

	if existingSOPS {
		ans, err := ui.Ask(
			"A .sops.yaml already exists in this repository. Reconfigure SOPS secrets?",
			"single",
			[]string{"Keep existing (skip)", "Reconfigure"},
			[]string{"Keep existing (skip)"},
			true,
		)
		if err != nil {
			return err
		}
		if len(ans) == 0 || ans[0] != "Reconfigure" {
			cfg := &setupSOPSConfig{Skipped: true, KeepExisting: true}
			return commitSetupSOPS(state, cfg)
		}
	} else {
		ans, err := ui.Ask(
			"Set up SOPS encrypted secrets for this repository?",
			"single",
			[]string{"Yes", "Skip"},
			[]string{"Yes"},
			true,
		)
		if err != nil {
			return err
		}
		if len(ans) == 0 || ans[0] != "Yes" {
			cfg := &setupSOPSConfig{Skipped: true}
			return commitSetupSOPS(state, cfg)
		}
	}

	// Detect existing local public keys without ever passing private keys to the agent.
	detected := detectLocalSOPSKeys(root)
	var options []string
	choiceMap := map[string]detectedSOPSKey{}
	for _, k := range detected {
		options = append(options, k.label)
		choiceMap[k.label] = k
	}
	const (
		optGenerateLocal = "Generate a new repo-local AGE key (.stack/keys/local.txt)"
		optManualKey     = "Enter an AGE or SSH public key manually"
		optSkipSOPS      = "Skip SOPS setup"
	)
	options = append(options, optGenerateLocal, optManualKey, optSkipSOPS)
	defaultChoice := options[0]

	keyAns, err := ui.Ask(
		"Which key should SOPS use to encrypt secrets for this repository?",
		"single",
		options,
		[]string{defaultChoice},
		true,
	)
	if err != nil {
		return err
	}
	if len(keyAns) == 0 || keyAns[0] == optSkipSOPS {
		return commitSetupSOPS(state, &setupSOPSConfig{Skipped: true})
	}

	cfg := &setupSOPSConfig{
		RecipientName: defaultSOPSRecipientName(),
	}
	switch choice := keyAns[0]; choice {
	case optGenerateLocal:
		pubKey, generated, genErr := ensureRepoLocalAGEKey(ctx, root)
		if genErr != nil {
			ui.Warning("Could not pre-generate .stack/keys/local.txt (" + genErr.Error() + "); nix develop will generate it on shell entry.")
			cfg.AutoGenerateLocalKey = true
		} else {
			cfg.PublicKey = pubKey
			if generated {
				ui.FileChange(tui.SetupFileCreated, ".stack/keys/local.txt")
			}
		}
		cfg.KeySourceType = "repo-key-path"
		cfg.KeySourcePath = ".stack/keys/local.txt"
	case optManualKey:
		pubAns, err := ui.Ask(
			"Paste your AGE (age1...) or SSH Ed25519 (ssh-ed25519 ...) public key (leave blank to skip)",
			"text",
			nil,
			nil,
			false,
		)
		if err != nil {
			return err
		}
		if len(pubAns) == 0 || strings.TrimSpace(pubAns[0]) == "" {
			return commitSetupSOPS(state, &setupSOPSConfig{Skipped: true})
		}
		pub := strings.TrimSpace(pubAns[0])
		if !isValidSOPSPublicKey(pub) {
			ui.Warning("Unrecognized public key format (expected age1... or ssh-ed25519 ...); skipping SOPS setup.")
			return commitSetupSOPS(state, &setupSOPSConfig{Skipped: true})
		}
		cfg.PublicKey = pub
		cfg.KeySourceType = "manual"
	default:
		picked := choiceMap[choice]
		cfg.PublicKey = picked.publicKey
		cfg.KeySourceType = picked.sourceType
		cfg.KeySourcePath = picked.sourcePath
	}

	envAns, err := ui.Ask(
		"Which secret environments should SOPS configure?",
		"multi",
		[]string{"dev", "staging", "prod"},
		[]string{"dev", "prod"},
		true,
	)
	if err != nil {
		return err
	}
	cfg.Environments = envAns

	kmsChoice, err := ui.Ask(
		"Add an AWS KMS key ARN for CI/production decryption?",
		"single",
		[]string{"No (skip)", "Yes"},
		[]string{"No (skip)"},
		true,
	)
	if err != nil {
		return err
	}
	if len(kmsChoice) > 0 && kmsChoice[0] == "Yes" {
		arnAns, err := ui.Ask(
			"AWS KMS key ARN (e.g. arn:aws:kms:us-east-1:123456789012:key/...) — leave blank to skip",
			"text",
			nil,
			nil,
			false,
		)
		if err != nil {
			return err
		}
		if len(arnAns) > 0 {
			cfg.KMSKeyARN = strings.TrimSpace(arnAns[0])
		}
	}

	return commitSetupSOPS(state, cfg)
}

func commitSetupSOPS(state *setupManifest, cfg *setupSOPSConfig) error {
	state.SOPS = cfg
	q := setupagent.Question{
		ID:     "sops-setup",
		Prompt: "Set up SOPS encrypted secrets for this repository?",
		Kind:   "single",
		Options: []string{
			"Yes",
			"Skip",
		},
	}
	val := "Yes"
	if cfg.Skipped {
		val = "Skip"
		if cfg.KeepExisting {
			val = "Keep existing .sops.yaml"
		}
	}
	ans := setupagent.Answer{ID: q.ID, Values: []string{val}}
	state.Conversation = append(state.Conversation, setupagent.Exchange{Question: q, Answer: ans})
	state.Request.Conversation = append(state.Request.Conversation, setupagent.Exchange{Question: q, Answer: ans})
	state.Request.Answers = append(state.Request.Answers, ans)

	directive := formatSOPSConstraint(cfg)
	if strings.TrimSpace(state.Request.Constraints) == "" {
		state.Request.Constraints = directive
	} else if !strings.Contains(state.Request.Constraints, directive) {
		state.Request.Constraints = state.Request.Constraints + "\n" + directive
	}
	return state.save()
}

func formatSOPSConstraint(cfg *setupSOPSConfig) string {
	if cfg == nil {
		return ""
	}
	if cfg.Skipped {
		if cfg.KeepExisting {
			return "SOPS setup: keep existing .sops.yaml (skipped reconfiguration)."
		}
		return "SOPS setup: skipped by user (do not ask SOPS questions or invent placeholder recipients/keys)."
	}
	var parts []string
	parts = append(parts, "SOPS setup: enabled (backend = \"sops\")")
	if cfg.RecipientName != "" && cfg.PublicKey != "" {
		parts = append(parts, fmt.Sprintf("recipient %q public-key = %q", cfg.RecipientName, cfg.PublicKey))
	} else if cfg.AutoGenerateLocalKey {
		parts = append(parts, "use repo-local AGE key (.stack/keys/local.txt auto-generated on nix develop)")
	}
	if cfg.KeySourceType != "" && cfg.KeySourcePath != "" {
		parts = append(parts, fmt.Sprintf("key source: %s (%s)", cfg.KeySourceType, cfg.KeySourcePath))
	}
	if len(cfg.Environments) > 0 {
		parts = append(parts, "environments/creation-rules: "+strings.Join(cfg.Environments, ", "))
	}
	if cfg.KMSKeyARN != "" {
		parts = append(parts, fmt.Sprintf("AWS KMS key ARN: %q", cfg.KMSKeyARN))
	}
	return strings.Join(parts, "; ") + "."
}

func detectLocalSOPSKeys(root string) []detectedSOPSKey {
	var found []detectedSOPSKey
	seen := map[string]bool{}
	add := func(k detectedSOPSKey) {
		if k.publicKey == "" || seen[k.publicKey] {
			return
		}
		seen[k.publicKey] = true
		found = append(found, k)
	}

	home, _ := os.UserHomeDir()
	// 1. Existing user AGE key files (reads ONLY the "# public key: age1..." comment).
	var agePaths []struct{ path, display string }
	if envPath := strings.TrimSpace(os.Getenv("SOPS_AGE_KEY_FILE")); envPath != "" {
		agePaths = append(agePaths, struct{ path, display string }{envPath, envPath})
	}
	if home != "" {
		if runtime.GOOS == "darwin" {
			p := filepath.Join(home, "Library", "Application Support", "sops", "age", "keys.txt")
			agePaths = append(agePaths, struct{ path, display string }{p, "$HOME/Library/Application Support/sops/age/keys.txt"})
		}
		if xdg := strings.TrimSpace(os.Getenv("XDG_CONFIG_HOME")); xdg != "" {
			p := filepath.Join(xdg, "sops", "age", "keys.txt")
			agePaths = append(agePaths, struct{ path, display string }{p, p})
		}
		p := filepath.Join(home, ".config", "sops", "age", "keys.txt")
		agePaths = append(agePaths, struct{ path, display string }{p, "$HOME/.config/sops/age/keys.txt"})
	}
	for _, cand := range agePaths {
		if pub := readAGEPublicKeyComment(cand.path); pub != "" {
			add(detectedSOPSKey{
				publicKey:  pub,
				sourceType: "user-key-path",
				sourcePath: cand.display,
				label:      fmt.Sprintf("Use existing user AGE key (%s)", shortPublicKey(pub)),
			})
		}
	}

	// 2. Existing repo-local AGE key (.stack/keys/local.txt).
	if root != "" {
		localPath := filepath.Join(root, ".stack", "keys", "local.txt")
		if pub := readAGEPublicKeyComment(localPath); pub != "" {
			add(detectedSOPSKey{
				publicKey:  pub,
				sourceType: "repo-key-path",
				sourcePath: ".stack/keys/local.txt",
				label:      fmt.Sprintf("Use existing repo AGE key (.stack/keys/local.txt, %s)", shortPublicKey(pub)),
			})
		}
	}

	// 3. Existing SSH Ed25519 public key (~/.ssh/id_ed25519.pub).
	if home != "" {
		sshPubPath := filepath.Join(home, ".ssh", "id_ed25519.pub")
		if pub := readSSHEd25519PublicKey(sshPubPath); pub != "" {
			add(detectedSOPSKey{
				publicKey:  pub,
				sourceType: "ssh-ed25519",
				sourcePath: "$HOME/.ssh/id_ed25519",
				label:      "Use existing SSH Ed25519 key (~/.ssh/id_ed25519.pub)",
			})
		}
	}
	return found
}

// readAGEPublicKeyComment extracts only the "# public key: age1..." header from
// an age key file; private key lines (AGE-SECRET-KEY-...) are never returned.
func readAGEPublicKeyComment(path string) string {
	f, err := os.Open(path)
	if err != nil {
		return ""
	}
	defer f.Close()
	scanner := bufio.NewScanner(f)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		const prefix = "# public key:"
		if strings.HasPrefix(line, prefix) {
			pub := strings.TrimSpace(strings.TrimPrefix(line, prefix))
			if strings.HasPrefix(pub, "age1") && !strings.ContainsAny(pub, " \t") {
				return pub
			}
		}
	}
	return ""
}

func readSSHEd25519PublicKey(path string) string {
	data, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	for _, line := range strings.Split(string(data), "\n") {
		fields := strings.Fields(line)
		if len(fields) >= 2 && fields[0] == "ssh-ed25519" {
			return fields[0] + " " + fields[1]
		}
	}
	return ""
}

func isValidSOPSPublicKey(pub string) bool {
	if strings.HasPrefix(pub, "age1") && len(pub) > 20 && !strings.ContainsAny(pub, " \t\n\r") {
		return true
	}
	fields := strings.Fields(pub)
	return len(fields) >= 2 && fields[0] == "ssh-ed25519" && len(fields[1]) > 20
}

func shortPublicKey(pub string) string {
	if len(pub) <= 18 {
		return pub
	}
	return pub[:10] + "…" + pub[len(pub)-6:]
}

func defaultSOPSRecipientName() string {
	raw := strings.TrimSpace(os.Getenv("USER"))
	if raw == "" {
		return "local"
	}
	var b strings.Builder
	for _, r := range raw {
		if unicode.IsLetter(r) || unicode.IsDigit(r) || r == '_' || r == '-' {
			b.WriteRune(unicode.ToLower(r))
		}
	}
	if b.Len() == 0 {
		return "local"
	}
	return b.String()
}

func ensureRepoLocalAGEKey(ctx context.Context, root string) (pubKey string, created bool, err error) {
	keyPath := filepath.Join(root, ".stack", "keys", "local.txt")
	if pub := readAGEPublicKeyComment(keyPath); pub != "" {
		return pub, false, nil
	}
	ageKeygen, err := exec.LookPath("age-keygen")
	if err != nil {
		return "", false, fmt.Errorf("age-keygen not found in PATH")
	}
	if err := os.MkdirAll(filepath.Dir(keyPath), 0o700); err != nil {
		return "", false, err
	}
	cmd := exec.CommandContext(ctx, ageKeygen, "-o", keyPath)
	if out, err := cmd.CombinedOutput(); err != nil {
		return "", false, fmt.Errorf("age-keygen failed: %s (%w)", strings.TrimSpace(string(out)), err)
	}
	_ = os.Chmod(keyPath, 0o600)
	pub := readAGEPublicKeyComment(keyPath)
	if pub == "" {
		return "", true, fmt.Errorf("generated key missing public key header")
	}
	return pub, true, nil
}
