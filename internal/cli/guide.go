package cli

import (
	"fmt"
	"slices"
	"strings"

	"github.com/arunksoman/tessera/internal/engine"
	"github.com/arunksoman/tessera/internal/plugins"
	"github.com/arunksoman/tessera/internal/store"
	"github.com/arunksoman/tessera/internal/tui"
	"github.com/arunksoman/tessera/tile"
)

// step is one question of a guided command, and what its answer adds to the command.
type step struct {
	q    tui.Question
	args func(answer string) []string
	// stdin sends the answer to the command's standard input instead, as --password-stdin reads it.
	stdin bool
	// confirm declines the whole command unless the answer is yes.
	confirm bool
}

// planFunc lists a command's steps for the answers given so far, so later steps can depend on
// earlier answers, such as a connection's fields on its database type.
type planFunc func(g *guided, answers []string) []step

// guided answers the questions a plan asks with what the store already knows. st stays open
// while the guide runs, because the guide asks for choices on every redraw.
type guided struct {
	a     *App
	st    *store.Store
	tiles []tile.Tile
}

// guidedRun is what the guide produced: the command, and what it reads on standard input.
type guidedRun struct {
	args     []string
	stdin    string
	declined bool
}

// resolve walks the registry and the leaf's plan along the answers. It returns the next
// question, or done with the command the answers make.
func (g *guided) resolve(answers []string) (q tui.Question, done bool, run guidedRun) {
	if len(answers) == 0 {
		var cs []tui.Choice
		for _, c := range commands {
			cs = append(cs, tui.Choice{Value: c.name, Detail: c.summary})
		}
		return tui.Question{Prompt: "Command", Choices: cs}, false, run
	}
	c := findCommand(commands, answers[0])
	run.args = []string{c.name}
	rest := answers[1:]
	if len(c.subs) > 0 {
		if len(rest) == 0 {
			var cs []tui.Choice
			for _, s := range c.subs {
				cs = append(cs, tui.Choice{Value: s.name, Detail: s.summary})
			}
			return tui.Question{Prompt: c.name + ": what to do", Choices: cs}, false, run
		}
		c = findCommand(c.subs, rest[0])
		run.args = append(run.args, c.name)
		rest = rest[1:]
	}
	var steps []step
	if c.plan != nil {
		steps = c.plan(g, rest)
	}
	for i, ans := range rest {
		st := steps[i]
		switch {
		case st.confirm:
			run.declined = run.declined || ans != "yes"
		case st.stdin:
			if ans != "" {
				run.stdin = ans + "\n"
			}
		}
		if st.args != nil {
			run.args = append(run.args, st.args(ans)...)
		}
	}
	if len(rest) < len(steps) {
		return steps[len(rest)].q, false, run
	}
	return q, true, run
}

func (g *guided) guide() tui.Guide {
	return tui.Guide{
		Next: func(answers []string) (tui.Question, bool) {
			q, done, _ := g.resolve(answers)
			return q, done
		},
		Command: func(answers []string) string {
			_, _, run := g.resolve(answers)
			return shellCommand(run.args)
		},
	}
}

// shellCommand quotes args for a POSIX shell, to show the command a user can script.
func shellCommand(args []string) string {
	out := []string{"tess"}
	for _, a := range args {
		if a == "" || strings.ContainsAny(a, " \t\n'\"\\$`;&|<>()*?[]#~!{}") {
			a = "'" + strings.ReplaceAll(a, "'", `'\''`) + "'"
		}
		out = append(out, a)
	}
	return strings.Join(out, " ")
}

// Plans.

var yesNo = []tui.Choice{{Value: "no"}, {Value: "yes"}}

func flagIf(flag string) func(string) []string {
	return func(v string) []string {
		if v == "" {
			return nil
		}
		return []string{flag, v}
	}
}

func boolFlag(flag string) func(string) []string {
	return func(v string) []string {
		if v == "yes" || v == "true" {
			return []string{flag}
		}
		return nil
	}
}

func positional(v string) []string {
	if v == "" {
		return nil
	}
	return []string{v}
}

func (g *guided) profileChoices(optional bool) []tui.Choice {
	var cs []tui.Choice
	if optional {
		cs = append(cs, tui.Choice{Detail: "choose later"})
	}
	ps, _ := g.st.Profiles()
	for _, p := range ps {
		cs = append(cs, tui.Choice{Value: p.Name, Detail: strings.TrimSpace(p.Tile + " " + p.Values["host"] + " " + p.Env)})
	}
	return cs
}

// askProfile asks for a saved connection, as the command's argument.
func askProfile(required bool) planFunc {
	return func(g *guided, _ []string) []step {
		return []step{{q: tui.Question{Prompt: "Connection", Choices: g.profileChoices(!required)}, args: positional}}
	}
}

func askFlag(flag, prompt string) planFunc {
	return func(*guided, []string) []step {
		return []step{{q: tui.Question{Prompt: prompt}, args: flagIf(flag)}}
	}
}

func planProfileRm(g *guided, answers []string) []step {
	name := ""
	if len(answers) > 0 {
		name = answers[0]
	}
	return []step{
		{q: tui.Question{Prompt: "Connection to delete", Choices: g.profileChoices(false)}, args: positional},
		{q: tui.Question{Prompt: "Delete " + name + " and every password stored for it?", Choices: yesNo}, confirm: true},
	}
}

// commonFlags are the connection fields profile add has flags for.
var commonFlags = map[string]string{"host": "--host", "port": "--port", "user": "--user", "database": "--database", "socket": "--socket"}

// planProfileAdd asks for the name, the database type, then the fields that type's manifest
// declares, so a plugin's form needs no code here.
func planProfileAdd(g *guided, answers []string) []step {
	var tiles []tui.Choice
	for _, t := range g.tiles {
		m := t.Manifest()
		tiles = append(tiles, tui.Choice{Value: m.ID, Detail: m.Name})
	}
	steps := []step{{q: tui.Question{Prompt: "Connection name"}, args: positional}}
	if len(answers) > 0 {
		if _, err := g.st.Profile(answers[0]); err == nil {
			// Asked now, since profile add refuses a saved name only after every other question.
			steps = append(steps, step{q: tui.Question{Prompt: "Replace the saved " + answers[0] + " and drop its stored password?", Choices: yesNo},
				confirm: true, args: boolFlag("--replace")})
			if len(answers) > 1 && answers[1] != "yes" {
				return steps
			}
		}
	}
	steps = append(steps, step{q: tui.Question{Prompt: "Database type", Choices: tiles}, args: flagIf("--tile")})
	if len(answers) < len(steps) {
		return steps
	}
	id := answers[len(steps)-1]
	i := slices.IndexFunc(g.tiles, func(t tile.Tile) bool { return t.Manifest().ID == id })
	if i < 0 {
		return steps
	}
	for _, f := range g.tiles[i].Manifest().ConnForm.Fields {
		q := tui.Question{Prompt: f.Label, Default: f.Default, Optional: !f.Required}
		var args func(string) []string
		switch {
		case f.Type == "secret" && f.Name == "password":
			q.Secret, q.Optional, q.Default = true, true, ""
			q.Prompt += " (stored encrypted; empty for none)"
			steps = append(steps, step{q: q, stdin: true, args: func(v string) []string {
				if v == "" {
					return nil
				}
				return []string{"--password-stdin"}
			}})
			continue
		case f.Type == "secret":
			// Only the password has a way in from the command line. Other secrets are set in the
			// TUI or the web app, since SaveProfile refuses them as plain values.
			continue
		case f.Type == "enum":
			opts := slices.Clone(f.Options)
			if j := slices.Index(opts, f.Default); j > 0 {
				opts = append([]string{f.Default}, slices.Delete(opts, j, j+1)...)
			}
			for _, o := range opts {
				q.Choices = append(q.Choices, tui.Choice{Value: o})
			}
		case f.Type == "bool":
			q.Choices = []tui.Choice{{Value: "false", Detail: "no"}, {Value: "true", Detail: "yes"}}
			if f.Default == "true" {
				q.Choices[0], q.Choices[1] = q.Choices[1], q.Choices[0]
			}
		}
		switch {
		case commonFlags[f.Name] != "":
			args = flagIf(commonFlags[f.Name])
		case f.Name == "sslmode" && id != "mysql" || f.Name == "tlsmode" && id == "mysql":
			args = flagIf("--tls")
		case f.Type == "bool":
			name := f.Name
			args = func(v string) []string {
				if v != "true" {
					return nil
				}
				return []string{"--set", name + "=true"}
			}
		default:
			name := f.Name
			args = func(v string) []string {
				if v == "" {
					return nil
				}
				return []string{"--set", name + "=" + v}
			}
		}
		if !f.Required && f.Default != "" {
			// The tile applies its own default, so the command leaves it out.
			def, inner := f.Default, args
			args = func(v string) []string {
				if v == def {
					return nil
				}
				return inner(v)
			}
		}
		steps = append(steps, step{q: q, args: args})
	}
	return append(steps,
		step{q: tui.Question{Prompt: "Environment", Choices: []tui.Choice{
			{Detail: "none"}, {Value: "development"}, {Value: "staging"}, {Value: "production", Detail: "every write asks first"},
		}}, args: flagIf("--env")},
		step{q: tui.Question{Prompt: "Read-only: refuse writes?", Choices: yesNo}, args: boolFlag("--read-only")},
		step{q: tui.Question{Prompt: "Keep no statement history?", Choices: yesNo}, args: boolFlag("--no-history")},
	)
}

func planHistory(g *guided, answers []string) []step {
	steps := []step{{q: tui.Question{Prompt: "History", Choices: []tui.Choice{
		{Value: "show", Detail: "the last statements of a connection"},
		{Value: "clear", Detail: "delete history"},
	}}, args: func(v string) []string {
		if v == "clear" {
			return []string{"clear"}
		}
		return nil
	}}}
	if len(answers) == 0 {
		return steps
	}
	if answers[0] == "clear" {
		cs := g.profileChoices(false)
		cs = append([]tui.Choice{{Detail: "every connection"}}, cs...)
		return append(steps, step{q: tui.Question{Prompt: "Connection", Choices: cs}, args: flagIf("-c")})
	}
	return append(steps,
		step{q: tui.Question{Prompt: "Connection", Choices: g.profileChoices(false)}, args: flagIf("-c")},
		step{q: tui.Question{Prompt: "How many statements", Default: "20"}, args: func(v string) []string {
			if v == "20" {
				return nil
			}
			return []string{"-n", v}
		}},
	)
}

func planPluginInstall(*guided, []string) []step {
	return []step{
		{q: tui.Question{Prompt: "Plugin name, such as duckdb"}, args: positional},
		{q: tui.Question{Prompt: "Source (empty for the official index)", Optional: true}, args: flagIf("--from")},
	}
}

func (g *guided) pluginChoices(optional bool) []tui.Choice {
	var cs []tui.Choice
	if optional {
		cs = append(cs, tui.Choice{Detail: "all"})
	}
	root, err := pluginRoot()
	if err != nil {
		return cs
	}
	recs, _ := plugins.List(root)
	for _, r := range recs {
		cs = append(cs, tui.Choice{Value: r.Name, Detail: r.Version})
	}
	return cs
}

func askPlugin(required bool) planFunc {
	return func(g *guided, _ []string) []step {
		return []step{{q: tui.Question{Prompt: "Plugin", Choices: g.pluginChoices(!required)}, args: positional}}
	}
}

func planPluginServe(*guided, []string) []step {
	return []step{{q: tui.Question{Prompt: "Let tess serve load plugins", Choices: []tui.Choice{
		{Detail: "show the setting"}, {Value: "on"}, {Value: "off"},
	}}, args: positional}}
}

func planPluginTrust(*guided, []string) []step {
	return []step{
		{q: tui.Question{Prompt: "Publisher name"}, args: positional},
		{q: tui.Question{Prompt: "Public key (base64 Ed25519)"}, args: positional},
	}
}

func planPluginUntrust(g *guided, _ []string) []step {
	var cs []tui.Choice
	if ps, err := g.a.pluginSettings(); err == nil {
		for name := range ps.TrustedKeys {
			cs = append(cs, tui.Choice{Value: name})
		}
		slices.SortFunc(cs, func(x, y tui.Choice) int { return strings.Compare(x.Value, y.Value) })
	}
	return []step{{q: tui.Question{Prompt: "Publisher", Choices: cs}, args: positional}}
}

func planPluginSign(*guided, []string) []step {
	return []step{
		{q: tui.Question{Prompt: "Private key file"}, args: flagIf("--key")},
		{q: tui.Question{Prompt: "Descriptor file"}, args: positional},
	}
}

// guideCommand runs the guided command line, then the command it built, as if typed.
func (a *App) guideCommand() int {
	st, vault, err := a.openStore()
	if err != nil {
		return a.finish(err)
	}
	e, stop := a.engine(st, vault, false)
	g := &guided{a: a, st: st, tiles: e.Tiles()}
	ask := a.Guide
	if ask == nil {
		ask = tui.RunGuide
	}
	answers, ok, err := ask(g.guide())
	stop()
	st.Close()
	if err != nil || !ok {
		return a.finish(err)
	}
	_, _, run := g.resolve(answers)
	fmt.Fprintln(a.Stderr, shellCommand(run.args))
	if run.declined {
		return a.finish(engine.ErrDeclined)
	}
	if run.args[0] == "serve" {
		if a.Serve == nil {
			return a.finish(usageErr("run tess serve"))
		}
		return a.Serve(run.args[1:])
	}
	if run.stdin != "" {
		in := a.Stdin
		a.Stdin = strings.NewReader(run.stdin)
		defer func() { a.Stdin = in }()
	}
	return a.Run(run.args)
}
