package tui

import (
	"context"
	"fmt"
	"io"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/charmbracelet/bubbles/spinner"
	"github.com/charmbracelet/bubbles/textinput"
	"github.com/charmbracelet/bubbles/viewport"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"
)

// SetupUI owns terminal input and rendering for the whole setup conversation.
type SetupUI struct {
	ctx     context.Context
	cancel  context.CancelFunc
	out     io.Writer
	program *tea.Program
	done    chan struct{}
	mu      sync.Mutex
}

type SetupStage int

const (
	SetupInspect SetupStage = iota
	SetupPlan
	SetupApply
	SetupVerify
	SetupConnect
)

var setupStages = []string{"Discover", "Plan", "Set up", "Doctor", "Studio"}

type SetupFileAction string

const (
	SetupFileAdded   SetupFileAction = "added"
	SetupFileCreated SetupFileAction = "created"
	SetupFileEdited  SetupFileAction = "edited"
	SetupFileDeleted SetupFileAction = "deleted"
)

type setupProgress string
type setupActivity string
type setupFileChange struct {
	action SetupFileAction
	path   string
}
type setupWarning string
type setupDocument string
type setupFinished struct {
	text    string
	url     string
	warning bool
}
type setupVerified string
type setupClosed struct{}
type setupStage struct {
	stage SetupStage
	text  string
}

// SetupConnectState holds live connection details shown on the final Studio URL step.
type SetupConnectState struct {
	URL              string
	TailscaleEnabled bool
	TailscaleBusy    bool
	TailscaleURL     string
	TailscaleError   string
	BrowserError     string
}

type setupConnectMsg SetupConnectState
type setupTailscaleToggleHandler struct {
	fn func(enable bool)
}
type setupCopyResult struct {
	notice string
	isErr  bool
}
type setupIdentity struct{ root, agent string }
type setupQuestion struct {
	prompt   string
	kind     string
	options  []string
	defaults []string
	required bool
	answer   chan setupAnswer
}
type setupAnswer struct {
	values []string
	err    error
}
type setupModel struct {
	width, height int
	identity      setupIdentity
	stage         SetupStage
	progress      string
	activity      []string
	files         []setupFileChange
	warnings      []string
	details       bool
	document      string
	question      *setupQuestion
	cursor        int
	selected      map[int]bool
	validation    string
	input         textinput.Model
	viewport      viewport.Model
	spinner       spinner.Model
	started       time.Time
	quitting          bool
	result            string
	resultURL         string
	resultWarning     bool
	verified          []string
	connect           SetupConnectState
	onToggleTailscale func(enable bool)
	copyNotice        string
	copyIsErr         bool
	out               io.Writer
}

func newSetupModel() setupModel {
	input := textinput.New()
	input.Prompt = "› "
	input.PromptStyle = SpinnerStyle
	input.CharLimit = 0
	s := spinner.New(spinner.WithSpinner(spinner.Dot), spinner.WithStyle(SpinnerStyle))
	return setupModel{width: 80, height: 24, input: input, spinner: s,
		viewport: viewport.New(70, 8), started: time.Now()}
}

func (m setupModel) Init() tea.Cmd { return m.spinner.Tick }
func (m setupModel) Update(message tea.Msg) (tea.Model, tea.Cmd) {
	var cmd tea.Cmd
	follow := false
	switch msg := message.(type) {
	case setupVerified:
		m.verified = append(m.verified, string(msg))
	case setupFinished:
		m.result, m.resultURL, m.resultWarning = msg.text, msg.url, msg.warning
		return m, tea.Quit
	case setupConnectMsg:
		prevURL := m.connect.URL
		m.connect = SetupConnectState(msg)
		if m.connect.URL != prevURL {
			m.copyNotice, m.copyIsErr = "", false
		}
	case setupTailscaleToggleHandler:
		m.onToggleTailscale = msg.fn
	case setupCopyResult:
		m.copyNotice, m.copyIsErr = msg.notice, msg.isErr
	case setupClosed:
		m.quitting = true
		return m, tea.Quit
	case tea.WindowSizeMsg:
		m.width, m.height = msg.Width, msg.Height
	case setupIdentity:
		m.identity = msg
	case setupStage:
		m.stage, m.progress = msg.stage, msg.text
		m.document = ""
		if len(m.files) > 0 && !m.details && msg.stage != SetupConnect {
			follow = true
		} else {
			m.viewport.GotoTop()
		}
	case setupProgress:
		m.progress = string(msg)
	case setupActivity:
		m.activity = append(m.activity, string(msg))
		if len(m.activity) > 40 {
			m.activity = m.activity[len(m.activity)-40:]
		}
	case setupFileChange:
		atBottom := m.viewport.AtBottom()
		m.files = append(m.files, msg)
		if len(m.files) > 200 {
			m.files = m.files[len(m.files)-200:]
		}
		follow = atBottom && m.document == "" && !m.details && m.stage != SetupConnect
	case setupWarning:
		m.warnings = append(m.warnings, string(msg))
		m.viewport.GotoTop()
	case setupDocument:
		m.document = string(msg)
		m.viewport.GotoTop()
	case setupQuestion:
		m.question, m.cursor, m.validation = &msg, 0, ""
		m.selected = make(map[int]bool)
		m.input.Reset()
		m.input.Placeholder = "Type your answer…"
		for i, option := range msg.options {
			if indexOf(msg.defaults, option) >= 0 {
				m.selected[i] = true
				m.cursor = i
			}
		}
		if msg.kind == "text" || msg.kind == "secret" {
			if msg.kind == "secret" {
				m.input.EchoMode = textinput.EchoPassword
				m.input.EchoCharacter = '•'
				m.input.Placeholder = "Paste API key…"
			} else {
				m.input.EchoMode = textinput.EchoNormal
				if len(msg.defaults) > 0 {
					m.input.Placeholder = setupDisplayText(msg.defaults[0])
				}
			}
			cmd = m.input.Focus()
		}
	case tea.KeyMsg:
		switch msg.String() {
		case "ctrl+c", "esc":
			if m.question != nil {
				m.question.answer <- setupAnswer{err: context.Canceled}
				m.question = nil
			}
			m.quitting = true
			return m, tea.Quit
		case "ctrl+d":
			m.details = !m.details
			m.viewport.GotoTop()
		case "pgup", "pgdown":
			m.viewport, cmd = m.viewport.Update(msg)
		default:
			if m.question == nil {
				if m.stage == SetupConnect {
					switch msg.String() {
					case "c":
						if m.connect.URL != "" {
							urlToCopy := m.connect.URL
							out := m.out
							cmd = func() tea.Msg {
								if err := clipboardCopyFunc(urlToCopy, out); err != nil {
									return setupCopyResult{notice: "Could not copy URL: " + err.Error(), isErr: true}
								}
								return setupCopyResult{notice: "Copied Studio URL to clipboard"}
							}
							break
						}
					case "t":
						if m.onToggleTailscale != nil && !m.connect.TailscaleBusy {
							next := !m.connect.TailscaleEnabled
							m.connect.TailscaleBusy = true
							m.connect.TailscaleError = ""
							m.copyNotice, m.copyIsErr = "", false
							toggle := m.onToggleTailscale
							cmd = func() tea.Msg {
								toggle(next)
								return nil
							}
							break
						}
					}
					if cmd != nil {
						break
					}
				}
				m.viewport, cmd = m.viewport.Update(msg)
				break
			}
			if msg.Type == tea.KeyEnter {
				m.submit()
			} else if m.question.kind == "text" || m.question.kind == "secret" {
				m.input, cmd = m.input.Update(msg)
				m.validation = ""
			} else {
				switch msg.String() {
				case "up", "k":
					m.cursor = max(0, m.cursor-1)
				case "down", "j":
					m.cursor = min(len(m.question.options)-1, m.cursor+1)
				case "y", "Y":
					if m.question.kind == "single" {
						if yesIdx, _, ok := yesNoIndices(m.question.options); ok {
							m.cursor = yesIdx
							m.submit()
							break
						}
					}
				case "n", "N":
					if m.question.kind == "single" {
						if _, noIdx, ok := yesNoIndices(m.question.options); ok {
							m.cursor = noIdx
							m.submit()
							break
						}
					}
				case "s", "S":
					if m.question.kind == "single" {
						if _, noIdx, ok := yesNoIndices(m.question.options); ok && strings.Contains(strings.ToLower(m.question.options[noIdx]), "skip") {
							m.cursor = noIdx
							m.submit()
							break
						}
					}
				case " ":
					if m.question.kind == "multi" {
						m.selected[m.cursor] = !m.selected[m.cursor]
					}
				}
				m.validation = ""
			}
		}
	case spinner.TickMsg:
		m.spinner, cmd = m.spinner.Update(msg)
	default:
		if m.question != nil && (m.question.kind == "text" || m.question.kind == "secret") {
			m.input, cmd = m.input.Update(message)
		}
	}
	m.render() // Keep viewport dimensions/content current for the next key event.
	if follow {
		m.viewport.GotoBottom()
	}
	return m, cmd
}

func (m *setupModel) submit() {
	q := m.question
	var values []string
	switch q.kind {
	case "text", "secret":
		if text := strings.TrimSpace(m.input.Value()); text != "" {
			values = []string{text}
		} else {
			values = q.defaults
		}
	case "multi":
		for i, option := range q.options {
			if m.selected[i] {
				values = append(values, option)
			}
		}
	default:
		if len(q.options) > 0 {
			values = []string{q.options[m.cursor]}
		}
	}
	if q.required && len(values) == 0 {
		m.validation = "Please enter an answer."
		if q.kind != "text" && q.kind != "secret" {
			m.validation = "Select at least one option with Space."
		}
		return
	}
	q.answer <- setupAnswer{values: values}
	m.question, m.document = nil, ""
	m.input.Blur()
	m.viewport.GotoTop()
}

func NewSetupUI(ctx context.Context, interactive bool, out io.Writer) *SetupUI {
	ctx, cancel := context.WithCancel(ctx)
	u := &SetupUI{ctx: ctx, cancel: cancel, out: out, done: make(chan struct{})}
	if interactive {
		model := newSetupModel()
		model.out = out
		u.program = tea.NewProgram(model, tea.WithOutput(out), tea.WithContext(ctx), tea.WithAltScreen())
		go func() {
			final, _ := u.program.Run()
			// The alternate screen takes the wizard with it, so leave the
			// outcome and any warnings behind before unblocking callers.
			if m, ok := final.(setupModel); ok {
				fmt.Fprint(out, m.transcript())
			}
			cancel()
			close(u.done)
		}()
	} else {
		close(u.done)
	}
	return u
}
func (u *SetupUI) Context() context.Context { return u.ctx }
func (u *SetupUI) Close() {
	defer u.cancel()
	if u.program != nil {
		u.program.Send(setupClosed{})
		<-u.done
	}
}
func setupDisplayText(text string) string {
	// Strip whole escape sequences, including OSC links, before filtering other
	// controls. Removing just ESC would leave raw [31m-style fragments visible.
	return strings.Map(func(r rune) rune {
		if unicode.IsControl(r) && r != '\n' && r != '\t' {
			return -1
		}
		return r
	}, ansi.Strip(text))
}
func (u *SetupUI) Identify(root, agent string) {
	if u.program != nil {
		u.program.Send(setupIdentity{setupDisplayText(root), setupDisplayText(agent)})
	}
}
func (u *SetupUI) Stage(stage SetupStage, text string) {
	if u.program != nil {
		u.program.Send(setupStage{stage, setupDisplayText(text)})
	} else {
		u.Progress(text)
	}
}
func (u *SetupUI) Progress(text string) {
	text = setupDisplayText(text)
	if u.program != nil {
		u.program.Send(setupProgress(text))
		return
	}
	u.mu.Lock()
	defer u.mu.Unlock()
	fmt.Fprintln(u.out, text)
}

// Warning stays on screen instead of disappearing with a stage, and remains in
// terminal scrollback after the wizard closes.
func (u *SetupUI) Warning(text string) {
	if u.program != nil {
		u.program.Send(setupWarning(setupDisplayText(text)))
	} else {
		u.Progress("Warning: " + text)
	}
}
func (u *SetupUI) Activity(text string) {
	if u.program != nil {
		u.program.Send(setupActivity(ansi.Truncate(setupDisplayText(text), 4000, "…")))
	} else {
		u.Progress(text)
	}
}
func (u *SetupUI) FileChange(action SetupFileAction, path string) {
	cleanPath := strings.TrimSpace(setupDisplayText(path))
	if cleanPath == "" {
		return
	}
	cleanAction := SetupFileAction(strings.TrimSpace(setupDisplayText(string(action))))
	if cleanAction == "" {
		cleanAction = SetupFileEdited
	}
	if u.program != nil {
		u.program.Send(setupFileChange{action: cleanAction, path: cleanPath})
	} else {
		u.Progress(fmt.Sprintf("%s %s", cleanAction, cleanPath))
	}
}
func (u *SetupUI) Ask(prompt, kind string, options, defaults []string, required bool) ([]string, error) {
	if u.program == nil {
		if len(defaults) > 0 {
			return defaults, nil
		}
		if required {
			return nil, fmt.Errorf("interactive answer required: %s; rerun in a terminal without --yes/--non-interactive/--no-tui/--daemon", prompt)
		}
		return nil, nil
	}
	answer := make(chan setupAnswer, 1)
	u.program.Send(setupQuestion{prompt: prompt, kind: kind, options: options, defaults: defaults, required: required, answer: answer})
	select {
	case a := <-answer:
		return a.values, a.err
	case <-u.ctx.Done():
		return nil, u.ctx.Err()
	case <-u.done:
		return nil, context.Canceled
	}
}
func (u *SetupUI) AskSecret(prompt string, required bool) (string, error) {
	values, err := u.Ask(prompt, "secret", nil, nil, required)
	if err != nil {
		return "", err
	}
	if len(values) == 0 {
		return "", nil
	}
	return strings.TrimSpace(values[0]), nil
}

func (u *SetupUI) ReviewPlan(summary string) (string, error) {
	u.Stage(SetupPlan, "Review your onboarding plan")
	if u.program != nil {
		u.program.Send(setupDocument(setupDisplayText(summary)))
	} else {
		u.Progress(summary)
	}
	values, err := u.Ask("Apply this plan?", "single", []string{"Apply", "Revise", "Cancel"}, []string{"Apply"}, true)
	if err != nil {
		return "", err
	}
	return values[0], nil
}
func (u *SetupUI) Verified(text string) {
	if u.program != nil {
		u.program.Send(setupVerified(setupDisplayText(text)))
	} else {
		u.Progress(text)
	}
}
func (u *SetupUI) SetConnectState(state SetupConnectState) {
	state.URL = strings.TrimSpace(setupDisplayText(state.URL))
	state.TailscaleURL = strings.TrimSpace(setupDisplayText(state.TailscaleURL))
	state.TailscaleError = strings.TrimSpace(setupDisplayText(state.TailscaleError))
	state.BrowserError = strings.TrimSpace(setupDisplayText(state.BrowserError))
	if u.program != nil {
		u.program.Send(setupConnectMsg(state))
		return
	}
	u.mu.Lock()
	defer u.mu.Unlock()
	if state.URL != "" {
		fmt.Fprintln(u.out, "Open Studio and pair with your agent:")
		fmt.Fprintln(u.out, state.URL)
	}
	if state.TailscaleError != "" {
		fmt.Fprintln(u.out, "Tailscale error:", state.TailscaleError)
	}
}

func yesNoIndices(options []string) (yesIdx, noIdx int, ok bool) {
	if len(options) != 2 {
		return -1, -1, false
	}
	yesIdx, noIdx = -1, -1
	for i, opt := range options {
		lower := strings.ToLower(strings.TrimSpace(opt))
		switch {
		case lower == "yes":
			yesIdx = i
		case lower == "no" || lower == "skip" || strings.HasPrefix(lower, "no ("):
			noIdx = i
		}
	}
	return yesIdx, noIdx, yesIdx >= 0 && noIdx >= 0
}

func isYesNoOptions(options []string) bool {
	_, _, ok := yesNoIndices(options)
	return ok
}

func (u *SetupUI) SetTailscaleToggle(fn func(enable bool)) {
	if u.program != nil {
		u.program.Send(setupTailscaleToggleHandler{fn: fn})
	}
}

func (u *SetupUI) ShowResult(result string) {
	u.showResult(result, "", false)
}
func (u *SetupUI) ShowResultWithURL(result, link string) {
	u.showResult(result, link, false)
}
func (u *SetupUI) ShowWarningResult(result string) {
	u.showResult(result, "", true)
}
func (u *SetupUI) showResult(result, link string, warning bool) {
	result = setupDisplayText(result)
	link = strings.TrimSpace(setupDisplayText(link))
	if u.program != nil {
		u.program.Send(setupFinished{text: result, url: link, warning: warning})
		<-u.done
	} else {
		fmt.Fprintln(u.out, result)
		if link != "" {
			fmt.Fprintln(u.out, link)
		}
	}
}
