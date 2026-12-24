package zap

import (
	"sync"
	"testing"
)

func TestEventBookGetEventReturnsEventCopySafely(t *testing.T) {
	var book EventBook
	firstCallback := func(ctx *EventContext) {}
	secondCallback := func(ctx *EventContext) {}

	book.SaveEvent(Event{Name: "chat", callback: firstCallback})
	event, err := book.GetEvent("chat")
	if err != nil {
		t.Fatalf("GetEvent(chat) returned error: %v", err)
	}
	if event.Name != "chat" || event.callback == nil {
		t.Fatalf("unexpected event: %#v", event)
	}

	book.SaveEvent(Event{Name: "chat", callback: secondCallback})
	event, err = book.GetEvent("chat")
	if err != nil {
		t.Fatalf("GetEvent(chat) after replacement returned error: %v", err)
	}
	if event.Name != "chat" || event.callback == nil {
		t.Fatalf("unexpected replaced event: %#v", event)
	}

	if _, err := book.GetEvent("missing"); err == nil {
		t.Fatal("GetEvent(missing) should return an error")
	}
}

func TestEventBookConcurrentSaveAndGet(t *testing.T) {
	var book EventBook
	callback := func(ctx *EventContext) {}
	const workers = 8
	const iterations = 300

	var wg sync.WaitGroup
	for worker := 0; worker < workers; worker++ {
		wg.Add(1)
		go func(worker int) {
			defer wg.Done()
			for i := 0; i < iterations; i++ {
				book.SaveEvent(Event{Name: "chat", callback: callback})
				event, err := book.GetEvent("chat")
				if err != nil {
					t.Errorf("GetEvent(chat) returned error: %v", err)
					return
				}
				if event.Name != "chat" || event.callback == nil {
					t.Errorf("unexpected event: %#v", event)
					return
				}
			}
		}(worker)
	}
	wg.Wait()
}

func TestWebSocketConnectionCloseIsIdempotent(t *testing.T) {
	fake := newFakeStdConn()
	conn := &WebSocketConnection{
		Id:           "conn-1",
		conn:         fake,
		writeChannel: make(chan *EventData, 4),
		done:         make(chan struct{}),
	}
	conn.setConnected(true)

	if err := conn.Close(); err != nil {
		t.Fatalf("first Close returned error: %v", err)
	}
	if err := conn.Close(); err != nil {
		t.Fatalf("second Close returned error: %v", err)
	}
	if calls := fake.numCloseCalls(); calls != 1 {
		t.Fatalf("underlying Close called %d times, want 1", calls)
	}
	if conn.GetIsConnected() {
		t.Fatal("connection should not be marked connected after Close")
	}
	if err := conn.SendEvent(&EventData{EventName: "hello"}); err == nil {
		t.Fatal("SendEvent after Close should fail")
	}
}

func TestWebSocketConnectionSendEventUninitialized(t *testing.T) {
	conn := &WebSocketConnection{Id: "conn-1", done: make(chan struct{})}
	conn.setConnected(true)
	if err := conn.SendEvent(&EventData{EventName: "hello"}); err == nil {
		t.Fatal("SendEvent on uninitialized connection should return an error")
	}
}
