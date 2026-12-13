package tui

import (
	"io"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
)

// testGuide asks for a command, then a name for "add", and is done.
func testGuide() Guide {
	return Guide{
		Next: func(answers []string) (Question, bool) {
			switch len(answers) {
			case 0:
				return Question{Prompt: "Command", Choices: []Choice{{"profile", "manage connections"}, {"plugin", "manage plugins"}, {"version", ""}}}, false
			case 1:
				if answers[0] == "version" {
					return Question{}, true
				}
				return Question{Prompt: "Name", Default: "dev"}, false
			case 2:
				return Question{Prompt: "Password", Secret: true, Optional: true}, false
			}
			return Question{}, true
		},
		Command: func(answers []string) string { return "tess " + strings.Join(answers, " ") },
	}
}

func press(m *guideModel, keys ...string) {
	for _, k := range keys {
		var msg tea.KeyPressMsg
		if code, ok := specialKeys[k]; ok {
			msg.Code = code
		} else if r, ok := strings.CutPrefix(k, "ctrl+"); ok {
			msg.Code, msg.Mod = []rune(r)[0], tea.ModCtrl
		} else {
			for _, r := range k {
				m.Update(tea.KeyPressMsg{Code: r, Text: string(r)})
			}
			continue
		}
		m.Update(msg)
	}
}

func TestGuideFiltersAndCompletes(t *testing.T) {
	m := newGuideModel(testGuide())
	m.Update(tea.WindowSizeMsg{Width: 100, Height: 30})
	press(m, "pro")
	v := plain(m.View().Content)
	if !strings.Contains(v, "profile") || strings.Contains(v, "version") {
		t.Fatalf("typing pro should suggest only profile:\n%s", v)
	}
	press(m, "tab")
	if m.input.Value() != "profile" {
		t.Fatalf("tab completed to %q", m.input.Value())
	}
	press(m, "enter")
	v = plain(m.View().Content)
	if !strings.Contains(v, "Name") || !strings.Contains(v, "tess profile") {
		t.Fatalf("the next step and the command so far:\n%s", v)
	}
	press(m, "enter") // the default
	press(m, "s3cret", "enter")
	if !m.done || strings.Join(m.answers, ",") != "profile,dev,s3cret" {
		t.Fatalf("done=%v answers=%q", m.done, m.answers)
	}
}

func TestGuideSecretIsNotShown(t *testing.T) {
	m := newGuideModel(testGuide())
	m.Update(tea.WindowSizeMsg{Width: 100, Height: 30})
	press(m, "profile", "enter", "enter", "hunter2")
	if v := plain(m.View().Content); strings.Contains(v, "hunter2") {
		t.Fatalf("secret echoed:\n%s", v)
	}
}

func TestGuideRefusesWhatIsNotAChoice(t *testing.T) {
	m := newGuideModel(testGuide())
	m.Update(tea.WindowSizeMsg{Width: 100, Height: 30})
	press(m, "nope", "enter")
	if len(m.answers) != 0 || !strings.Contains(plain(m.View().Content), "nothing matches") {
		t.Fatalf("answers %q:\n%s", m.answers, plain(m.View().Content))
	}
	// Arrows pick among the matches.
	press(m, "ctrl+u", "down", "enter")
	if strings.Join(m.answers, ",") != "plugin" {
		t.Fatalf("%q", m.answers)
	}
}

func TestGuideEscGoesBackThenQuits(t *testing.T) {
	m := newGuideModel(testGuide())
	m.Update(tea.WindowSizeMsg{Width: 100, Height: 30})
	press(m, "profile", "enter")
	press(m, "esc")
	if len(m.answers) != 0 || !strings.Contains(plain(m.View().Content), "Command") {
		t.Fatalf("esc should go back a step: %q", m.answers)
	}
	press(m, "esc")
	if !m.quit || m.done {
		t.Fatal("esc on the first step quits")
	}
}

func TestGuideRequiredText(t *testing.T) {
	g := testGuide()
	next := g.Next
	g.Next = func(a []string) (Question, bool) {
		q, done := next(a)
		q.Default = ""
		return q, done
	}
	m := newGuideModel(g)
	m.Update(tea.WindowSizeMsg{Width: 100, Height: 30})
	press(m, "profile", "enter", "enter")
	if len(m.answers) != 1 || !strings.Contains(plain(m.View().Content), "required") {
		t.Fatalf("%q", m.answers)
	}
}

func TestGuideReadsInBothThemes(t *testing.T) {
	for _, dark := range []bool{true, false} {
		m := newGuideModel(testGuide())
		m.th = newTheme(dark)
		m.Update(tea.WindowSizeMsg{Width: 100, Height: 30})
		if v := plain(m.View().Content); !strings.Contains(v, "Command") || !strings.Contains(v, "profile") {
			t.Fatalf("dark=%v:\n%s", dark, v)
		}
	}
}

func plain(s string) string { return sgr.ReplaceAllString(s, "") }

// The guide runs as a real Bubble Tea program and returns the answers when done.
func TestGuideRunsAsAProgram(t *testing.T) {
	m := newGuideModel(testGuide())
	p := tea.NewProgram(m, tea.WithInput(nil), tea.WithOutput(io.Discard), tea.WithWindowSize(100, 30))
	done := make(chan error, 1)
	go func() { _, err := p.Run(); done <- err }()
	for _, r := range "version" {
		p.Send(tea.KeyPressMsg{Code: r, Text: string(r)})
	}
	p.Send(tea.KeyPressMsg{Code: tea.KeyEnter})
	select {
	case err := <-done:
		if err != nil || !m.done || strings.Join(m.answers, ",") != "version" {
			t.Fatalf("%v done=%v %q", err, m.done, m.answers)
		}
	case <-time.After(5 * time.Second):
		p.Kill()
		t.Fatal("the guide did not end")
	}
}
