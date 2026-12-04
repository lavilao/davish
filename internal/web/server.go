// Package web serves Davish to a browser (`davish serve`), for a computer
// that cannot run the desktop app.
//
// It is the same Go app and the same frontend as the desktop build. The
// frontend's bindings call POST /rpc, which dispatches to App's exported
// methods by name, and the events it listens for arrive on an SSE stream
// (/events) from the hub (internal/events). The page comes from the embed FS
// main.go already carries, with one added script that tells the frontend to
// install the browser bridge (frontend/src/lib/api/web.ts) instead of running
// on the browser preview's sample data.
//
// Everything but /login and /logout needs the session cookie that the token
// printed at start signs in. The actions only a desktop can do (choosing a
// file on that computer, revealing one, Touch ID, updating itself) answer
// WEB_UNAVAILABLE rather than failing halfway; see deny.go.
package web

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"path"
	"strings"
	"time"

	"davish/internal/apperr"
	"davish/internal/events"
)

// Options configures a Server. App is any value whose exported methods are
// the bindings (in the app, *app.App); it is an any so this package does not
// import the app, and so tests can dispatch to a stub.
type Options struct {
	// Listen is the host:port to serve on.
	Listen string
	// Token signs a browser in. Empty means a new one is generated and
	// printed once by the caller.
	Token string
	// Assets is the built frontend (frontend/dist), with index.html at its
	// root.
	Assets fs.FS
	// App holds the methods /rpc dispatches to.
	App any
	// Hub carries the app's events to the event stream.
	Hub *events.Hub
	// Log receives what the server reports. Nil writes to stderr.
	Log *slog.Logger
	// Media serves /media/ (app.MediaMiddleware). Nil leaves it out.
	Media func(http.Handler) http.Handler
}

// Server is browser mode's HTTP server.
type Server struct {
	opts  Options
	log   *slog.Logger
	token string
	sess  *sessions
	mux   http.Handler
	ln    net.Listener
	http  *http.Server
}

// New builds a server; call Listen before Serve.
func New(opts Options) (*Server, error) {
	if opts.Assets == nil {
		return nil, errors.New("web: no assets")
	}
	if opts.Hub == nil {
		return nil, errors.New("web: no event hub")
	}
	if opts.App == nil {
		return nil, errors.New("web: no app")
	}
	if opts.Log == nil {
		opts.Log = slog.New(slog.NewTextHandler(os.Stderr, nil))
	}
	token := opts.Token
	if token == "" {
		b := make([]byte, 32)
		if _, err := rand.Read(b); err != nil {
			return nil, err
		}
		token = hex.EncodeToString(b)
	}
	s := &Server{opts: opts, log: opts.Log, token: token, sess: newSessions()}
	s.mux = s.routes()
	return s, nil
}

// Handler is the server's routes, for tests and for embedding.
func (s *Server) Handler() http.Handler { return s.mux }

// Token is the sign-in token this run accepts.
func (s *Server) Token() string { return s.token }

func (s *Server) routes() http.Handler {
	// Everything here needs a session; /login and /logout are outside it,
	// since a browser without one has to be able to reach them.
	protected := http.NewServeMux()
	protected.HandleFunc("/rpc", s.rpc)
	protected.HandleFunc("/emit", s.emit)
	protected.HandleFunc("/", s.static)

	var inner http.Handler = protected
	if s.opts.Media != nil {
		// Before the mux, which would otherwise answer /media/ with
		// index.html; after the session check, so pictures need a session
		// too.
		inner = s.opts.Media(inner)
	}
	inner = s.requireSession(inner)

	root := http.NewServeMux()
	root.HandleFunc("/login", s.login)
	root.HandleFunc("/logout", s.logout)
	// The event stream says a tab's session is over in a frame instead of a
	// 401, which a browser logs as a failed request on every reconnect;
	// s.events checks the session itself.
	root.HandleFunc("/events", s.events)
	// The icon is the same file for the app and the login page, which a
	// browser asks for without a session.
	root.HandleFunc("/favicon.png", s.favicon)
	root.Handle("/", s.signInFromURL(inner))
	return s.headers(root)
}

// headers sets what every response carries.
func (s *Server) headers(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("X-Frame-Options", "DENY")
		h.Set("Referrer-Policy", "no-referrer")
		next.ServeHTTP(w, r)
	})
}

func (s *Server) static(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	name := strings.TrimPrefix(path.Clean("/"+r.URL.Path), "/")
	if name == "" || name == "index.html" {
		s.index(w)
		return
	}
	// path.Clean drops any .. above, and ValidPath refuses what is left of
	// one (a name the embed FS has nothing at either).
	if !fs.ValidPath(name) {
		http.NotFound(w, r)
		return
	}
	// The build names its chunks by content, so they never change.
	if strings.HasPrefix(name, "assets/") {
		w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
	}
	http.ServeFileFS(w, r, s.opts.Assets, name) //nolint:gosec // name is cleaned and valid above
}

// favicon serves the app's icon, which the page names in index.html.
func (s *Server) favicon(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	// The build ships it once, so it can be cached for a day.
	w.Header().Set("Cache-Control", "public, max-age=86400")
	http.ServeFileFS(w, r, s.opts.Assets, "favicon.png") //nolint:gosec // a constant in the embed FS
}

func (s *Server) index(w http.ResponseWriter) {
	b, err := fs.ReadFile(s.opts.Assets, "index.html")
	if err != nil {
		s.log.Error("browser mode: index.html", "err", err)
		http.Error(w, "this build has no index.html", http.StatusInternalServerError)
		return
	}
	// Before the app's module, so the app knows where it runs from its
	// first line (boot.go). The file in the build stays untouched for the
	// desktop app.
	b = bytes.Replace(b, []byte("</head>"), []byte(bootScript+"</head>"), 1)
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	// A reload must pick up a rebuilt app, and the page is a shell only.
	w.Header().Set("Cache-Control", "no-store")
	if _, err := w.Write(b); err != nil {
		s.log.Debug("browser mode: index write", "err", err)
	}
}

// Listen binds the address, so Addr and URL can be printed before Serve.
func (s *Server) Listen() error {
	ln, err := net.Listen("tcp", s.opts.Listen)
	if err != nil {
		return err
	}
	s.ln = ln
	s.http = &http.Server{
		Handler:           s.mux,
		ReadHeaderTimeout: 10 * time.Second,
		// No WriteTimeout: an event stream stays open as long as its tab.
		IdleTimeout: 120 * time.Second,
		ErrorLog:    slog.NewLogLogger(s.log.Handler(), slog.LevelDebug),
	}
	return nil
}

// Addr is the address being served on, once Listen has run.
func (s *Server) Addr() string {
	if s.ln == nil {
		return s.opts.Listen
	}
	return s.ln.Addr().String()
}

// URL is the address to open, with the token that signs the browser in.
func (s *Server) URL() string {
	host, port, err := net.SplitHostPort(s.Addr())
	if err != nil {
		return "http://" + s.Addr() + "/?token=" + s.token
	}
	if host == "" || host == "0.0.0.0" || host == "::" {
		host = "127.0.0.1"
	}
	u := url.URL{
		Scheme:   "http",
		Host:     net.JoinHostPort(host, port),
		Path:     "/",
		RawQuery: url.Values{"token": {s.token}}.Encode(),
	}
	return u.String()
}

// Loopback reports whether only this computer can reach Addr, so the caller
// can warn about serving to a network without TLS.
func (s *Server) Loopback() bool {
	host, _, err := net.SplitHostPort(s.Addr())
	if err != nil {
		return false
	}
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// Serve answers requests until Shutdown. Listen must have run.
func (s *Server) Serve() error {
	if s.http == nil {
		return errors.New("web: Listen first")
	}
	if err := s.http.Serve(s.ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

// Shutdown stops serving, letting an in-flight call finish.
func (s *Server) Shutdown(ctx context.Context) error {
	if s.http == nil {
		return nil
	}
	if err := s.http.Shutdown(ctx); err != nil {
		return fmt.Errorf("web: shutdown: %w", err)
	}
	return nil
}

// writeJSON answers one call.
func writeJSON(w http.ResponseWriter, status int, body any) {
	b, err := json.Marshal(body)
	if err != nil {
		http.Error(w, "could not encode the answer", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	if _, err := w.Write(b); err != nil {
		return
	}
}

// writeError answers a failed call in the shape errors.ts reads: the code
// and an English detail, never the system's own error text.
func writeError(w http.ResponseWriter, status int, err error) {
	writeJSON(w, status, map[string]any{"error": apperr.Format(err)})
}
