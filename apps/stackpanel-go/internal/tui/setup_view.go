package tui

import (
	"fmt"
	"strings"
	"time"

	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"
)

// Bottom rule only: open top and sides keep the centered column light, with generous padding.
var setupPanelStyle = BoxStyle.BorderTop(false).BorderLeft(false).BorderRight(false).Padding(2, 4)

func setupFileActionStyle(action SetupFileAction) (icon, label string, color lipgloss.Color) {
	switch action {
	case SetupFileCreated:
		return "✚", "created", ColorSuccess
	case SetupFileAdded:
		return "⊕", "added", ColorSecondary
	case SetupFileEdited:
		return "✎", "edited", ColorWarning
	case SetupFileDeleted:
		return SymbolError, "deleted", ColorError
	default:
		label = string(action)
		if label == "" {
			label = "edited"
		}
		return SymbolDot, label, ColorInfo
	}
}

func styleSetupFilePath(path string) string {
	if slash := strings.LastIndex(path, "/"); slash >= 0 && slash < len(path)-1 {
		dir := path[:slash+1]
		base := path[slash+1:]
		return TextSubtle.Render(dir) + lipgloss.NewStyle().Foreground(ColorWhite).Bold(true).Render(base)
	}
	return lipgloss.NewStyle().Foreground(ColorWhite).Bold(true).Render(path)
}

func renderSetupFileChange(change setupFileChange, width int) string {
	icon, label, color := setupFileActionStyle(change.action)
	iconStyle := lipgloss.NewStyle().Foreground(color).Bold(true)
	actionStyle := lipgloss.NewStyle().Foreground(color)
	prefix := iconStyle.Render(icon) + " " + actionStyle.Render(fmt.Sprintf("%-7s", label)) + "  "
	prefixWidth := lipgloss.Width(prefix)
	pathWidth := width - prefixWidth
	if pathWidth <= 4 {
		return ansi.Wrap(prefix+styleSetupFilePath(change.path), width, "")
	}
	if lipgloss.Width(change.path) <= pathWidth {
		return prefix + styleSetupFilePath(change.path)
	}
	// Wrap long paths onto indented continuation lines, styling each line so
	// viewport clipping preserves colors on every visible row.
	wrapped := strings.Split(ansi.Wrap(change.path, pathWidth, ""), "\n")
	indent := strings.Repeat(" ", prefixWidth)
	pathStyle := lipgloss.NewStyle().Foreground(ColorWhite)
	lines := make([]string, len(wrapped))
	for i, part := range wrapped {
		if i == 0 {
			lines[i] = prefix + pathStyle.Render(part)
		} else {
			lines[i] = indent + pathStyle.Render(part)
		}
	}
	return strings.Join(lines, "\n")
}

func (m setupModel) View() string {
	if m.quitting {
		return ""
	}
	return lipgloss.Place(m.width, m.height, lipgloss.Center, lipgloss.Center, m.render())
}

// transcript is what remains in terminal scrollback once the alternate screen
// closes: warnings raised along the way, then the outcome. Any final Studio URL
// is printed on its own unwrapped, unindented line so copying or clicking never
// breaks across a line wrap.
func (m *setupModel) transcript() string {
	var s strings.Builder
	for _, warning := range m.warnings {
		s.WriteString(RenderWarning(warning) + "\n")
	}
	if m.result != "" {
		s.WriteString("\n" + m.render() + "\n")
		if m.resultURL != "" {
			s.WriteString("\n" + m.resultURL + "\n")
		}
	}
	return s.String()
}

// render lays the wizard out as one column of equal-width lines. Place centers
// each line on its own, so ragged lines would lose their left alignment.
func (m *setupModel) render() string {
	width := max(12, min(90, m.width-4))
	padH := setupPanelStyle.GetHorizontalPadding()
	padV := setupPanelStyle.GetVerticalPadding()
	inner := max(6, width-padH)
	wrap := func(s string) string { return ansi.Wrap(s, inner, "") }
	if m.result != "" {
		result := TextBold.Foreground(ColorSecondary).Render("Setup complete")
		if m.resultWarning {
			result = RenderWarning("Setup needs attention")
		}
		for _, verified := range m.verified {
			result += "\n" + RenderSuccess(wrap(verified))
		}
		result += "\n\n" + wrap(m.result)
		if m.identity.root != "" {
			result += "\n\n" + TextSubtle.Render("Repository") + "\n" + wrap(m.identity.root)
		}
		return setupPanelStyle.Width(width).Render(result)
	}
	header := TitleStyle.MarginBottom(0).Render("STACKPANEL") + "  " + TextSubtle.Render("Repository setup")
	if m.identity.root != "" {
		header += "\n" + TextDim.Render(ansi.Truncate(m.identity.root, width, "…"))
	}
	var stages []string
	for i, name := range setupStages {
		label := fmt.Sprintf("%d %s", i+1, name)
		if SetupStage(i) < m.stage {
			label = RenderSuccess(name)
		} else if SetupStage(i) == m.stage {
			label = TextBold.Foreground(ColorSecondary).Render(label)
		} else {
			label = TextDim.Render(label)
		}
		stages = append(stages, label)
	}
	steps := strings.Join(stages, TextDim.Render("  ›  "))
	if lipgloss.Width(steps) > width {
		steps = TextBold.Foreground(ColorSecondary).Render(fmt.Sprintf("%d / %d · %s", m.stage+1, len(setupStages), setupStages[m.stage]))
	}
	header = ansi.Wrap(header, width, "") + "\n\n" + steps

	status := m.spinner.View() + " " + m.progress
	if m.question != nil {
		status = RenderInfo("Your turn")
	}
	meta := time.Since(m.started).Round(time.Second).String()
	if m.identity.agent != "" {
		meta = m.identity.agent + " · " + meta
	}
	status = wrap(status) + "\n" + TextDim.Render(wrap(meta))

	// Keep the controls outside the viewport so a long plan cannot hide Apply,
	// and long lists keep the highlighted option in view as the user moves.
	controls := ""
	help := "Ctrl+D details · Esc cancel"
	if q := m.question; q != nil {
		controls = TextBold.Render(wrap(setupDisplayText(q.prompt))) + "\n"
		if q.kind == "text" {
			m.input.Width = max(1, inner-2)
			controls += m.input.View()
			help = "Enter continue · Esc cancel"
		} else {
			visible := min(5, max(1, m.height-16))
			start := max(0, min(m.cursor-visible+1, len(q.options)-visible))
			end := min(len(q.options), start+visible)
			for i := start; i < end; i++ {
				marker := "  "
				if i == m.cursor {
					marker = "› "
				}
				if q.kind == "multi" {
					if m.selected[i] {
						marker += "[✓] "
					} else {
						marker += "[ ] "
					}
				}
				line := marker + setupDisplayText(q.options[i])
				if indexOf(q.defaults, q.options[i]) >= 0 {
					line += " (default)"
				}
				line = wrap(line)
				if i == m.cursor {
					line = TextBold.Foreground(ColorSecondary).Render(line)
				}
				controls += line + "\n"
			}
			if len(q.options) > visible {
				controls += TextDim.Render(fmt.Sprintf("%d–%d of %d choices", start+1, end, len(q.options))) + "\n"
			}
			controls = strings.TrimSuffix(controls, "\n")
			help = "↑↓ choose · Enter continue · Esc cancel"
			if q.kind == "multi" {
				help = "↑↓ move · Space toggle · Enter continue · Esc cancel"
			}
		}
		if m.validation != "" {
			controls += "\n" + RenderError(wrap(m.validation))
		}
	}

	var body string
	if m.document != "" {
		body = wrap(m.document)
	} else if m.stage == SetupConnect {
		body = m.renderConnectBody(inner, wrap)
	} else if len(m.files) > 0 {
		lines := make([]string, len(m.files))
		for i, change := range m.files {
			lines[i] = renderSetupFileChange(change, inner)
		}
		body = strings.Join(lines, "\n")
	} else if m.question == nil {
		body = wrap("Working on your repository. Ctrl+D shows recent activity.")
	}
	if m.details && len(m.activity) > 0 {
		activity := TextSubtle.Render("Recent activity") + "\n" + wrap(strings.Join(m.activity, "\n"))
		if body != "" {
			body += "\n\n" + activity
		} else {
			body = activity
		}
	}
	if len(m.warnings) > 0 {
		// Wrap before styling so each line carries its own color when scrolled.
		notices := make([]string, len(m.warnings))
		for i, warning := range m.warnings {
			notices[i] = RenderWarning(ansi.Wrap(warning, inner-2, ""))
		}
		if body != "" {
			notices = append(notices, "", body)
		}
		body = strings.Join(notices, "\n")
	}
	if m.stage == SetupConnect && m.question == nil {
		var actions []string
		if m.connect.URL != "" {
			actions = append(actions, "c copy URL")
		}
		if m.onToggleTailscale != nil {
			if m.connect.TailscaleEnabled {
				actions = append(actions, "t Tailscale off")
			} else {
				actions = append(actions, "t Tailscale on")
			}
		}
		if len(actions) > 0 {
			help = strings.Join(actions, " · ") + " · " + help
		}
	}
	if m.document != "" || m.details || len(m.warnings) > 0 || len(m.files) > 0 {
		help = "PgUp/PgDn scroll · " + help
	}
	help = ansi.Wrap(help, width, "")
	// Lines for the panel content (including vertical padding) once header,
	// bottom rule, the gap below it, and help fit. Reserve outer vertical
	// breathing room when the terminal is tall enough.
	outerPad := 0
	if m.height >= 26 {
		outerPad = 2
	}
	room := m.height - lipgloss.Height(header) - lipgloss.Height(help) - 2 - outerPad
	panel := status
	if body != "" {
		// The panel's vertical padding, the status and the gap below it come out of room.
		available := room - padV - lipgloss.Height(status) - 1
		if controls != "" {
			available -= lipgloss.Height(controls) + 1
		}
		m.viewport.Width = inner
		m.viewport.Height = max(1, min(available, lipgloss.Height(body)))
		m.viewport.SetContent(body)
		panel += "\n\n" + m.viewport.View()
	}
	if controls != "" {
		panel += "\n\n" + controls
	}
	// A default height keeps the column from resizing as content comes and goes.
	panel = setupPanelStyle.Width(width).Height(min(30, room)).Render(panel)
	return lipgloss.JoinVertical(lipgloss.Left, header, panel, "", TextDim.Render(help))
}

func (m *setupModel) renderConnectBody(inner int, wrap func(string) string) string {
	c := m.connect
	if c.URL == "" && c.DaemonStatus == "" && c.AgentEndpoint == "" {
		return wrap("Studio will confirm when it connects to your local agent.")
	}

	var lines []string
	if c.DaemonStatus != "" {
		lines = append(lines, TextSubtle.Render("Daemon     ")+wrap(c.DaemonStatus))
	}
	if c.AgentEndpoint != "" {
		lines = append(lines, TextSubtle.Render("Agent      ")+ansi.Truncate(c.AgentEndpoint, max(8, inner-11), "…"))
	}
	if m.onToggleTailscale != nil || c.TailscaleEnabled || c.TailscaleBusy || c.TailscaleError != "" {
		var tsValue string
		switch {
		case c.TailscaleBusy:
			tsValue = SpinnerStyle.Render("updating tailscale serve…")
		case c.TailscaleEnabled:
			tsValue = RenderSuccess("on · serving agent over tailnet")
		default:
			tsValue = TextDim.Render("off · press t for remote access via tailscale serve")
		}
		lines = append(lines, TextSubtle.Render("Tailscale  ")+tsValue)
		if c.TailscaleError != "" {
			lines = append(lines, RenderWarning(ansi.Wrap(c.TailscaleError, max(8, inner-2), "")))
		}
	}
	if c.URL != "" {
		// Never hard-wrap the Studio URL with newlines (which corrupts manual copy).
		// Render a single-line OSC 8 clickable hyperlink and advertise `c` to copy the exact URL.
		urlStyle := lipgloss.NewStyle().Foreground(ColorSecondary).Underline(true)
		displayURL := c.URL
		truncated := false
		if lipgloss.Width(displayURL) > inner {
			displayURL = ansi.Truncate(displayURL, inner, "…")
			truncated = true
		}
		lines = append(lines, "", TextSubtle.Render("Studio URL"))
		lines = append(lines, osc8Link(c.URL, urlStyle.Render(displayURL)))
		if truncated {
			lines = append(lines, TextDim.Render(wrap("Press c to copy the full URL, or click the link above.")))
		}
		if c.BrowserError != "" {
			lines = append(lines, TextDim.Render(wrap(c.BrowserError)))
		}
		if m.copyNotice != "" {
			if m.copyIsErr {
				lines = append(lines, RenderError(wrap(m.copyNotice)))
			} else {
				lines = append(lines, RenderSuccess(wrap(m.copyNotice)))
			}
		}
	}
	lines = append(lines, "", TextDim.Render(wrap("Studio will confirm when it connects to your agent.")))
	return strings.Join(lines, "\n")
}
