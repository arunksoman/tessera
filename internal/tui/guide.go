package tui

import (
	"strings"

	"charm.land/bubbles/v2/textinput"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"

	"github.com/arunksoman/tessera/internal/ioformat"
)

// Question is one step of a guided command.
type Question struct {
	Prompt  string
	Choices []Choice // none means free text
	Secret  bool     // typed without echo
	// Default is the answer to an empty line. Optional lets an empty line stand.
	Default  string
	Optional bool
}

// Choice is one answer a question offers.
type Choice struct{ Value, Detail string }

// Guide drives the questions. Next gets the answers so far and returns the next question, or
// done. Command shows the command the answers make so far.
type Guide struct {
	Next    func(answers []string) (q Question, done bool)
	Command func(answers []string) string
}

// RunGuide asks each question in the terminal. ok is false when the user quit.
func RunGuide(g Guide) (answers []string, ok bool, err error) {
	m := newGuideModel(g)
	if _, err := tea.NewProgram(m).Run(); err != nil {
		return nil, false, err
	}
	return m.answers, m.done, nil
}

const guideRows = 10

type guideModel struct {
	g       Guide
	answers []string
	q       Question
	input   textinput.Model
	cursor  int
	err     string
	width   int
	th      theme
	done    bool
	quit    bool
}

func newGuideModel(g Guide) *guideModel {
	m := &guideModel{g: g, th: newTheme(true), width: 80}
	m.input = textinput.New()
	m.input.Prompt = "" // drawn in the theme's color, which the default prompt is not
	m.ask()
	return m
}

// ask moves to the question for the answers so far.
func (m *guideModel) ask() {
	q, done := m.g.Next(m.answers)
	if done {
		m.done = true
		return
	}
	m.q, m.cursor, m.err = q, 0, ""
	m.input.Reset()
	m.input.EchoMode = textinput.EchoNormal
	if q.Secret {
		m.input.EchoMode = textinput.EchoPassword
	}
	m.input.Placeholder = q.Default
	m.input.Focus()
}

func (m *guideModel) matches() []Choice {
	text := strings.ToLower(strings.TrimSpace(m.input.Value()))
	var out []Choice
	for _, c := range m.q.Choices {
		if text == "" || strings.Contains(strings.ToLower(c.Value+" "+c.Detail), text) {
			out = append(out, c)
		}
	}
	// What was typed exactly comes first, so Enter takes it.
	for i, c := range out {
		if strings.EqualFold(c.Value, text) {
			out[0], out[i] = out[i], out[0]
		}
	}
	return out
}

func (m *guideModel) Init() tea.Cmd {
	return tea.Batch(textinput.Blink, tea.RequestBackgroundColor)
}

func (m *guideModel) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.width = msg.Width
		m.input.SetWidth(max(10, msg.Width-6))
		return m, nil
	case tea.BackgroundColorMsg:
		m.th = newTheme(msg.IsDark())
		return m, nil
	case tea.KeyPressMsg:
		if cmd, used := m.key(msg.String()); used {
			return m, cmd
		}
	}
	var cmd tea.Cmd
	m.input, cmd = m.input.Update(msg)
	if _, isKey := msg.(tea.KeyPressMsg); isKey {
		m.cursor = max(0, min(m.cursor, len(m.matches())-1))
		m.err = ""
	}
	return m, cmd
}

// key handles the guide's own keys, and reports whether it used one.
func (m *guideModel) key(k string) (tea.Cmd, bool) {
	switch k {
	case "ctrl+c":
		m.quit = true
		return tea.Quit, true
	case "esc":
		if len(m.answers) == 0 {
			m.quit = true
			return tea.Quit, true
		}
		m.answers = m.answers[:len(m.answers)-1]
		m.ask()
		return nil, true
	case "up":
		m.cursor = max(0, m.cursor-1)
		return nil, true
	case "down":
		m.cursor = min(len(m.matches())-1, m.cursor+1)
		return nil, true
	case "tab":
		if found := m.matches(); len(found) > 0 {
			m.input.SetValue(found[m.cursor].Value)
			m.input.CursorEnd()
		}
		return nil, true
	case "enter":
		answer, ok := m.answer()
		if !ok {
			return nil, true
		}
		m.answers = append(m.answers, answer)
		m.ask()
		if m.done {
			return tea.Quit, true
		}
		return nil, true
	}
	return nil, false
}

// answer reads the current answer, or sets why it cannot be taken.
func (m *guideModel) answer() (string, bool) {
	if len(m.q.Choices) > 0 {
		found := m.matches()
		if len(found) == 0 {
			m.err = "pick one of the choices"
			return "", false
		}
		return found[m.cursor].Value, true
	}
	v := m.input.Value()
	if !m.q.Secret {
		v = strings.TrimSpace(v)
	}
	if v == "" {
		v = m.q.Default
	}
	if v == "" && !m.q.Optional {
		m.err = "required"
		return "", false
	}
	return v, true
}

func (m *guideModel) View() tea.View {
	if m.done || m.quit {
		return tea.NewView("")
	}
	inner := max(10, m.width-2)
	lines := []string{
		m.th.muted.Render(fit("$ "+ioformat.Display(m.g.Command(m.answers)), inner)),
		"",
		m.th.focused.Render(m.q.Prompt),
		m.th.focused.Render("> ") + m.input.View(),
	}
	if len(m.q.Choices) > 0 {
		found := m.matches()
		top := max(0, m.cursor-guideRows+1)
		for i := top; i < len(found) && i < top+guideRows; i++ {
			line := found[i].Value
			if found[i].Value == "" {
				line = "(none)"
			}
			if found[i].Detail != "" {
				line += "  " + found[i].Detail
			}
			line = fit(ioformat.Display(line), inner-2)
			if i == m.cursor {
				lines = append(lines, m.th.cursor.Render("> "+line))
			} else {
				lines = append(lines, "  "+m.th.text.Render(line))
			}
		}
		if len(found) == 0 {
			lines = append(lines, m.th.muted.Render("  nothing matches"))
		}
	}
	if m.err != "" {
		lines = append(lines, m.th.danger.Render(m.err))
	}
	hint := "Enter answers, Esc goes back, Ctrl+C quits"
	if len(m.q.Choices) > 0 {
		hint = "Type to filter, Up/Down pick, Tab completes, " + hint
	} else if m.q.Default != "" {
		hint = "Empty takes " + m.q.Default + ". " + hint
	}
	lines = append(lines, "", m.th.muted.Render(fit(hint, inner)))
	return tea.NewView(lipgloss.JoinVertical(lipgloss.Left, lines...) + "\n")
}
