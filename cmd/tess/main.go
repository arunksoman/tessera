// Command tess is the Tessera database client.
//
// tess dispatches subcommands: serve starts the web server, and every other
// command belongs to the CLI in internal/cli.
package main

import (
	"context"
	"log/slog"
	"os"
	"os/signal"
	"syscall"

	"golang.org/x/term"

	"github.com/arunksoman/tessera/internal/cli"
	"github.com/arunksoman/tessera/internal/secrets"
	"github.com/arunksoman/tessera/internal/tiles/mysql"
	"github.com/arunksoman/tessera/internal/tiles/postgres"
	"github.com/arunksoman/tessera/internal/tiles/sqlite"
	"github.com/arunksoman/tessera/tile"
)

// version is set at release with -ldflags.
var version = "dev"

// builtinTiles are the compiled-in tiles, listed here so what ships is visible in one place.
var builtinTiles = []tile.Tile{postgres.Tile{}, mysql.Tile{}, sqlite.Tile{}}

func main() {
	// Every log line, including net/http's through the standard log package, passes the
	// redacting handler, so a password in an error or URL does not reach the terminal or a file.
	slog.SetDefault(slog.New(secrets.NewLogHandler(slog.NewTextHandler(os.Stderr, nil))))
	app := &cli.App{
		Stdin: os.Stdin, Stdout: os.Stdout, Stderr: os.Stderr,
		Version: version,
		TTY:     term.IsTerminal(int(os.Stdin.Fd())),
		Tiles:   builtinTiles,
	}
	if len(os.Args) == 1 && !term.IsTerminal(int(os.Stdout.Fd())) {
		// Bare tess guides only on a terminal it can draw on; redirected, it prints the usage.
		app.TTY = false
	}
	ctx := context.Background()
	if len(os.Args) > 1 && os.Args[1] == "serve" {
		ctx = serveContext(ctx)
	}
	// The guided command line can choose serve, which runs here.
	app.Serve = func(args []string) int { return serve(serveContext(context.Background()), app, args) }
	os.Exit(run(ctx, app, os.Args[1:]))
}

// serveContext ends on Ctrl+C or SIGTERM, which stops serve. Only serve catches the signals:
// other commands leave them to their default, ending the process. After the first signal, a
// second ends the process at once.
func serveContext(ctx context.Context) context.Context {
	ctx, stop := signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM)
	context.AfterFunc(ctx, stop)
	return ctx
}

// run returns the process exit code. For serve, ctx ends on Ctrl+C or SIGTERM, which
// stops it.
func run(ctx context.Context, app *cli.App, args []string) int {
	if len(args) > 0 && args[0] == "serve" {
		return serve(ctx, app, args[1:])
	}
	return app.Run(args)
}
