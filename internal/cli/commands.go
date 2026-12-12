package cli

import (
	"fmt"
	"strings"
)

// command is one entry in the registry behind dispatch, the usage text, and the guided command
// line, so the three cannot drift. A group has subs; a leaf has a plan for the guide.
type command struct {
	name, usage, summary string
	run                  func(a *App, args []string) error // a top-level command's handler
	subs                 []command
	plan                 planFunc // nil asks nothing more
}

// commands lists every command. serve runs in cmd/tess, through App.Serve.
var commands []command

// Set here because the help command prints the registry.
func init() {
	commands = []command{
		{name: "profile", summary: "manage saved connections", run: (*App).profile, subs: []command{
			{name: "add", summary: "save a connection", plan: planProfileAdd,
				usage: "NAME --tile TILE [--host H] [--port N] [--user U] [--database D] [--set KEY=VALUE]...\n" +
					"                        [--tls MODE] [--env production] [--read-only] [--no-history] [--password-stdin] [--replace]"},
			{name: "list", summary: "list saved connections"},
			{name: "rm", usage: "NAME", summary: "delete a connection and its stored passwords", plan: planProfileRm},
		}},
		{name: "connect", usage: "NAME", summary: "check that a connection works", run: (*App).connect, plan: askProfile(true)},
		{name: "tui", usage: "[NAME]", summary: "open the terminal UI", run: (*App).tui, plan: askProfile(false)},
		{name: "serve", summary: "open the web app",
			usage: "[--addr HOST:PORT] [--tls-cert FILE --tls-key FILE] [--behind-proxy] [--allow-host NAME] [--file-dir DIR] [--no-browser]"},
		{name: "history", usage: "-c NAME [-n 20] | clear [-c NAME]", summary: "show or clear statement history", run: (*App).history, plan: planHistory},
		{name: "audit", summary: "check or clear the audit log", run: (*App).audit, subs: []command{
			{name: "verify", summary: "check the audit log's hash chain"},
			{name: "clear", usage: "[--yes]", summary: "delete the audit log; verify then reports the clearing"},
		}},
		{name: "plugin", summary: "install and manage plugins", run: (*App).plugin, subs: []command{
			{name: "install", summary: "install a plugin", plan: planPluginInstall,
				usage: "NAME [--from SOURCE] [--sha256 HEX] [--allow-unsigned] [--force [--allow-downgrade]] [--yes] [--serve]"},
			{name: "list", summary: "list installed plugins"},
			{name: "remove", usage: "NAME", summary: "remove an installed plugin", plan: askPlugin(true)},
			{name: "verify", usage: "[NAME]", summary: "check installed binaries against their pinned hash", plan: askPlugin(false)},
			{name: "serve", usage: "[on|off]", summary: "let tess serve load plugins, or not", plan: planPluginServe},
			{name: "trust", usage: "PUBLISHER PUBLIC-KEY", summary: "trust a publisher's signing key", plan: planPluginTrust},
			{name: "untrust", usage: "PUBLISHER", summary: "stop trusting a publisher", plan: planPluginUntrust},
			{name: "keys", summary: "list trusted publishers"},
			{name: "keygen", usage: "--out FILE", summary: "make a signing key pair", plan: askFlag("--out", "File for the private key")},
			{name: "sign", usage: "--key FILE DESCRIPTOR", summary: "sign a plugin descriptor", plan: planPluginSign},
		}},
		{name: "version", summary: "print the version", run: func(a *App, _ []string) error { return a.printVersion() }},
		{name: "help", summary: "print this summary", run: func(a *App, _ []string) error {
			fmt.Fprint(a.Stdout, usageText())
			return nil
		}},
	}
}

// usageText lists every command, from the registry.
func usageText() string {
	var b strings.Builder
	b.WriteString("tess: a universal database client\n\nRun tess with no arguments in a terminal to be guided through a command.\n\nUsage:\n")
	line := func(path, usage string) {
		b.WriteString("  tess " + path)
		if usage != "" {
			b.WriteString(" " + usage)
		}
		b.WriteString("\n")
	}
	for _, c := range commands {
		if len(c.subs) == 0 {
			line(c.name, c.usage)
		}
		for _, s := range c.subs {
			line(c.name+" "+s.name, s.usage)
		}
	}
	return b.String()
}

func findCommand(list []command, name string) *command {
	for i := range list {
		if list[i].name == name {
			return &list[i]
		}
	}
	return nil
}
