package cli

import (
	"bytes"
	"fmt"
	"strings"
	"testing"

	"github.com/arunksoman/tessera/internal/engine"
	"github.com/arunksoman/tessera/internal/secrets"
	"github.com/arunksoman/tessera/internal/store"
	"github.com/arunksoman/tessera/internal/tiles/mysql"
	"github.com/arunksoman/tessera/internal/tiles/postgres"
	"github.com/arunksoman/tessera/internal/tui"
	"github.com/arunksoman/tessera/tile"
)

// scripted answers the guide's questions in order. An answer of "" takes the question's
// default, or its first choice. It fails the test on a choice the question does not offer.
func scripted(t *testing.T, seen *[]string, answers ...string) func(tui.Guide) ([]string, bool, error) {
	return func(g tui.Guide) ([]string, bool, error) {
		var got []string
		for i := 0; ; i++ {
			q, done := g.Next(got)
			*seen = append(*seen, q.Prompt+" | "+g.Command(got))
			if done {
				return got, true, nil
			}
			if i >= len(answers) {
				return nil, false, fmt.Errorf("unanswered question %q after %q", q.Prompt, got)
			}
			ans := answers[i]
			if ans == "" {
				ans = q.Default
				if len(q.Choices) > 0 {
					ans = q.Choices[0].Value
				}
			}
			if len(q.Choices) > 0 && !offers(q, ans) {
				t.Fatalf("%q does not offer %q", q.Prompt, ans)
			}
			got = append(got, ans)
		}
	}
}

func offers(q tui.Question, v string) bool {
	for _, c := range q.Choices {
		if c.Value == v {
			return true
		}
	}
	return false
}

func guidedApp(guide func(tui.Guide) ([]string, bool, error)) (*App, *bytes.Buffer, *bytes.Buffer) {
	var out, errb bytes.Buffer
	return &App{Stdin: strings.NewReader(""), Stdout: &out, Stderr: &errb, Version: "test", TTY: true,
		Tiles: []tile.Tile{postgres.Tile{}, mysql.Tile{}}, Guide: guide}, &out, &errb
}

func openVault(t *testing.T, dir string) *secrets.Vault {
	t.Helper()
	st, vault, err := (&App{}).openStore()
	if err != nil {
		t.Fatal(err)
	}
	st.Close()
	return vault
}

// Bare tess on a terminal asks for a command, then for every field the tile declares, and
// saves the connection with its password in the vault. It shows the command it runs, with no
// password in it.
func TestGuidedProfileAdd(t *testing.T) {
	dir := env(t)
	var seen []string
	a, _, errb := guidedApp(scripted(t, &seen,
		"profile", "add", "dev", "postgres",
		"db.example.com", "6543", "app", "s3cret pw", "appdb", "require", "", "", "",
		"production", "no", "yes"))
	if code := a.Run(nil); code != exitOK {
		t.Fatalf("exit %d: %s", code, errb.String())
	}
	want := "tess profile add dev --tile postgres --host db.example.com --port 6543 --user app --password-stdin --database appdb --tls require --env production --no-history"
	if !strings.Contains(errb.String(), want) {
		t.Fatalf("shown command:\n%s\nwant %s", errb.String(), want)
	}
	for _, s := range seen {
		if strings.Contains(s, "s3cret") {
			t.Fatalf("password shown: %s", s)
		}
	}
	if !strings.Contains(strings.Join(seen, "\n"), "TLS mode | tess profile add dev --tile postgres --host db.example.com") {
		t.Fatalf("each step shows the command so far:\n%s", strings.Join(seen, "\n"))
	}
	st, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	p, err := st.Profile("dev")
	st.Close()
	if err != nil || p.Values["host"] != "db.example.com" || p.Values["port"] != "6543" || p.Values["sslmode"] != "require" || p.Env != "production" || !p.NoHistory || p.ReadOnly {
		t.Fatalf("%+v %v", p, err)
	}
	if _, ok := p.Values["password"]; ok {
		t.Fatal("password saved in the profile")
	}
	if pw, err := openVault(t, dir).Get(engine.SecretName("dev", "password")); err != nil || string(pw) != "s3cret pw" {
		t.Fatalf("vault: %q %v", pw, err)
	}
}

// The command the guide shows runs the same when typed, quoting values for the shell.
func TestGuidedCommandIsTheTypedOne(t *testing.T) {
	env(t)
	byPrompt := map[string]string{"Command": "profile", "profile: what to do": "add", "Connection name": "x", "Database type": "mysql",
		"Host": "my host", "User": "u", "Database": "d"}
	a, _, errb := guidedApp(func(g tui.Guide) ([]string, bool, error) {
		var got []string
		for {
			q, done := g.Next(got)
			if done {
				return got, true, nil
			}
			ans, ok := byPrompt[q.Prompt]
			if !ok {
				ans = q.Default
				if len(q.Choices) > 0 {
					ans = q.Choices[0].Value
				}
			}
			got = append(got, ans)
		}
	})
	if code := a.Run(nil); code != exitOK {
		t.Fatalf("exit %d: %s", code, errb.String())
	}
	shown := strings.TrimSpace(errb.String())
	if !strings.HasPrefix(shown, "tess profile add x --tile mysql --host 'my host'") {
		t.Fatalf("%q", shown)
	}
	if r := tess("", "profile", "list"); !strings.Contains(r.stdout, "x\tmysql\tmy host") {
		t.Fatalf("%+v", r)
	}
}

// Deleting a profile asks first, in the guide, and declining keeps it.
func TestGuidedProfileRemoveAsks(t *testing.T) {
	env(t)
	if r := tess("pw\n", "profile", "add", "dev", "--tile", "postgres", "--host", "h", "--user", "u", "--database", "d", "--password-stdin"); r.code != exitOK {
		t.Fatalf("%+v", r)
	}
	var seen []string
	a, _, _ := guidedApp(scripted(t, &seen, "profile", "rm", "dev", "no"))
	if code := a.Run(nil); code != exitRefused {
		t.Fatalf("declining exits %d", code)
	}
	if r := tess("", "profile", "list"); !strings.Contains(r.stdout, "dev") {
		t.Fatal("declined, yet removed")
	}
	if !strings.Contains(seen[len(seen)-1], "tess profile rm dev") {
		t.Fatalf("%q", seen)
	}
	a, _, _ = guidedApp(scripted(t, &seen, "profile", "rm", "dev", "yes"))
	if code := a.Run(nil); code != exitOK {
		t.Fatalf("exit %d", code)
	}
	if r := tess("", "profile", "list"); strings.Contains(r.stdout, "dev") {
		t.Fatal("not removed")
	}
}

// Quitting the guide runs nothing.
func TestGuideQuitRunsNothing(t *testing.T) {
	env(t)
	a, out, errb := guidedApp(func(tui.Guide) ([]string, bool, error) { return nil, false, nil })
	if code := a.Run(nil); code != exitOK || out.Len() != 0 || errb.Len() != 0 {
		t.Fatalf("%d %q %q", code, out, errb)
	}
}

// Without a terminal, or with arguments, nothing is asked: scripts keep working.
func TestNoGuideWithoutATerminalOrWithArguments(t *testing.T) {
	env(t)
	asked := false
	guide := func(tui.Guide) ([]string, bool, error) { asked = true; return nil, false, nil }
	a, _, errb := guidedApp(guide)
	a.TTY = false
	if code := a.Run(nil); code != exitUsage || !strings.Contains(errb.String(), "Usage") {
		t.Fatalf("%d %s", code, errb.String())
	}
	a, out, _ := guidedApp(guide)
	if code := a.Run([]string{"version"}); code != exitOK || out.String() != "tess test\n" {
		t.Fatal(out.String())
	}
	if asked {
		t.Fatal("the guide ran")
	}
}

// Choosing serve hands it to cmd/tess, where the server lives.
func TestGuidedServe(t *testing.T) {
	env(t)
	var seen []string
	a, _, _ := guidedApp(scripted(t, &seen, "serve"))
	var got []string
	a.Serve = func(args []string) int { got = append([]string{"serve"}, args...); return 7 }
	if code := a.Run(nil); code != 7 || strings.Join(got, " ") != "serve" {
		t.Fatalf("%d %q", code, got)
	}
}

// Every command in the registry dispatches, is in the usage text, and its guided plan ends
// when every question takes its default, showing a command that starts with its path.
func TestRegistryDrivesDispatchUsageAndGuide(t *testing.T) {
	env(t)
	usage := usageText()
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	g := &guided{a: &App{Stdout: &bytes.Buffer{}, Stderr: &bytes.Buffer{}}, st: st, tiles: []tile.Tile{postgres.Tile{}, mysql.Tile{}}}
	for _, c := range commands {
		if c.name != "serve" {
			if c.run == nil {
				t.Errorf("%s has no handler", c.name)
			}
			if r := tess("", c.name, "--definitely-not-a-flag"); strings.Contains(r.err, "unknown command") {
				t.Errorf("%s does not dispatch: %+v", c.name, r)
			}
		}
		leaves := c.subs
		if len(leaves) == 0 {
			leaves = []command{{}}
		}
		for _, s := range leaves {
			path := strings.TrimSpace(c.name + " " + s.name)
			if !strings.Contains(usage, "tess "+path) {
				t.Errorf("usage lacks %q", path)
			}
			answers := strings.Fields(path)
			for range 40 {
				q, done, run := g.resolve(answers)
				if done {
					if !strings.HasPrefix(shellCommand(run.args), "tess "+path) {
						t.Errorf("%s shows %q", path, shellCommand(run.args))
					}
					break
				}
				ans := q.Default
				if len(q.Choices) > 0 {
					ans = q.Choices[0].Value
				}
				if ans == "" && !q.Optional && len(q.Choices) == 0 {
					ans = "x"
				}
				answers = append(answers, ans)
			}
		}
	}
}

// The guide lists connections from the store it already holds, instead of opening the store
// and the vault's key again on every redraw.
func TestGuideReadsTheStoreItHolds(t *testing.T) {
	env(t) // the configured directory has no connections
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if err := st.SaveProfile(store.Profile{Name: "held", Tile: "postgres"}, store.SaveOptions{}); err != nil {
		t.Fatal(err)
	}
	g := &guided{a: &App{}, st: st}
	if cs := g.profileChoices(false); len(cs) != 1 || cs[0].Value != "held" {
		t.Fatalf("choices %+v, want the held store's connection", cs)
	}
}

// Adding a connection under a saved name asks whether to replace it, instead of failing after
// every question.
func TestGuidedProfileAddAsksToReplace(t *testing.T) {
	env(t)
	if r := tess("", "profile", "add", "dev", "--tile", "postgres", "--host", "old", "--user", "u", "--database", "d"); r.code != exitOK {
		t.Fatalf("%+v", r)
	}
	answers := []string{"profile", "add", "dev", "yes", "postgres", "new", "", "u", "", "d", "", "", "", "", "", "no", "no"}
	var seen []string
	a, _, errb := guidedApp(scripted(t, &seen, answers...))
	if code := a.Run(nil); code != exitOK {
		t.Fatalf("exit %d: %s\n%s", code, errb.String(), strings.Join(seen, "\n"))
	}
	if !strings.Contains(errb.String(), "--replace") {
		t.Fatalf("shown command lacks --replace: %s", errb.String())
	}
	if r := tess("", "profile", "list"); !strings.Contains(r.stdout, "new") {
		t.Fatalf("not replaced: %+v", r)
	}
	// Declining stops before the other questions.
	seen = nil
	a, _, _ = guidedApp(scripted(t, &seen, "profile", "add", "dev", "no"))
	if code := a.Run(nil); code != exitRefused {
		t.Fatalf("declining exits %d", code)
	}
}
