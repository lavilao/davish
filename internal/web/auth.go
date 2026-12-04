package web

import (
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"html"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"

	"davish/internal/apperr"
)

// cookie is the session cookie's name.
const cookie = "davish_web"

// sessionFor is how long a signed-in browser stays signed in; the token it
// came from stays valid until the server stops.
const sessionFor = 12 * time.Hour

// sessions holds the signed-in browsers in memory: quitting Davish signs
// every one of them out, which is what its owner expects.
type sessions struct {
	mu  sync.Mutex
	ids map[string]time.Time
}

func newSessions() *sessions { return &sessions{ids: map[string]time.Time{}} }

func (s *sessions) add(id string, until time.Time) {
	s.mu.Lock()
	s.ids[id] = until
	s.mu.Unlock()
}

func (s *sessions) valid(id string) bool {
	if id == "" {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	until, ok := s.ids[id]
	if !ok {
		return false
	}
	if time.Now().After(until) {
		delete(s.ids, id)
		return false
	}
	return true
}

func (s *sessions) drop(id string) {
	s.mu.Lock()
	delete(s.ids, id)
	s.mu.Unlock()
}

// tokenOK compares in constant time, so a wrong token cannot be guessed a
// character at a time.
func (s *Server) tokenOK(tok string) bool {
	return subtle.ConstantTimeCompare([]byte(tok), []byte(s.token)) == 1
}

// secure keeps the cookie off plain HTTP, but still works behind a proxy
// that terminated TLS.
func secure(r *http.Request) bool {
	return r.TLS != nil || strings.EqualFold(r.Header.Get("X-Forwarded-Proto"), "https")
}

func (s *Server) startSession(w http.ResponseWriter, r *http.Request) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		s.log.Error("browser mode: session id", "err", err)
		return
	}
	id := hex.EncodeToString(b)
	s.sess.add(id, time.Now().Add(sessionFor))
	//nolint:gosec // HttpOnly and SameSite are set; Secure follows the request, since a browser drops it over plain HTTP.
	http.SetCookie(w, &http.Cookie{
		Name:     cookie,
		Value:    id,
		Path:     "/",
		MaxAge:   int(sessionFor.Seconds()),
		HttpOnly: true,
		SameSite: http.SameSiteStrictMode,
		Secure:   secure(r),
	})
}

// signedIn accepts the session cookie, and the token itself for curl and
// for the first load that sets the cookie.
func (s *Server) signedIn(r *http.Request) bool {
	if h := r.Header.Get("Authorization"); len(h) > len("Bearer ") && h[:len("Bearer ")] == "Bearer " {
		if s.tokenOK(h[len("Bearer "):]) {
			return true
		}
	}
	if tok := r.URL.Query().Get("token"); tok != "" && s.tokenOK(tok) {
		return true
	}
	c, err := r.Cookie(cookie)
	if err != nil {
		return false
	}
	return s.sess.valid(c.Value)
}

// isAPI reports whether the request wants data rather than a page, so a
// signed-out call gets 401 instead of a redirect to the login page.
func isAPI(r *http.Request) bool {
	switch r.URL.Path {
	case "/rpc", "/events", "/emit":
		return true
	default:
		return r.Header.Get("Accept") == "application/json"
	}
}

// requireSession gates everything but /login and /logout.
func (s *Server) requireSession(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if s.signedIn(r) {
			next.ServeHTTP(w, r)
			return
		}
		if isAPI(r) {
			writeError(w, http.StatusUnauthorized,
				apperr.New(apperr.Internal, "sign in first: open the address davish serve printed"))
			return
		}
		http.Redirect(w, r, "/login", http.StatusSeeOther)
	})
}

// signInFromURL trades a ?token= in the address bar for the session cookie
// and redirects to the same page without it, so the token does not stay in
// the browser's history.
func (s *Server) signInFromURL(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tok := r.URL.Query().Get("token")
		if tok == "" || r.Method != http.MethodGet {
			next.ServeHTTP(w, r)
			return
		}
		if !s.tokenOK(tok) {
			http.Redirect(w, r, "/login", http.StatusSeeOther)
			return
		}
		s.startSession(w, r)
		q := r.URL.Query()
		q.Del("token")
		u := *r.URL
		u.RawQuery = q.Encode()
		// The target is r.URL's own path and query, which carry no scheme
		// or host, so it cannot lead to another site.
		http.Redirect(w, r, u.String(), http.StatusSeeOther) //nolint:gosec // relative, see above
	})
}

// login shows the token form, and accepts it.
func (s *Server) login(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		s.loginPage(w, "", http.StatusOK)
	case http.MethodPost:
		if err := r.ParseForm(); err != nil {
			s.loginPage(w, "That form could not be read.", http.StatusBadRequest)
			return
		}
		if !s.tokenOK(r.PostFormValue("token")) {
			// A token is 64 hex characters, but a pause costs nothing.
			time.Sleep(500 * time.Millisecond)
			s.loginPage(w, "That token is not right.", http.StatusUnauthorized)
			return
		}
		s.startSession(w, r)
		http.Redirect(w, r, "/", http.StatusSeeOther)
	default:
		w.Header().Set("Allow", "GET, POST")
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
	}
}

func (s *Server) loginPage(w http.ResponseWriter, message string, status int) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	// Not a format string: the page's CSS is full of %.
	page := strings.Replace(loginHTML, "{{message}}", html.EscapeString(message), 1)
	if _, err := io.WriteString(w, page); err != nil {
		s.log.Debug("browser mode: login page", "err", err)
	}
}

// logout ends this browser's session. The frontend's Quit calls it, so
// quitting the app leaves nobody signed in.
func (s *Server) logout(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", "POST")
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if c, err := r.Cookie(cookie); err == nil {
		s.sess.drop(c.Value)
	}
	//nolint:gosec // HttpOnly and SameSite are set; Secure follows the request, since a browser drops it over plain HTTP.
	http.SetCookie(w, &http.Cookie{
		Name:     cookie,
		Value:    "",
		Path:     "/",
		MaxAge:   -1,
		HttpOnly: true,
		SameSite: http.SameSiteStrictMode,
		Secure:   secure(r),
	})
	http.Redirect(w, r, "/login", http.StatusSeeOther)
}

// loginHTML is the sign-in page: one field, for the token `davish serve`
// prints. {{message}} is the note about the last attempt.
const loginHTML = `<!doctype html>
<html lang="en">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<link href="/favicon.png" rel="icon" type="image/png">
<title>Davish</title>
<style>
  :root { color-scheme: dark; }
  body { margin: 0; min-height: 100vh; display: grid; place-items: center;
    background: #10131a; color: #e7ecf5;
    font: 15px/1.5 system-ui, -apple-system, "Segoe UI", sans-serif; }
  form { width: min(27rem, 88vw); padding: 2rem; border-radius: 14px;
    background: #1a1f29; box-shadow: 0 12px 40px #0008; }
  h1 { margin: 0 0 .35rem; font-size: 1.3rem; letter-spacing: -.01em; }
  p { margin: 0 0 1.1rem; color: #93a0b4; }
  code { color: #cbd5e1; }
  input { width: 100%; box-sizing: border-box; padding: .7rem .8rem;
    border: 1px solid #2c3444; border-radius: 9px; background: #10141c;
    color: inherit; font: inherit; }
  input:focus { outline: 2px solid #3b82f6; outline-offset: 1px; }
  button { margin-top: .9rem; width: 100%; padding: .7rem; border: 0;
    border-radius: 9px; background: #3b82f6; color: #fff; font: inherit;
    font-weight: 600; cursor: pointer; }
  .error { margin: .9rem 0 0; color: #fca5a5; }
</style>
</head>
<body>
<form method="post" action="/login">
  <h1>Davish</h1>
  <p>Paste the sign-in token printed where <code>Davish serve</code> is running.</p>
  <!-- A password field without a username makes browsers warn; this one is not used. -->
  <input name="username" type="text" autocomplete="username" value="davish" hidden>
  <input name="token" type="password" autocomplete="current-password" autofocus required>
  <button type="submit">Sign in</button>
  <p class="error">{{message}}</p>
</form>
</body>
</html>
`
