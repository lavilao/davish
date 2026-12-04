package web

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"davish/internal/apperr"
	"davish/internal/events"
)

// stub stands in for *app.App: the dispatcher only needs exported methods.
type stub struct{}

func (stub) Add(a, b int) (int, error) { return a + b, nil }
func (stub) Hello(name string) string  { return "hello " + name }
func (stub) Nothing()                  {}
func (stub) Save(data []byte) int      { return len(data) }
func (stub) Fail() error               { return apperr.New(apperr.InvalidInput, "bad input") }
func (stub) Panic()                    { panic("boom") }
func (stub) Relaunch() error           { return nil }

func newTestServer(t *testing.T) (*Server, *events.Hub, *httptest.Server) {
	t.Helper()
	hub := events.NewHub()
	assets := fstest.MapFS{
		"index.html": &fstest.MapFile{
			Data: []byte("<!doctype html><html><head><title>Davish</title></head><body></body></html>"),
		},
		"assets/app.js": &fstest.MapFile{Data: []byte("console.log('davish')")},
	}
	s, err := New(Options{
		Listen: "127.0.0.1:0",
		Token:  "secret",
		Assets: assets,
		App:    stub{},
		Hub:    hub,
		Log:    slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	ts := httptest.NewServer(s.Handler())
	t.Cleanup(ts.Close)
	return s, hub, ts
}

// answer is one response, read and closed, so nothing holds the body open.
type answer struct {
	status  int
	header  http.Header
	cookies []*http.Cookie
	body    string
}

func (a answer) location() string { return a.header.Get("Location") }

// do sends req and reads the whole answer.
func do(t *testing.T, c *http.Client, req *http.Request) answer {
	t.Helper()
	resp, err := c.Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", req.Method, req.URL, err)
	}
	defer resp.Body.Close() //nolint:errcheck // read only
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read body: %v", err)
	}
	return answer{resp.StatusCode, resp.Header, resp.Cookies(), string(b)}
}

// noRedirect reports the redirect itself rather than following it.
func noRedirect() *http.Client {
	return &http.Client{
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
}

// signedIn returns a client holding a session cookie.
func signedIn(t *testing.T, ts *httptest.Server) *http.Client {
	t.Helper()
	jar, err := cookiejar.New(nil)
	if err != nil {
		t.Fatalf("cookiejar: %v", err)
	}
	// The jar keeps the cookie the redirect sets; not following the redirect
	// keeps the answer the login itself gives.
	c := &http.Client{
		Jar:           jar,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	resp, err := c.PostForm(ts.URL+"/login", url.Values{"token": {"secret"}})
	if err != nil {
		t.Fatalf("login: %v", err)
	}
	defer resp.Body.Close() //nolint:errcheck // read only
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("login answered %d", resp.StatusCode)
	}
	return c
}

func call(t *testing.T, c *http.Client, ts *httptest.Server, body string) answer {
	t.Helper()
	req, err := http.NewRequest(http.MethodPost, ts.URL+"/rpc", strings.NewReader(body))
	if err != nil {
		t.Fatalf("request: %v", err)
	}
	req.Header.Set("Content-Type", "application/json")
	return do(t, c, req)
}

func get(t *testing.T, c *http.Client, target string) answer {
	t.Helper()
	req, err := http.NewRequest(http.MethodGet, target, nil)
	if err != nil {
		t.Fatalf("request: %v", err)
	}
	return do(t, c, req)
}

func TestPageNeedsSignIn(t *testing.T) {
	_, _, ts := newTestServer(t)

	if got := get(t, noRedirect(), ts.URL+"/"); got.status != http.StatusSeeOther || got.location() != "/login" {
		t.Fatalf("GET / answered %d to %q, want a redirect to /login", got.status, got.location())
	}

	if got := call(t, noRedirect(), ts, `{"method":"Hello","args":["x"]}`); got.status != http.StatusUnauthorized {
		t.Fatalf("unsigned call answered %d (%s)", got.status, got.body)
	}
}

func TestWrongTokenIsRefused(t *testing.T) {
	_, _, ts := newTestServer(t)
	resp, err := noRedirect().PostForm(ts.URL+"/login", url.Values{"token": {"nope"}})
	if err != nil {
		t.Fatalf("login: %v", err)
	}
	defer resp.Body.Close() //nolint:errcheck // read only
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("wrong token answered %d", resp.StatusCode)
	}
	if len(resp.Cookies()) != 0 {
		t.Fatalf("wrong token set a cookie: %v", resp.Cookies())
	}
}

func TestTokenInURLSignsInAndLeavesTheAddress(t *testing.T) {
	_, _, ts := newTestServer(t)

	got := get(t, noRedirect(), ts.URL+"/?token=secret")
	if got.status != http.StatusSeeOther || got.location() != "/" {
		t.Fatalf("sign-in answered %d to %q", got.status, got.location())
	}
	var session *http.Cookie
	for _, c := range got.cookies {
		if c.Name == cookie {
			session = c
		}
	}
	if session == nil || session.Value == "" || !session.HttpOnly {
		t.Fatalf("no usable session cookie: %v", got.cookies)
	}
}

func TestIndexCarriesTheBridgeFlag(t *testing.T) {
	_, _, ts := newTestServer(t)
	got := get(t, signedIn(t, ts), ts.URL+"/")
	if got.status != http.StatusOK {
		t.Fatalf("GET / answered %d", got.status)
	}
	if !strings.Contains(got.body, "__DAVISH_WEB__") {
		t.Fatalf("index.html has no bridge flag: %s", got.body)
	}
	if ct := got.header.Get("Content-Type"); !strings.HasPrefix(ct, "text/html") {
		t.Fatalf("index.html is %q", ct)
	}
}

func TestAssetIsServed(t *testing.T) {
	_, _, ts := newTestServer(t)
	got := get(t, signedIn(t, ts), ts.URL+"/assets/app.js")
	if got.status != http.StatusOK || !strings.Contains(got.body, "davish") {
		t.Fatalf("asset answered %d: %s", got.status, got.body)
	}
	if cache := got.header.Get("Cache-Control"); !strings.Contains(cache, "immutable") {
		t.Fatalf("asset cache header is %q", cache)
	}
}

func TestRPCCallsAndResults(t *testing.T) {
	_, _, ts := newTestServer(t)
	c := signedIn(t, ts)

	for _, tc := range []struct {
		name string
		body string
		want string
	}{
		{"two results", `{"method":"Add","args":[2,3]}`, `{"result":5}`},
		{"one result", `{"method":"Hello","args":["sea"]}`, `{"result":"hello sea"}`},
		{"no results", `{"method":"Nothing","args":[]}`, `{"result":null}`},
		{"base64 bytes", `{"method":"Save","args":["aGk="]}`, `{"result":2}`},
	} {
		got := call(t, c, ts, tc.body)
		if got.status != http.StatusOK {
			t.Fatalf("%s answered %d: %s", tc.name, got.status, got.body)
		}
		if strings.TrimSpace(got.body) != tc.want {
			t.Fatalf("%s answered %s, want %s", tc.name, got.body, tc.want)
		}
	}
}

func TestRPCReportsTheErrorCode(t *testing.T) {
	_, _, ts := newTestServer(t)
	got := call(t, signedIn(t, ts), ts, `{"method":"Fail","args":[]}`)
	// A call that ran and failed answers 200: a browser logs every 4xx and
	// 5xx response as a console error, and the app reads the code from the body.
	if got.status != http.StatusOK {
		t.Fatalf("failed call answered %d", got.status)
	}
	var body struct {
		Error apperr.Error `json:"error"`
	}
	if err := json.Unmarshal([]byte(got.body), &body); err != nil {
		t.Fatalf("unmarshal %s: %v", got.body, err)
	}
	if body.Error.Code != apperr.InvalidInput {
		t.Fatalf("code is %q, want %q", body.Error.Code, apperr.InvalidInput)
	}
}

func TestRPCPanicBecomesInternal(t *testing.T) {
	_, _, ts := newTestServer(t)
	got := call(t, signedIn(t, ts), ts, `{"method":"Panic","args":[]}`)
	if got.status != http.StatusInternalServerError {
		t.Fatalf("panicking call answered %d", got.status)
	}
	if strings.Contains(got.body, "boom") {
		t.Fatalf("the panic's own text reached the browser: %s", got.body)
	}
	if !strings.Contains(got.body, string(apperr.Internal)) {
		t.Fatalf("want %s, got %s", apperr.Internal, got.body)
	}
}

func TestRPCRefusesWhatNeedsADesktop(t *testing.T) {
	_, _, ts := newTestServer(t)
	got := call(t, signedIn(t, ts), ts, `{"method":"Relaunch","args":[]}`)
	if got.status != http.StatusOK {
		t.Fatalf("denied call answered %d", got.status)
	}
	if !strings.Contains(got.body, string(apperr.WebUnavailable)) {
		t.Fatalf("want %s, got %s", apperr.WebUnavailable, got.body)
	}
}

func TestRPCRejectsBadCalls(t *testing.T) {
	_, _, ts := newTestServer(t)
	c := signedIn(t, ts)

	for _, tc := range []struct {
		name string
		body string
		want apperr.Code
		// A request without a method is malformed before any call runs; a
		// call that ran and could not find or read a method answers 200.
		status int
	}{
		{"unknown method", `{"method":"Nope","args":[]}`, apperr.NotFound, http.StatusOK},
		{"wrong arity", `{"method":"Add","args":[1]}`, apperr.InvalidInput, http.StatusOK},
		{"wrong type", `{"method":"Add","args":["one",2]}`, apperr.InvalidInput, http.StatusOK},
		{"no method", `{"args":[]}`, apperr.InvalidInput, http.StatusBadRequest},
	} {
		got := call(t, c, ts, tc.body)
		if got.status != tc.status {
			t.Fatalf("%s answered %d: %s", tc.name, got.status, got.body)
		}
		if !strings.Contains(got.body, string(tc.want)) {
			t.Fatalf("%s: want %s, got %s", tc.name, tc.want, got.body)
		}
	}

	// The event stream answers GET only.
	req, err := http.NewRequest(http.MethodPost, ts.URL+"/events", nil)
	if err != nil {
		t.Fatalf("request: %v", err)
	}
	if got := do(t, c, req); got.status != http.StatusMethodNotAllowed {
		t.Fatalf("POST /events answered %d", got.status)
	}
}

func TestEventStreamSignsOutAnEndedSession(t *testing.T) {
	_, _, ts := newTestServer(t)
	// No session: the tab's is over, so the stream ends with a frame rather
	// than a 401, which a browser logs as an error on every reconnect.
	got := get(t, ts.Client(), ts.URL+"/events")
	if got.status != http.StatusOK {
		t.Fatalf("ended session answered %d", got.status)
	}
	if ct := got.header.Get("Content-Type"); !strings.HasPrefix(ct, "text/event-stream") {
		t.Fatalf("event stream is %q", ct)
	}
	if !strings.Contains(got.body, `"name":"session:end"`) {
		t.Fatalf("no session:end frame: %s", got.body)
	}
}

func TestEventStreamCarriesEmissions(t *testing.T) {
	_, hub, ts := newTestServer(t)
	c := signedIn(t, ts)

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, ts.URL+"/events", nil)
	if err != nil {
		t.Fatalf("request: %v", err)
	}
	resp, err := c.Do(req)
	if err != nil {
		t.Fatalf("events: %v", err)
	}
	defer resp.Body.Close() //nolint:errcheck // read only
	if ct := resp.Header.Get("Content-Type"); !strings.HasPrefix(ct, "text/event-stream") {
		t.Fatalf("event stream is %q", ct)
	}

	// The handler subscribes a moment after the headers arrive; publishing
	// until one arrives keeps the test off that race.
	stop := make(chan struct{})
	defer close(stop)
	go func() {
		for {
			select {
			case <-stop:
				return
			case <-time.After(10 * time.Millisecond):
				hub.Publish(events.ConnStatus, map[string]string{"state": "connected"})
			}
		}
	}()

	lines := bufio.NewReader(resp.Body)
	for {
		line, err := lines.ReadString('\n')
		if err != nil {
			t.Fatalf("reading the stream: %v", err)
		}
		if !strings.HasPrefix(line, "data: ") {
			continue
		}
		var ev events.Event
		if err := json.Unmarshal([]byte(strings.TrimPrefix(line, "data: ")), &ev); err != nil {
			t.Fatalf("unmarshal %q: %v", line, err)
		}
		if ev.Name != events.ConnStatus {
			t.Fatalf("event name is %q", ev.Name)
		}
		return
	}
}

func TestLogoutEndsTheSession(t *testing.T) {
	_, _, ts := newTestServer(t)
	c := signedIn(t, ts)

	req, err := http.NewRequest(http.MethodPost, ts.URL+"/logout", nil)
	if err != nil {
		t.Fatalf("request: %v", err)
	}
	if got := do(t, c, req); got.status != http.StatusSeeOther {
		t.Fatalf("logout answered %d", got.status)
	}
	if got := get(t, c, ts.URL+"/"); got.status != http.StatusSeeOther {
		t.Fatalf("after logout, GET / answered %d", got.status)
	}
}

func TestUnknownAssetIsNotFound(t *testing.T) {
	_, _, ts := newTestServer(t)
	if got := get(t, signedIn(t, ts), ts.URL+"/nope.js"); got.status != http.StatusNotFound {
		t.Fatalf("unknown asset answered %d", got.status)
	}
}

func TestURLLoopbackAndToken(t *testing.T) {
	s, _, _ := newTestServer(t)
	s.opts.Listen = "127.0.0.1:8788"
	s.ln = nil
	if got := s.URL(); got != "http://127.0.0.1:8788/?token=secret" {
		t.Fatalf("URL is %q", got)
	}
	if !s.Loopback() {
		t.Fatal("127.0.0.1 is not reported as loopback")
	}
}
