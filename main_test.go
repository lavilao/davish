package main

import (
	"context"
	"io"
	"io/fs"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"davish/internal/events"
	"davish/internal/web"
)

// serveStub stands in for *app.App: /rpc dispatches by method name, so a stub
// is enough to exercise browser mode's own path without a config dir, a
// keychain or a server to talk to.
type serveStub struct{}

func (serveStub) Add(a, b int) (int, error) { return a + b, nil }
func (serveStub) ListServers() []string     { return []string{"sea"} }

// testDist is the built frontend as far as the server reads it.
func testDist() fs.FS {
	return fstest.MapFS{
		"index.html": &fstest.MapFile{
			Data: []byte("<!doctype html><html><head><title>Davish</title></head><body></body></html>"),
		},
	}
}

func serveOptions() web.Options {
	return web.Options{
		Assets: testDist(),
		App:    serveStub{},
		Hub:    events.NewHub(),
		Log:    slog.New(slog.NewTextHandler(io.Discard, nil)),
	}
}

func TestServeIsOptIn(t *testing.T) {
	for _, tc := range []struct {
		name string
		args []string
		ok   bool
		rest []string
	}{
		{"nothing", nil, false, nil},
		{"a flag for the app", []string{"--help"}, false, nil},
		{"a file to open", []string{"/home/me/notes.txt"}, false, nil},
		{"a near miss", []string{"serve2"}, false, nil},
		{"the wrong case", []string{"Serve"}, false, nil},
		{"serve", []string{"serve"}, true, nil},
		{"serve and its flags", []string{"serve", "--listen", "0.0.0.0:9000"}, true, []string{"--listen", "0.0.0.0:9000"}},
	} {
		rest, ok := serveCommand(tc.args)
		if ok != tc.ok || !slices.Equal(rest, tc.rest) {
			t.Errorf("%s: serveCommand(%q) = %q, %v; want %q, %v",
				tc.name, tc.args, rest, ok, tc.rest, tc.ok)
		}
	}
}

func TestServeFlags(t *testing.T) {
	env := func(token string) func(string) string {
		return func(key string) string {
			if key == "DAVISH_WEB_TOKEN" {
				return token
			}
			return ""
		}
	}

	f, err := parseServe(nil, env(""))
	if err != nil {
		t.Fatalf("no arguments: %v", err)
	}
	if f.listen != "127.0.0.1:8788" || f.token != "" {
		t.Fatalf("defaults are listen %q, token %q", f.listen, f.token)
	}

	f, err = parseServe(nil, env("from-the-service-file"))
	if err != nil || f.token != "from-the-service-file" {
		t.Fatalf("token from the environment is %q (%v)", f.token, err)
	}

	f, err = parseServe([]string{"--listen", "0.0.0.0:9000", "--token", "from-the-flag"},
		env("from-the-service-file"))
	if err != nil || f.listen != "0.0.0.0:9000" || f.token != "from-the-flag" {
		t.Fatalf("flags are listen %q, token %q (%v)", f.listen, f.token, err)
	}

	for _, args := range [][]string{{"--nope"}, {"open"}} {
		if _, err := parseServe(args, env("")); err == nil {
			t.Errorf("%q was accepted", args)
		}
	}
}

// answer is one response, read and closed, so nothing holds the body open.
type answer struct {
	status   int
	location string
	cookies  []*http.Cookie
	body     string
}

func ask(t *testing.T, client *http.Client, method, target, body string, cookies []*http.Cookie) answer {
	t.Helper()
	var send io.Reader
	if body != "" {
		send = strings.NewReader(body)
	}
	req, err := http.NewRequest(method, target, send)
	if err != nil {
		t.Fatalf("%s %s: %v", method, target, err)
	}
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	for _, c := range cookies {
		req.AddCookie(c)
	}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, target, err)
	}
	defer resp.Body.Close() //nolint:errcheck // read only
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read %s %s: %v", method, target, err)
	}
	return answer{resp.StatusCode, resp.Header.Get("Location"), resp.Cookies(), string(b)}
}

// stopServing shuts a test server down; a test that checks the error does it
// itself, and this is the cleanup for the ones that do not.
func stopServing(srv *web.Server) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = srv.Shutdown(ctx)
}

func TestBrowserModeServesTheApp(t *testing.T) {
	var banner strings.Builder
	srv, err := browserServer(serveFlags{listen: "127.0.0.1:0", token: "run-token"}, serveOptions(), &banner)
	if err != nil {
		t.Fatalf("browserServer: %v", err)
	}
	t.Cleanup(func() { stopServing(srv) })

	served := make(chan error, 1)
	go func() { served <- srv.Serve() }()

	base := "http://" + srv.Addr()
	// The banner is printed before serving, with the address that signs in.
	if got := banner.String(); !strings.Contains(got, base+"/?token=run-token") ||
		!strings.Contains(got, "Press Ctrl+C") {
		t.Fatalf("banner is %q", got)
	}
	if strings.Contains(banner.String(), "reachable from other computers") {
		t.Fatalf("a loopback address warns about the network: %q", banner.String())
	}

	client := &http.Client{
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}

	// A browser without a session lands on the sign-in page.
	if got := ask(t, client, http.MethodGet, base+"/", "", nil); got.status != http.StatusSeeOther ||
		got.location != "/login" {
		t.Fatalf("GET / answered %d to %q", got.status, got.location)
	}

	// The printed address signs it in once and takes the token back out of
	// the address.
	signed := ask(t, client, http.MethodGet, base+"/?token=run-token", "", nil)
	if signed.status != http.StatusSeeOther || signed.location != "/" {
		t.Fatalf("sign-in answered %d to %q", signed.status, signed.location)
	}
	if len(signed.cookies) == 0 {
		t.Fatal("sign-in set no session cookie")
	}

	// Then the app's own page, with the flag that installs the browser
	// bridge instead of the preview's sample data.
	page := ask(t, client, http.MethodGet, base+"/", "", signed.cookies)
	if page.status != http.StatusOK || !strings.Contains(page.body, "__DAVISH_WEB__") {
		t.Fatalf("GET / answered %d without the bridge flag: %s", page.status, page.body)
	}

	// A binding call, as the page's bridge makes it.
	got := ask(t, client, http.MethodPost, base+"/rpc", `{"method":"Add","args":[2,3]}`, signed.cookies)
	if got.status != http.StatusOK || strings.TrimSpace(got.body) != `{"result":5}` {
		t.Fatalf("POST /rpc answered %d: %s", got.status, got.body)
	}

	// Signing out ends the session the page was using.
	if out := ask(t, client, http.MethodPost, base+"/logout", "", signed.cookies); out.status != http.StatusSeeOther {
		t.Fatalf("logout answered %d", out.status)
	}
	if after := ask(t, client, http.MethodGet, base+"/", "", signed.cookies); after.status != http.StatusSeeOther {
		t.Fatalf("after signing out, GET / answered %d", after.status)
	}

	// Shutting down stops serving, and Serve reports no error for it.
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := srv.Shutdown(ctx); err != nil {
		t.Fatalf("Shutdown: %v", err)
	}
	select {
	case err := <-served:
		if err != nil {
			t.Fatalf("Serve: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Serve did not return after Shutdown")
	}
	resp, err := client.Get(base + "/")
	if err == nil {
		resp.Body.Close() //nolint:errcheck,gosec // read only
		t.Fatal("still serving after Shutdown")
	}
}

func TestBannerWarnsBeyondLoopback(t *testing.T) {
	var banner strings.Builder
	srv, err := browserServer(serveFlags{listen: "0.0.0.0:0", token: "run-token"}, serveOptions(), &banner)
	if err != nil {
		t.Fatalf("browserServer: %v", err)
	}
	t.Cleanup(func() { stopServing(srv) })

	if srv.Loopback() {
		t.Fatal("0.0.0.0 is reported as loopback")
	}
	for _, want := range []string{"reachable from other computers", "not encrypted", "http://127.0.0.1:"} {
		if !strings.Contains(banner.String(), want) {
			t.Fatalf("banner has no %q: %s", want, banner.String())
		}
	}
}
