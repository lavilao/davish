package events

import "sync"

// Event is one emission as the browser receives it: the name from the
// constants above and the payload the Wails runtime would have carried.
type Event struct {
	Name    string `json:"name"`
	Payload any    `json:"payload"`
}

// Hub carries events to the browser tabs of browser mode (`davish serve`),
// where there is no Wails runtime to deliver them. The app publishes every
// event it emits; internal/web turns them into one SSE stream per tab.
//
// A subscriber that cannot keep up loses the events it did not read rather
// than holding the emitter: a terminal's next write, the monitor's next tick
// and whatever the app re-reads on reconnecting cover what was missed.
type Hub struct {
	mu     sync.Mutex
	subs   map[int]chan Event
	nextID int
}

// buffer is how far behind a subscriber may fall before events are dropped.
const buffer = 256

// NewHub returns a hub with no subscribers.
func NewHub() *Hub { return &Hub{subs: map[int]chan Event{}} }

// Subscribe returns the events published from now on, and the function that
// stops them. The channel is closed by the stop function, which is safe to
// call more than once.
func (h *Hub) Subscribe() (<-chan Event, func()) {
	h.mu.Lock()
	id := h.nextID
	h.nextID++
	ch := make(chan Event, buffer)
	h.subs[id] = ch
	h.mu.Unlock()

	var once sync.Once
	return ch, func() {
		once.Do(func() {
			h.mu.Lock()
			// Closing under the lock keeps Publish from sending to a
			// channel that is gone, and a deleted subscriber is never
			// reached again.
			delete(h.subs, id)
			close(ch)
			h.mu.Unlock()
		})
	}
}

// Publish sends one event to every subscriber. It never blocks: a
// subscriber whose buffer is full is skipped for this event.
func (h *Hub) Publish(name string, payload any) {
	ev := Event{Name: name, Payload: payload}
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, ch := range h.subs {
		select {
		case ch <- ev:
		default:
		}
	}
}
