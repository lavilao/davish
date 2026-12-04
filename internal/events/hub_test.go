package events

import "testing"

func TestHubDeliversToEverySubscriber(t *testing.T) {
	h := NewHub()
	a, stopA := h.Subscribe()
	defer stopA()
	b, stopB := h.Subscribe()
	defer stopB()

	h.Publish(ConnStatus, "payload")

	for name, ch := range map[string]<-chan Event{"a": a, "b": b} {
		select {
		case ev := <-ch:
			if ev.Name != ConnStatus || ev.Payload != "payload" {
				t.Fatalf("%s got %+v", name, ev)
			}
		default:
			t.Fatalf("%s got nothing", name)
		}
	}
}

func TestHubStopsAfterCancel(t *testing.T) {
	h := NewHub()
	ch, stop := h.Subscribe()
	stop()
	stop() // safe twice, as the SSE handler calls it in a defer

	if _, ok := <-ch; ok {
		t.Fatal("channel still open after cancel")
	}
	// A publish with no subscriber must not panic or block.
	h.Publish(TermData, nil)
}

func TestHubDropsForASubscriberThatStopsReading(_ *testing.T) {
	h := NewHub()
	_, stop := h.Subscribe()
	defer stop()

	// One more than the buffer: the last one is dropped, not waited for.
	for i := 0; i <= buffer; i++ {
		h.Publish(SysmonTick, i)
	}
}
