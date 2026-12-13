package tui

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"charm.land/bubbles/v2/textinput"
	tea "charm.land/bubbletea/v2"

	"github.com/arunksoman/tessera/internal/ioformat"
	"github.com/arunksoman/tessera/tile"
)

var exportFormats = []string{"csv", "json", "jsonl"}

var exportWriters = map[string]func(io.Writer) ioformat.Writer{
	// Database content is untrusted, so CSV neutralizes formulas, as the web app does by default.
	"csv":   func(w io.Writer) ioformat.Writer { return ioformat.NewCSV(w, true) },
	"json":  ioformat.NewJSON,
	"jsonl": ioformat.NewJSONL,
}

type exportDoneMsg struct {
	t    *tab
	path string
	rows int64
	err  error
}

// exportForm asks for a format and a file.
type exportForm struct {
	t      *tab
	g      *grid
	format int
	input  textinput.Model
	err    string
}

func (m *Model) openExport() tea.Cmd {
	t := m.activeTab()
	var g *grid
	if t != nil {
		g = t.grid()
	}
	switch {
	case t == nil:
		m.setStatus("connect first: Alt+C", true)
	case t.running:
		m.setStatus("still running; Esc cancels", true)
	case g == nil:
		m.setStatus("nothing to export: run a statement or open a table", true)
	case g.browse == nil && g.script == "":
		m.setStatus("this result cannot run again, so it cannot be exported", true)
	default:
		name := "result"
		if g.browse != nil {
			name = g.browse.ref.Path[len(g.browse.ref.Path)-1].Name
		}
		f := &exportForm{t: t, g: g, input: newInput("file")}
		f.input.SetValue(safeFileName(name) + ".csv")
		m.push(f)
	}
	return nil
}

// safeFileName keeps an object's name from reaching another directory.
func safeFileName(s string) string {
	s = strings.Map(func(r rune) rune {
		if r < ' ' || strings.ContainsRune(`/\:*?"<>|`, r) {
			return '_'
		}
		return r
	}, s)
	if strings.Trim(s, ".") == "" {
		return "result"
	}
	return s
}

func (f *exportForm) update(m *Model, msg tea.Msg) tea.Cmd {
	if key, ok := msg.(tea.KeyPressMsg); ok {
		switch key.String() {
		case "esc":
			return m.pop()
		case "tab", "shift+tab":
			step := 1
			if key.String() == "shift+tab" {
				step = len(exportFormats) - 1
			}
			old := exportFormats[f.format]
			f.format = (f.format + step) % len(exportFormats)
			if v, ok := strings.CutSuffix(f.input.Value(), "."+old); ok {
				f.input.SetValue(v + "." + exportFormats[f.format])
				f.input.CursorEnd()
			}
			return nil
		case "enter":
			path := strings.TrimSpace(f.input.Value())
			if path == "" {
				f.err = "name a file"
				return nil
			}
			if abs, err := filepath.Abs(path); err == nil {
				path = abs
			}
			format := exportFormats[f.format]
			if _, err := os.Stat(path); err == nil {
				t, g := f.t, f.g
				cmd := m.pop()
				m.push(newQuestion("Overwrite "+filepath.Base(path)+"?", path+" exists. Replace it?", func(yes bool) tea.Cmd {
					if !yes {
						m.setStatus("not exported: the file exists", false)
						return nil
					}
					return m.startExport(t, g, format, path, true)
				}))
				return cmd
			}
			return tea.Sequence(m.pop(), m.startExport(f.t, f.g, format, path, false))
		}
	}
	var cmd tea.Cmd
	f.input, cmd = f.input.Update(msg)
	return cmd
}

func (f *exportForm) view(m *Model, width, _ int) string {
	var opts []string
	for i, name := range exportFormats {
		if i == f.format {
			opts = append(opts, m.th.focused.Render("["+name+"]"))
		} else {
			opts = append(opts, m.th.muted.Render(" "+name+" "))
		}
	}
	what := "every row of the table"
	if f.g.browse == nil {
		what = "every row, by running the statement again"
	}
	lines := []string{"Format  " + strings.Join(opts, " "), "", "File", f.input.View()}
	if f.err != "" {
		lines = append(lines, m.th.danger.Render(f.err))
	}
	lines = append(lines, "", m.th.muted.Render("Exports "+what+". Tab changes format, Enter exports, Esc closes."))
	return box(m, "Export "+ioformat.Display(f.g.title), lines, width)
}

// startExport streams the grid's whole source into path through the engine. Esc cancels it,
// which stops the statement on the server.
func (m *Model) startExport(t *tab, g *grid, format, path string, overwrite bool) tea.Cmd {
	if t.running {
		m.setStatus("still running; Esc cancels", true)
		return nil
	}
	ctx, cancel := context.WithCancel(m.ctx)
	t.cancel, t.running, t.started = cancel, true, m.now()
	m.setStatus("exporting to "+path, false)
	conn := t.cs.conn
	var run func(func(tile.Frame) error) error
	if g.browse != nil {
		ref := g.browse.ref
		run = func(sink func(tile.Frame) error) error { return conn.Export(ctx, ref, sink) }
	} else {
		script, index := g.script, g.stmt
		run = func(sink func(tile.Frame) error) error {
			stmt, err := conn.ReadStatement(script, index)
			if err != nil {
				return err
			}
			return conn.ExportStatement(ctx, stmt, sink)
		}
	}
	m.spawn(func() {
		rows, err := writeExport(path, overwrite, exportWriters[format], run)
		m.send(exportDoneMsg{t: t, path: path, rows: rows, err: err})
	})
	return tick()
}

// writeExport creates path, refusing to replace a file unless overwrite is set, and removes
// what it wrote if the export fails, so a cut-off file never looks complete. A replacing export
// writes beside path and renames over it at the end, so a failed one keeps the old file.
func writeExport(path string, overwrite bool, writer func(io.Writer) ioformat.Writer, run func(func(tile.Frame) error) error) (int64, error) {
	var file *os.File
	var err error
	// Rows can be private, so only the user reads them: CreateTemp also uses 0600.
	if overwrite {
		file, err = os.CreateTemp(filepath.Dir(path), ".tess-export-*")
	} else {
		file, err = os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	}
	if errors.Is(err, fs.ErrExist) {
		return 0, fmt.Errorf("%s exists", path)
	}
	if err != nil {
		return 0, err
	}
	bw := bufio.NewWriterSize(file, 64<<10)
	rows, err := ioformat.Copy(writer(bw), run)
	if err == nil {
		err = bw.Flush()
	}
	if cerr := file.Close(); err == nil {
		err = cerr
	}
	if err == nil && overwrite {
		err = os.Rename(file.Name(), path)
	}
	if err != nil {
		os.Remove(file.Name())
		return 0, err
	}
	return rows, nil
}

func (m *Model) onExportDone(msg exportDoneMsg) tea.Cmd {
	t := msg.t
	t.running = false
	if t.cancel != nil {
		t.cancel()
		t.cancel = nil
	}
	if t.closing {
		if t.console != nil {
			t.console.Close()
		}
		return nil
	}
	switch {
	case msg.err != nil:
		m.setStatus("not exported: "+errText(msg.err), true)
	default:
		m.setStatus(fmt.Sprintf("Exported %s to %s", count(int(msg.rows), "row"), msg.path), false)
	}
	return nil
}
