package web

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"time"

	"davish/internal/apperr"
)

// heartbeat keeps a stream alive through proxies and tells a dead tab from a
// quiet one.
const heartbeat = 20 * time.Second

// events streams the app's events to one tab, as the Wails runtime would.
// Every frame is the default SSE event whose data is {"name":…,"payload":…}:
// event names carry a colon, and the frontend dispatches by name itself.
func (s *Server) events(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		w.Header().Set("Allow", "GET")
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	flusher, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "streaming is not supported here", http.StatusInternalServerError)
		return
	}
	h := w.Header()
	h.Set("Content-Type", "text/event-stream; charset=utf-8")
	h.Set("Cache-Control", "no-store")
	h.Set("Connection", "keep-alive")
	// nginx buffers a proxied response unless told not to, which would hold
	// every event until the buffer fills.
	h.Set("X-Accel-Buffering", "no")
	if !s.signedIn(r) {
		// The tab's session is over: Davish restarted, or 12 hours passed.
		// One frame says so and the tab signs in again; a 401 would be a
		// failed request in the browser's console on every reconnect.
		w.WriteHeader(http.StatusOK)
		if _, err := io.WriteString(w, "data: {\"name\":\"session:end\",\"payload\":null}\n\n"); err != nil {
			return
		}
		flusher.Flush()
		return
	}
	w.WriteHeader(http.StatusOK)
	// A tab that lost the connection reconnects on its own.
	if _, err := io.WriteString(w, "retry: 2000\n\n"); err != nil {
		return
	}
	flusher.Flush()

	ch, stop := s.opts.Hub.Subscribe()
	defer stop()
	tick := time.NewTicker(heartbeat)
	defer tick.Stop()

	for {
		select {
		case <-r.Context().Done():
			return
		case <-tick.C:
			if _, err := io.WriteString(w, ": ping\n\n"); err != nil {
				return
			}
			flusher.Flush()
		case ev, open := <-ch:
			if !open {
				return
			}
			// JSON keeps a payload on one line, as a data field must be.
			b, err := json.Marshal(ev)
			if err != nil {
				s.log.Warn("browser mode: event", "name", ev.Name, "err", err)
				continue
			}
			if _, err := fmt.Fprintf(w, "data: %s\n\n", b); err != nil {
				return
			}
			flusher.Flush()
		}
	}
}

// emit is the frontend's EventsEmit: it publishes to the other tabs, since
// Go is not listening for events from the page.
func (s *Server) emit(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", "POST")
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	var req struct {
		Name string            `json:"name"`
		Args []json.RawMessage `json:"args"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, apperr.New(apperr.InvalidInput, "could not read the event"))
		return
	}
	if req.Name == "" {
		writeError(w, http.StatusBadRequest, apperr.New(apperr.InvalidInput, "no event name given"))
		return
	}
	var payload any
	if len(req.Args) > 0 {
		payload = req.Args[0]
	}
	s.opts.Hub.Publish(req.Name, payload)
	writeJSON(w, http.StatusOK, map[string]any{"result": nil})
}
