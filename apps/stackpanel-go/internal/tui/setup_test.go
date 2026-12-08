package tui

import (
	"bytes"
	"context"
	"io"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"
	"github.com/muesli/termenv"
)

func setupUpdate(m setupModel, messages ...tea.Msg) setupModel {
	for _, msg := range messages {
		updated, _ := m.Update(msg)
		m = updated.(setupModel)
	}
	return m
}

func TestSetupKeyboardChoices(t *testing.T) {
	answer := make(chan setupAnswer, 1)
	m := setupUpdate(newSetupModel(), setupQuestion{kind: "single", options: []string{"Apply", "Revise", "Cancel"}, defaults: []string{"Apply"}, answer: answer})
	setupUpdate(m, tea.KeyMsg{Type: tea.KeyDown}, tea.KeyMsg{Type: tea.KeyEnter})
	if got := <-answer; len(got.values) != 1 || got.values[0] != "Revise" {
		t.Fatalf("arrow key did not select Revise: %+v", got)
	}

	m = setupUpdate(newSetupModel(), setupQuestion{kind: "multi", options: []string{"Postgres", "Redis"}, defaults: []string{"Postgres"}, answer: answer})
	// Deselect the default, select the second item, and submit in option order.
	setupUpdate(m, tea.KeyMsg{Type: tea.KeySpace}, tea.KeyMsg{Type: tea.KeyDown}, tea.KeyMsg{Type: tea.KeySpace}, tea.KeyMsg{Type: tea.KeyEnter})
	if got := <-answer; len(got.values) != 1 || got.values[0] != "Redis" {
		t.Fatalf("checkbox selection was not preserved: %+v", got)
	}
}

func TestSetupTextEditingAndRequiredAnswers(t *testing.T) {
	answer := make(chan setupAnswer, 1)
	m := setupUpdate(newSetupModel(), setupQuestion{kind: "text", required: true, answer: answer}, tea.KeyMsg{Type: tea.KeyEnter})
	if len(answer) != 0 || m.validation == "" {
		t.Fatal("empty required answer was submitted without validation")
	}
	m = setupUpdate(m, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("G界")}, tea.KeyMsg{Type: tea.KeyLeft}, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("o")}, tea.KeyMsg{Type: tea.KeyDelete}, tea.KeyMsg{Type: tea.KeyEnter})
	if got := <-answer; len(got.values) != 1 || got.values[0] != "Go" {
		t.Fatalf("editing at the cursor failed: %+v", got)
	}
	m = setupUpdate(m, setupQuestion{kind: "multi", required: true, options: []string{"Go"}, answer: answer}, tea.KeyMsg{Type: tea.KeyEnter})
	if len(answer) != 0 || !strings.Contains(m.validation, "Space") {
		t.Fatal("required selection silently accepted no options")
	}
}

func TestSetupPlanScrollKeepsApprovalVisible(t *testing.T) {
	m := setupUpdate(newSetupModel(), tea.WindowSizeMsg{Width: 80, Height: 24}, setupDocument(strings.Repeat("A planned file\n", 60)), setupQuestion{prompt: "Apply this plan?", kind: "single", options: []string{"Apply", "Revise", "Cancel"}, answer: make(chan setupAnswer, 1)})
	m = setupUpdate(m, tea.KeyMsg{Type: tea.KeyPgDown})
	if m.viewport.YOffset == 0 || !strings.Contains(m.View(), "Apply this plan?") {
		t.Fatal("long plan did not scroll independently of approval controls")
	}
	for _, size := range []tea.WindowSizeMsg{{Width: 80, Height: 24}, {Width: 42, Height: 24}} {
		m = setupUpdate(m, size)
		if w, h := lipgloss.Size(m.View()); w > size.Width || h > size.Height {
			t.Fatalf("UI overflows %dx%d terminal: %dx%d", size.Width, size.Height, w, h)
		}
	}
}

func TestSetupCentersOpenSidedColumn(t *testing.T) {
	size := tea.WindowSizeMsg{Width: 120, Height: 40}
	view := ansi.Strip(setupUpdate(newSetupModel(), size, setupProgress("Preparing files")).View())
	if w, h := lipgloss.Size(view); w != size.Width || h != size.Height {
		t.Fatalf("UI does not fill the %dx%d terminal: %dx%d", size.Width, size.Height, w, h)
	}
	if strings.ContainsAny(view, "│╭╮╰╯") {
		t.Fatal("panel still draws side borders")
	}
	lines := strings.Split(view, "\n")
	indent := func(line string) int { return len(line) - len(strings.TrimLeft(line, " ")) }
	top, bottom := 0, 0
	for strings.TrimSpace(lines[top]) == "" {
		top++
	}
	for strings.TrimSpace(lines[len(lines)-1-bottom]) == "" {
		bottom++
	}
	rule := lines[top]
	for _, line := range lines {
		if strings.Contains(line, "─") {
			rule = line
			break
		}
	}
	left := indent(rule)
	right := size.Width - lipgloss.Width(strings.TrimRight(rule, " "))
	if top == 0 || top-bottom > 1 || bottom-top > 1 || left == 0 || left-right > 1 || right-left > 1 {
		t.Fatalf("column is not centered: margins top %d, bottom %d, left %d, right %d", top, bottom, left, right)
	}
	if indent(lines[top]) != left {
		t.Fatal("header is centered on its own instead of sharing the column's left edge")
	}
}

func TestSetupPanelKeepsDefaultHeight(t *testing.T) {
	panelHeight := func(m setupModel) int {
		lines := strings.Split(ansi.Strip(m.View()), "\n")
		var rules []int
		headerEnd := -1
		for i, line := range lines {
			if strings.Contains(line, "Discover") {
				headerEnd = i
			}
			if strings.Contains(line, "─") {
				rules = append(rules, i)
			}
		}
		if len(rules) != 1 {
			t.Fatalf("expected only a bottom horizontal rule (no top rule), found %d", len(rules))
		}
		if headerEnd < 0 || rules[0] <= headerEnd {
			t.Fatalf("bottom rule at %d is not below header at %d", rules[0], headerEnd)
		}
		return rules[0] - headerEnd - 1
	}
	working := setupUpdate(newSetupModel(), tea.WindowSizeMsg{Width: 120, Height: 50}, setupProgress("Preparing files"))
	asking := setupUpdate(working, setupQuestion{prompt: "Which agent?", kind: "single", options: []string{"codex", "claude"}, answer: make(chan setupAnswer, 1)})
	if w, a := panelHeight(working), panelHeight(asking); w != 30 || a != 30 {
		t.Fatalf("panel does not keep its default height: %d lines working, %d asking", w, a)
	}
	if setupPanelStyle.GetVerticalPadding() < 4 || setupPanelStyle.GetHorizontalPadding() < 8 {
		t.Fatalf("expected generous panel padding, got vertical=%d horizontal=%d", setupPanelStyle.GetVerticalPadding(), setupPanelStyle.GetHorizontalPadding())
	}
	done := setupUpdate(working, setupFinished{text: "Repository verified."})
	if h := lipgloss.Height(done.transcript()); h > 10 {
		t.Fatalf("summary left in scrollback is padded to %d lines", h)
	}
}

func TestSetupFileChangesVisibleWithoutDetailsWithIconsAndColor(t *testing.T) {
	prevProfile := lipgloss.ColorProfile()
	lipgloss.SetColorProfile(termenv.TrueColor)
	defer lipgloss.SetColorProfile(prevProfile)

	m := setupUpdate(
		newSetupModel(),
		tea.WindowSizeMsg{Width: 100, Height: 30},
		setupStage{SetupApply, "Applying files…"},
		setupFileChange{action: SetupFileCreated, path: "flake.nix"},
		setupFileChange{action: SetupFileAdded, path: "apps/web/package.json"},
		setupFileChange{action: SetupFileEdited, path: ".stack/config.nix"},
		setupFileChange{action: SetupFileDeleted, path: "legacy/old.nix"},
	)
	if m.details {
		t.Fatal("details should remain off by default")
	}
	raw := m.View()
	if !strings.Contains(raw, "\x1b[") {
		t.Fatal("file log lines should be rendered with ANSI colors")
	}
	plain := ansi.Strip(raw)
	for _, want := range []string{
		"✚", "created", "flake.nix",
		"⊕", "added", "apps/web/package.json",
		"✎", "edited", ".stack/config.nix",
		SymbolError, "deleted", "legacy/old.nix",
	} {
		if !strings.Contains(plain, want) {
			t.Fatalf("view without Ctrl+D is missing %q:\n%s", want, plain)
		}
	}
	if !strings.Contains(plain, "PgUp/PgDn scroll") {
		t.Fatalf("help should advertise scrolling when file logs are present:\n%s", plain)
	}

	// Verify auto-follow keeps the latest file changes visible as the log grows.
	for i := 0; i < 30; i++ {
		m = setupUpdate(m, setupFileChange{action: SetupFileCreated, path: "dir/file-" + string(rune('a'+i%26)) + ".nix"})
	}
	m = setupUpdate(m, setupFileChange{action: SetupFileEdited, path: "final/latest.nix"})
	if !strings.Contains(ansi.Strip(m.View()), "final/latest.nix") {
		t.Fatalf("latest file change was not auto-scrolled into view:\n%s", ansi.Strip(m.View()))
	}
	// Fits cleanly even on narrow terminals with long paths.
	m = setupUpdate(m, tea.WindowSizeMsg{Width: 42, Height: 24}, setupFileChange{action: SetupFileCreated, path: "apps/web/src/components/settings/database-panel.tsx"})
	if w, h := lipgloss.Size(m.View()); w > 42 || h > 24 {
		t.Fatalf("file log view overflows 42x24 terminal: %dx%d", w, h)
	}
}

func TestSetupWarningsStayVisibleAndReachScrollback(t *testing.T) {
	if m := newSetupModel(); m.transcript() != "" {
		t.Fatalf("a quiet run left output behind: %q", m.transcript())
	}
	m := setupUpdate(newSetupModel(), setupWarning("claude returned malformed setup JSON"), setupStage{SetupApply, "Writing files"})
	if !strings.Contains(m.View(), "malformed setup JSON") {
		t.Fatal("warning disappeared with the stage")
	}
	closed := setupUpdate(m, setupClosed{})
	if closed.View() != "" || !strings.Contains(closed.transcript(), "malformed setup JSON") {
		t.Fatal("warning did not outlive the closed wizard")
	}
	done := setupUpdate(m, setupVerified("Repository · 3 doctor checks passed"), setupFinished{text: "Repository verified."})
	transcript := done.transcript()
	for _, want := range []string{"malformed setup JSON", "Setup complete", "3 doctor checks passed", "Repository verified."} {
		if !strings.Contains(transcript, want) {
			t.Fatalf("scrollback is missing %q: %s", want, transcript)
		}
	}
}

func TestSetupDetailsAndCancellation(t *testing.T) {
	answer := make(chan setupAnswer, 1)
	m := setupUpdate(newSetupModel(), setupProgress("Preparing files"), setupActivity("a long shell command"))
	if strings.Contains(m.View(), "a long shell command") {
		t.Fatal("tool detail replaced the quiet progress view")
	}
	m = setupUpdate(m, tea.KeyMsg{Type: tea.KeyCtrlD})
	if !strings.Contains(m.View(), "a long shell command") {
		t.Fatal("details cannot be expanded")
	}
	m = setupUpdate(m, setupQuestion{kind: "text", answer: answer}, tea.KeyMsg{Type: tea.KeyEsc})
	if got := <-answer; got.err != context.Canceled || m.View() != "" {
		t.Fatal("cancel did not unblock the question and clear the UI")
	}
}

func TestSetupPlainOutputAndControlSequences(t *testing.T) {
	var out bytes.Buffer
	ui := NewSetupUI(context.Background(), false, &out)
	defer ui.Close()
	ui.Stage(SetupApply, "Creating \x1b[31mfiles\x1b[0m")
	ui.FileChange(SetupFileCreated, "flake.nix")
	ui.Activity("\x1b]52;c;payload\aSafe\x00")
	ui.ShowResult("Verified")
	if out.String() != "Creating files\ncreated flake.nix\nSafe\nVerified\n" {
		t.Fatalf("redirected output contains styling or controls: %q", out.String())
	}
	if _, err := ui.Ask("Required", "text", nil, nil, true); err == nil {
		t.Fatal("noninteractive required input silently accepted")
	}
}

func TestSetupWarningDoesNotClaimCompletion(t *testing.T) {
	m := setupUpdate(newSetupModel(), setupFinished{text: "Run doctor --onboarding again", warning: true})
	view := m.View()
	if !strings.Contains(view, "Setup needs attention") || strings.Contains(view, "Setup complete") || !strings.Contains(view, "doctor --onboarding") {
		t.Fatalf("unverified setup rendered as success: %s", view)
	}
}

func TestSetupConnectURLCopyAndTailscaleToggle(t *testing.T) {
	prevCopy := clipboardCopyFunc
	defer func() { clipboardCopyFunc = prevCopy }()

	var copied string
	clipboardCopyFunc = func(text string, _ io.Writer) error {
		copied = text
		return nil
	}

	var toggled []bool
	longURL := "https://stackpanel.com/studio?agent=http%3A%2F%2F127.0.0.1%3A9876&project=a1b2c3d4&setup=" + strings.Repeat("a", 64)

	m := setupUpdate(
		newSetupModel(),
		tea.WindowSizeMsg{Width: 90, Height: 30},
		setupStage{SetupConnect, "Open Studio and pair with your agent"},
		setupTailscaleToggleHandler{fn: func(enable bool) { toggled = append(toggled, enable) }},
		setupConnectMsg{
			URL: longURL,
		},
	)

	rawView := m.View()
	// OSC 8 hyperlink preserves the exact unbroken URL target.
	if !strings.Contains(rawView, "\x1b]8;;"+longURL+"\x1b\\") {
		t.Fatalf("connect view missing OSC 8 hyperlink for exact URL:\n%q", rawView)
	}
	plain := ansi.Strip(rawView)
	if !strings.Contains(plain, "c copy URL") || !strings.Contains(plain, "t Tailscale on") {
		t.Fatalf("help bar missing copy/tailscale keybinds:\n%s", plain)
	}
	if strings.Contains(plain, "Daemon") {
		t.Fatalf("connect URL view should stay focused on the URL, not cram daemon metadata:\n%s", plain)
	}

	// Press 'c' to copy the exact unbroken URL.
	updated, cmd := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("c")})
	m = updated.(setupModel)
	if cmd == nil {
		t.Fatal("pressing c did not return a copy command")
	}
	msg := cmd()
	m = setupUpdate(m, msg)
	if copied != longURL {
		t.Fatalf("copied URL = %q, want exact %q", copied, longURL)
	}
	if !strings.Contains(ansi.Strip(m.View()), "Copied Studio URL") {
		t.Fatalf("missing copy confirmation notice:\n%s", ansi.Strip(m.View()))
	}

	// Press 't' to toggle Tailscale on.
	updated, cmd = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("t")})
	m = updated.(setupModel)
	if !m.connect.TailscaleBusy || cmd == nil {
		t.Fatal("pressing t did not initiate Tailscale toggle")
	}
	cmd()
	if len(toggled) != 1 || !toggled[0] {
		t.Fatalf("expected toggle(true), got %v", toggled)
	}

	// Final transcript must print the URL on its own unwrapped, unindented line.
	done := setupUpdate(m, setupFinished{text: "Repository, global agent, and Studio verified.", url: longURL})
	transcript := done.transcript()
	foundExactLine := false
	for _, line := range strings.Split(transcript, "\n") {
		if line == longURL {
			foundExactLine = true
			break
		}
	}
	if !foundExactLine {
		t.Fatalf("final transcript did not contain the exact unwrapped URL on its own line:\n%s", transcript)
	}
}

func TestSetupYesNoKeyShortcuts(t *testing.T) {
	answer := make(chan setupAnswer, 1)
	m := setupUpdate(
		newSetupModel(),
		setupStage{SetupConnect, "Connecting…"},
		setupQuestion{prompt: "Expose over Tailscale?", kind: "single", options: []string{"Yes", "No"}, defaults: []string{"No"}, required: true, answer: answer},
	)
	if !strings.Contains(ansi.Strip(m.View()), "y/n") {
		t.Fatalf("expected y/n shortcut hint in help bar:\n%s", ansi.Strip(m.View()))
	}
	setupUpdate(m, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("y")})
	if got := <-answer; len(got.values) != 1 || got.values[0] != "Yes" {
		t.Fatalf("pressing y did not submit Yes: %+v", got)
	}

	answer = make(chan setupAnswer, 1)
	m = setupUpdate(
		newSetupModel(),
		setupQuestion{prompt: "Install agent service?", kind: "single", options: []string{"Yes", "No"}, defaults: []string{"Yes"}, required: true, answer: answer},
	)
	setupUpdate(m, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("n")})
	if got := <-answer; len(got.values) != 1 || got.values[0] != "No" {
		t.Fatalf("pressing n did not submit No: %+v", got)
	}
}

func TestSetupSecretInputMasksKeyAndSubmitsExactValue(t *testing.T) {
	answer := make(chan setupAnswer, 1)
	m := setupUpdate(
		newSetupModel(),
		setupQuestion{prompt: "Enter OPENAI_API_KEY", kind: "secret", required: true, answer: answer},
		tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("sk-secret-1234")},
	)
	plain := ansi.Strip(m.View())
	if strings.Contains(plain, "sk-secret-1234") {
		t.Fatalf("secret input leaked plaintext into view:\n%s", plain)
	}
	if !strings.Contains(plain, "•") {
		t.Fatalf("secret input did not render masked characters:\n%s", plain)
	}
	setupUpdate(m, tea.KeyMsg{Type: tea.KeyEnter})
	if got := <-answer; len(got.values) != 1 || got.values[0] != "sk-secret-1234" {
		t.Fatalf("secret input did not submit exact value: %+v", got)
	}
}
