package zap

import (
	"encoding/json"
	"errors"
	"io"
	"sync"
	"testing"
	"time"
)

const testTimeout = 3 * time.Second

// fakeStdConn is an in-memory StdConn used by connector tests. ReadMessage
// blocks until a frame is pushed or the connection is closed; WriteMessage
// records outgoing frames on a buffered channel.
type fakeStdConn struct {
	incoming  chan []byte
	sent      chan []byte
	closed    chan struct{}
	closeOnce sync.Once

	mu         sync.Mutex
	writeErr   error
	closeCalls int
}

func newFakeStdConn() *fakeStdConn {
	return &fakeStdConn{
		incoming: make(chan []byte, 128),
		sent:     make(chan []byte, 512),
		closed:   make(chan struct{}),
	}
}

func (f *fakeStdConn) ReadMessage() (int, []byte, error) {
	select {
	case <-f.closed:
		return 0, nil, io.EOF
	default:
	}
	select {
	case data := <-f.incoming:
		return webSocketTextMessage, data, nil
	case <-f.closed:
		return 0, nil, io.EOF
	}
}

func (f *fakeStdConn) WriteMessage(messageType int, data []byte) error {
	f.mu.Lock()
	writeErr := f.writeErr
	f.mu.Unlock()
	if writeErr != nil {
		return writeErr
	}
	select {
	case <-f.closed:
		return errors.New("connection closed")
	default:
	}
	copied := append([]byte(nil), data...)
	select {
	case f.sent <- copied:
		return nil
	case <-f.closed:
		return errors.New("connection closed")
	}
}

func (f *fakeStdConn) Close() error {
	f.mu.Lock()
	f.closeCalls++
	f.mu.Unlock()
	f.closeOnce.Do(func() {
		close(f.closed)
	})
	return nil
}

func (f *fakeStdConn) setWriteErr(err error) {
	f.mu.Lock()
	f.writeErr = err
	f.mu.Unlock()
}

func (f *fakeStdConn) numCloseCalls() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.closeCalls
}

func (f *fakeStdConn) push(t *testing.T, raw string) {
	t.Helper()
	select {
	case f.incoming <- []byte(raw):
	case <-f.closed:
		t.Fatal("cannot push frame: connection is closed")
	}
}

type wireMessage struct {
	EventName string
	Payload   json.RawMessage
	Headers   map[string]interface{}
	Raw       []byte
}

func (f *fakeStdConn) nextMessage(t *testing.T, timeout time.Duration) wireMessage {
	t.Helper()
	select {
	case raw := <-f.sent:
		var envelope struct {
			EventName string                 `json:"eventName"`
			Payload   json.RawMessage        `json:"payload"`
			Headers   map[string]interface{} `json:"headers"`
		}
		if err := json.Unmarshal(raw, &envelope); err != nil {
			t.Fatalf("failed to decode outgoing message %s: %v", raw, err)
		}
		if envelope.Headers == nil {
			t.Fatalf("outgoing envelope headers must be an empty object, got %s", raw)
		}
		return wireMessage{
			EventName: envelope.EventName,
			Payload:   envelope.Payload,
			Headers:   envelope.Headers,
			Raw:       raw,
		}
	case <-time.After(timeout):
		t.Fatal("timed out waiting for outgoing message")
		return wireMessage{}
	}
}

func (f *fakeStdConn) expectNoMessage(t *testing.T, wait time.Duration) {
	t.Helper()
	select {
	case raw := <-f.sent:
		t.Fatalf("unexpected outgoing message: %s", raw)
	case <-time.After(wait):
	}
}

func receiveWithin[T any](t *testing.T, ch <-chan T, timeout time.Duration, description string) T {
	t.Helper()
	select {
	case value := <-ch:
		return value
	case <-time.After(timeout):
		t.Fatalf("timed out waiting for %s", description)
		var zero T
		return zero
	}
}

func assertNoBufferedMessage(t *testing.T, fake *fakeStdConn) {
	t.Helper()
	select {
	case raw := <-fake.sent:
		t.Fatalf("unexpected outgoing message: %s", raw)
	default:
	}
}

func decodeNotification(t *testing.T, message wireMessage) map[string]interface{} {
	t.Helper()
	if message.EventName != NotificationEventName {
		t.Fatalf("expected eventName %q, got %q (payload: %s)", NotificationEventName, message.EventName, message.Payload)
	}
	if len(message.Headers) != 0 {
		t.Fatalf("expected empty envelope headers, got %v", message.Headers)
	}
	var payload map[string]interface{}
	if err := json.Unmarshal(message.Payload, &payload); err != nil {
		t.Fatalf("failed to decode notification payload %s: %v", message.Payload, err)
	}
	for _, key := range []string{"type", "status", "channel", "payload", "headers"} {
		if _, ok := payload[key]; !ok {
			t.Fatalf("notification missing %q key: %s", key, message.Payload)
		}
	}
	if headers, ok := payload["headers"].(map[string]interface{}); !ok || headers == nil {
		t.Fatalf("notification headers must be an object, got %#v", payload["headers"])
	}
	return payload
}

func decodeCustomEvent(t *testing.T, message wireMessage) map[string]interface{} {
	t.Helper()
	var payload map[string]interface{}
	if len(message.Payload) > 0 && string(message.Payload) != "null" {
		if err := json.Unmarshal(message.Payload, &payload); err != nil {
			t.Fatalf("failed to decode payload %s: %v", message.Payload, err)
		}
	}
	return payload
}

// testNotificationConn is a minimal WebSocketConnection used by hub tests.
// SendEvent writes into sent, which tests drain synchronously.
type testNotificationConn struct {
	id   string
	conn *WebSocketConnection
	sent chan *EventData
}

func newTestNotificationConn(id string) *testNotificationConn {
	return newTestNotificationConnWithBuffer(id, 512)
}

func newTestNotificationConnWithBuffer(id string, bufferSize int) *testNotificationConn {
	sent := make(chan *EventData, bufferSize)
	conn := &WebSocketConnection{
		Id:           id,
		conn:         newFakeStdConn(),
		writeChannel: sent,
		done:         make(chan struct{}),
	}
	conn.setConnected(true)
	return &testNotificationConn{
		id:   id,
		conn: conn,
		sent: sent,
	}
}

func drainTestEvents(ch chan *EventData) []*EventData {
	var events []*EventData
	for {
		select {
		case event := <-ch:
			events = append(events, event)
		default:
			return events
		}
	}
}

func notificationMapFromEvent(t *testing.T, event *EventData) map[string]interface{} {
	t.Helper()
	if event == nil {
		t.Fatal("nil event")
	}
	if event.EventName != NotificationEventName {
		t.Fatalf("expected eventName %q, got %q", NotificationEventName, event.EventName)
	}
	if event.Headers == nil || len(event.Headers) != 0 {
		t.Fatalf("expected envelope headers to be an empty map, got %#v", event.Headers)
	}
	raw, err := json.Marshal(event)
	if err != nil {
		t.Fatalf("failed to marshal event: %v", err)
	}
	var decoded struct {
		EventName string                 `json:"eventName"`
		Payload   map[string]interface{} `json:"payload"`
		Headers   map[string]interface{} `json:"headers"`
	}
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatalf("failed to decode event %s: %v", raw, err)
	}
	if decoded.EventName != NotificationEventName {
		t.Fatalf("expected wire eventName %q, got %q", NotificationEventName, decoded.EventName)
	}
	if decoded.Headers == nil || len(decoded.Headers) != 0 {
		t.Fatalf("expected wire headers to be {}, got %s", raw)
	}
	for _, key := range []string{"type", "status", "channel", "payload", "headers"} {
		if _, ok := decoded.Payload[key]; !ok {
			t.Fatalf("notification missing %q key: %s", key, raw)
		}
	}
	if headers, ok := decoded.Payload["headers"].(map[string]interface{}); !ok || headers == nil {
		t.Fatalf("notification headers must be an object, got %#v", decoded.Payload["headers"])
	}
	return decoded.Payload
}

func waitForCondition(t *testing.T, timeout time.Duration, description string, condition func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for {
		if condition() {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", description)
		}
		time.Sleep(time.Millisecond)
	}
}

func startNotificationConnector(t *testing.T, connector *NotificationConnector) chan struct{} {
	t.Helper()
	done := make(chan struct{})
	go func() {
		defer close(done)
		connector.Start()
	}()
	return done
}

func waitForDone(t *testing.T, done <-chan struct{}, timeout time.Duration) {
	t.Helper()
	select {
	case <-done:
	case <-time.After(timeout):
		t.Fatal("timed out waiting for Start to return")
	}
}

func channelSnapshot(channel *NotificationChannel) (connections int, channels map[string]int) {
	channel.mu.RLock()
	defer channel.mu.RUnlock()
	channels = make(map[string]int, len(channel.channels))
	for name, ids := range channel.channels {
		channels[name] = len(ids)
	}
	return len(channel.connections), channels
}

func channelHasSubscription(channel *NotificationChannel, connectionId, channelName string) bool {
	channel.mu.RLock()
	defer channel.mu.RUnlock()
	ids, ok := channel.channels[channelName]
	if !ok {
		return false
	}
	_, ok = ids[connectionId]
	return ok
}
