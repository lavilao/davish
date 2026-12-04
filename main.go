// Davish is a desktop app for managing Linux servers over SSH.
package main

import (
	"context"
	"embed"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"log"
	"os"
	"os/signal"
	"runtime"
	"strings"
	"syscall"
	"time"

	"github.com/wailsapp/wails/v2"
	"github.com/wailsapp/wails/v2/pkg/menu"
	"github.com/wailsapp/wails/v2/pkg/options"
	"github.com/wailsapp/wails/v2/pkg/options/assetserver"
	"github.com/wailsapp/wails/v2/pkg/options/linux"
	"github.com/wailsapp/wails/v2/pkg/options/mac"

	"davish/internal/app"
	"davish/internal/conn"
	"davish/internal/events"
	"davish/internal/perf"
	"davish/internal/store"
	"davish/internal/web"
)

//go:embed all:frontend/dist
var assets embed.FS

// wails.json holds the version a release is tagged with; the updater
// compares against it.
//
//go:embed wails.json
var wailsJSON []byte

// The window icon on Linux, where the window manager has no bundle to
// take it from (#181).
//
//go:embed build/appicon.png
var appIcon []byte

func main() {
	// On Windows Davish also runs as its own relay to the SSH agent's pipe,
	// so 1Password can name the app asking for a key (#332). That run has
	// no window and exits when the relay ends.
	if conn.RunAgentProxy(os.Args) {
		return
	}
	// Browser mode: the same app and frontend over HTTP for a browser, for a
	// computer that cannot run the webview (internal/web).
	if rest, ok := serveCommand(os.Args[1:]); ok {
		if err := runServe(rest); err != nil {
			log.Fatal(err)
		}
		return
	}
	// WebKit reads these while creating the webview, so they have to be set
	// before wails.Run. A missing config dir just leaves the defaults.
	if dir, err := store.DefaultDir(); err == nil {
		perf.Apply(dir)
	}
	// After the settings above, so a WebKit switch set there is respected
	// (docs/adr/0023).
	gpu := perf.GPUDecision{Policy: perf.GPUNever, Reason: "not Linux"}
	if runtime.GOOS == "linux" {
		gpu = perf.DecideGPU("/sys/class/drm", perf.OSEnv)
	}
	start := time.Now()
	version, err := productVersion()
	if err != nil {
		log.Fatal(err)
	}
	a, err := app.New(version)
	if err != nil {
		log.Fatal(err)
	}
	app.InitAgentEnv(a)
	if runtime.GOOS == "linux" {
		// A blank-window report starts from this line in the app log.
		app.LogInfo(a, "linux webview gpu", "policy", gpu.Policy, "reason", gpu.Reason)
		// The Auto performance check offers Light when the CPU paints.
		app.SetWebviewGPU(a, gpu.Policy)
	}

	err = wails.Run(&options.App{
		Title:     "Davish",
		Width:     1280,
		Height:    800,
		MinWidth:  960,
		MinHeight: 600,
		// macOS keeps its native traffic lights over a transparent title bar;
		// other platforms draw everything in the webview.
		Frameless: runtime.GOOS != "darwin",
		Linux: &linux.Options{
			Icon: appIcon,
			// The window's app id on Wayland. Its icon comes from a desktop
			// entry named Davish.desktop (build/linux/install-desktop.sh,
			// shipped in the tarball), not from Icon above (#305).
			ProgramName: "Davish",
			// Always unless the user or the NVIDIA workaround says otherwise
			// (perf.DecideGPU, docs/adr/0023).
			WebviewGpuPolicy: webviewPolicy(gpu.Policy),
		},
		Mac: &mac.Options{
			TitleBar: mac.TitleBarHidden(),
		},
		// The app draws its own desktop, so it starts filling the screen.
		WindowStartState: options.Maximised,
		Menu:             appMenu(),
		AssetServer: &assetserver.Options{
			Assets: assets,
			// Pictures the Viewer shows, read from the server over SFTP. A
			// middleware rather than the Handler, which only sees what the
			// assets (or, under wails dev, the Vite server) do not answer.
			Middleware: app.MediaMiddleware(a),
		},
		BackgroundColour: &options.RGBA{R: 205, G: 215, B: 234, A: 255},
		// Files dropped from the OS upload into the Files window under the
		// pointer. The webview must not open them as a page instead.
		DragAndDrop: &options.DragAndDrop{
			EnableFileDrop:     true,
			DisableWebViewDrop: true,
		},
		ErrorFormatter: app.ErrorFormatter(a),
		OnStartup:      a.Startup,
		// make bench reads this line to time the start; nothing else does.
		OnDomReady: func(context.Context) {
			if os.Getenv("DAVISH_BENCH") != "" {
				fmt.Fprintf(os.Stderr, "davish-bench ready_ms=%d\n", time.Since(start).Milliseconds())
			}
		},
		OnShutdown: a.Shutdown,
		Bind: []any{
			a,
		},
	})
	if err != nil {
		log.Fatal(err)
	}
}

// productVersion is the version in wails.json: a release is tagged with it,
// and the updater compares against it.
func productVersion() (string, error) {
	var cfg struct {
		Info struct{ ProductVersion string }
	}
	if err := json.Unmarshal(wailsJSON, &cfg); err != nil {
		return "", err
	}
	return cfg.Info.ProductVersion, nil
}

// serveCommand reports whether these arguments ask for browser mode, and what
// follows `serve`. Nothing else starts it: the desktop app is what Davish runs
// by default, so an argument the app is given — a file to open, a flag — cannot
// put an HTTP listener on the machine.
func serveCommand(args []string) (rest []string, ok bool) {
	if len(args) == 0 || args[0] != "serve" {
		return nil, false
	}
	return args[1:], true
}

// serveFlags are `davish serve`'s options.
type serveFlags struct {
	listen string
	token  string
}

// parseServe reads the arguments after `serve`. The token falls back to
// DAVISH_WEB_TOKEN so a service file can carry it; empty means web.New makes
// one and the banner prints it once.
func parseServe(args []string, getenv func(string) string) (serveFlags, error) {
	flags := flag.NewFlagSet("serve", flag.ContinueOnError)
	listen := flags.String("listen", "127.0.0.1:8788", "address to serve on, host:port")
	token := flags.String("token", getenv("DAVISH_WEB_TOKEN"),
		"sign-in token; a new one is generated and printed when this is empty")
	if err := flags.Parse(args); err != nil {
		return serveFlags{}, err
	}
	if flags.NArg() > 0 {
		return serveFlags{}, fmt.Errorf("serve: unexpected argument %q", flags.Arg(0))
	}
	return serveFlags{listen: *listen, token: *token}, nil
}

// browserServer binds browser mode's address and prints where to open it.
// opts holds what is served — the app's methods, the built frontend, the event
// hub — and the address and token come from the flags.
func browserServer(f serveFlags, opts web.Options, out io.Writer) (*web.Server, error) {
	opts.Listen, opts.Token = f.listen, f.token
	srv, err := web.New(opts)
	if err != nil {
		return nil, err
	}
	if err := srv.Listen(); err != nil {
		return nil, err
	}
	if err := printServeBanner(srv, out); err != nil {
		return nil, err
	}
	return srv, nil
}

// runServe runs browser mode: the same Go app and the same frontend, served
// over HTTP for a browser instead of a desktop window (internal/web).
func runServe(args []string) error {
	f, err := parseServe(args, os.Getenv)
	if err != nil {
		return err
	}
	version, err := productVersion()
	if err != nil {
		return err
	}
	a, err := app.New(version)
	if err != nil {
		return err
	}
	// Ctrl+C and a service manager's SIGTERM close connections and
	// terminals before the process goes.
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	hub := events.NewHub()
	app.Serve(ctx, a, hub)
	defer a.Shutdown(context.Background())

	dist, err := fs.Sub(assets, "frontend/dist")
	if err != nil {
		return err
	}
	srv, err := browserServer(f, web.Options{
		Assets: dist,
		App:    a,
		Hub:    hub,
		Media:  app.MediaMiddleware(a),
	}, os.Stdout)
	if err != nil {
		return err
	}
	app.LogInfo(a, "browser mode listening", "addr", srv.Addr(), "loopback", srv.Loopback())

	done := make(chan error, 1)
	go func() { done <- srv.Serve() }()
	select {
	case <-ctx.Done():
		shutCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		return srv.Shutdown(shutCtx)
	case err := <-done:
		return err
	}
}

// printServeBanner tells the person where to open the app, and what the
// token means: it is the only thing standing between a browser and their
// servers.
func printServeBanner(s *web.Server, out io.Writer) error {
	var b strings.Builder
	fmt.Fprintf(&b, "\nDavish is serving in a browser.\n\n  %s\n\n", s.URL())
	b.WriteString("Open that address once to sign in. A new token is printed each time Davish starts.\n")
	if !s.Loopback() {
		b.WriteString("\nThis address is reachable from other computers, and the connection is not encrypted.\n")
		b.WriteString("Put an SSH tunnel or a TLS proxy in front of it before using it beyond this machine.\n")
	}
	b.WriteString("\nPress Ctrl+C to stop.\n")
	// The token is only ever printed here, so a banner that could not be
	// written means nobody can sign in: the caller says so and stops.
	_, err := io.WriteString(out, b.String())
	return err
}

// appMenu keeps the standard macOS menus: without the Edit menu, copy/paste
// shortcuts do not reach the webview. The Window menu is left out on purpose:
// its ⌘M would minimize the whole app instead of the focused in-app window.
func appMenu() *menu.Menu {
	if runtime.GOOS != "darwin" {
		return nil
	}
	m := menu.NewMenu()
	m.Append(menu.AppMenu())
	m.Append(menu.EditMenu())
	return m
}

// webviewPolicy maps perf's policy name to Wails'.
func webviewPolicy(p string) linux.WebviewGpuPolicy {
	switch p {
	case perf.GPUAlways:
		return linux.WebviewGpuPolicyAlways
	case perf.GPUOnDemand:
		return linux.WebviewGpuPolicyOnDemand
	default:
		return linux.WebviewGpuPolicyNever
	}
}
