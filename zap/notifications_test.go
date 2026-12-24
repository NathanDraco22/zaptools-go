package zap

import (
	"encoding/json"
	"fmt"
	"sync"
	"testing"
	"time"
)

func TestNotificationEventJSONWireFormat(t *testing.T) {
	statusRaw, err := json.Marshal(NotificationEvent{
		Type:   NotificationTypeStatus,
		Status: NotificationStatusConnected,
	})
	if err != nil {
		t.Fatalf("marshal status notification: %v", err)
	}
	var status map[string]interface{}
	if err := json.Unmarshal(statusRaw, &status); err != nil {
		t.Fatalf("unmarshal status notification: %v", err)
	}
	if status["type"] != "status" || status["status"] != "connected" {
		t.Fatalf("unexpected status notification: %s", statusRaw)
	}
	if value, ok := status["channel"]; !ok || value != nil {
		t.Fatalf("expected channel to be present and null, got %s", statusRaw)
	}
	if value, ok := status["payload"]; !ok || value != nil {
		t.Fatalf("expected payload to be present and null, got %s", statusRaw)
	}
	headers, ok := status["headers"].(map[string]interface{})
	if !ok || headers == nil || len(headers) != 0 {
		t.Fatalf("expected headers to be {}, got %s", statusRaw)
	}

	messageRaw, err := json.Marshal(NotificationEvent{
		Type:    NotificationTypeMessage,
		Channel: "news",
		Payload: map[string]interface{}{"title": "Hello"},
	})
	if err != nil {
		t.Fatalf("marshal message notification: %v", err)
	}
	var message map[string]interface{}
	if err := json.Unmarshal(messageRaw, &message); err != nil {
		t.Fatalf("unmarshal message notification: %v", err)
	}
	if message["type"] != "message" || message["channel"] != "news" {
		t.Fatalf("unexpected message notification: %s", messageRaw)
	}
	if value, ok := message["status"]; !ok || value != nil {
		t.Fatalf("expected status to be present and null, got %s", messageRaw)
	}
	messageHeaders, ok := message["headers"].(map[string]interface{})
	if !ok || messageHeaders == nil || len(messageHeaders) != 0 {
		t.Fatalf("expected headers to be {}, got %s", messageRaw)
	}

	withHeadersRaw, err := json.Marshal(NotificationEvent{
		Type:    NotificationTypeMessage,
		Channel: "news",
		Payload: "hello",
		Headers: map[string]interface{}{"priority": "high"},
	})
	if err != nil {
		t.Fatalf("marshal message with headers: %v", err)
	}
	var withHeaders map[string]interface{}
	if err := json.Unmarshal(withHeadersRaw, &withHeaders); err != nil {
		t.Fatalf("unmarshal message with headers: %v", err)
	}
	providedHeaders, ok := withHeaders["headers"].(map[string]interface{})
	if !ok || providedHeaders["priority"] != "high" {
		t.Fatalf("unexpected headers: %s", withHeadersRaw)
	}

	var decoded NotificationEvent
	if err := json.Unmarshal(withHeadersRaw, &decoded); err != nil {
		t.Fatalf("unmarshal notification into struct: %v", err)
	}
	if decoded.Type != NotificationTypeMessage || decoded.Channel != "news" || decoded.Status != "" {
		t.Fatalf("unexpected decoded notification: %#v", decoded)
	}
	if decoded.Headers == nil || decoded.Headers["priority"] != "high" {
		t.Fatalf("unexpected decoded headers: %#v", decoded.Headers)
	}
	var missingHeaders NotificationEvent
	if err := json.Unmarshal(messageRaw, &missingHeaders); err != nil {
		t.Fatalf("unmarshal notification without headers: %v", err)
	}
	if missingHeaders.Headers == nil || len(missingHeaders.Headers) != 0 {
		t.Fatalf("missing headers should normalize to empty map, got %#v", missingHeaders.Headers)
	}
}

func TestNormalizeChannel(t *testing.T) {
	cases := map[string]string{
		"":          AllChannel,
		"   ":       AllChannel,
		"\t\n ":     AllChannel,
		"*all*":     AllChannel,
		" *all* ":   AllChannel,
		" news ":    "news",
		"news":      "news",
		"  alerts ": "alerts",
	}
	for input, expected := range cases {
		if got := NormalizeChannel(input); got != expected {
			t.Errorf("NormalizeChannel(%q) = %q, want %q", input, got, expected)
		}
	}
}

func TestNotificationChannelDynamicChannelsAndNotify(t *testing.T) {
	channel := NewNotificationChannel()
	first := newTestNotificationConn("first")
	second := newTestNotificationConn("second")

	if got := channel.Notify("news", "nobody", nil); got != 0 {
		t.Fatalf("Notify unknown channel = %d, want 0", got)
	}
	if count, channels := channelSnapshot(channel); count != 0 || len(channels) != 0 {
		t.Fatalf("unknown channel must not register anything, got count=%d channels=%v", count, channels)
	}

	channel.Subscribe(first.conn, "  news  ")
	if !channelHasSubscription(channel, "first", "news") {
		t.Fatal("first should be subscribed to normalized channel news")
	}
	if got := channel.Notify(" news ", map[string]interface{}{"n": 1}, map[string]interface{}{"priority": "high"}); got != 1 {
		t.Fatalf("Notify news = %d, want 1", got)
	}
	events := drainTestEvents(first.sent)
	if len(events) != 1 {
		t.Fatalf("first received %d notifications, want 1", len(events))
	}
	if len(drainTestEvents(second.sent)) != 0 {
		t.Fatal("second should not receive news notification")
	}
	notification := notificationMapFromEvent(t, events[0])
	if notification["type"] != "message" || notification["channel"] != "news" {
		t.Fatalf("unexpected notification: %v", notification)
	}
	if notification["status"] != nil {
		t.Fatalf("message notification status should be nil, got %v", notification["status"])
	}
	payload, ok := notification["payload"].(map[string]interface{})
	if !ok || payload["n"] != float64(1) {
		t.Fatalf("unexpected payload: %#v", notification["payload"])
	}
	headers, ok := notification["headers"].(map[string]interface{})
	if !ok || headers["priority"] != "high" {
		t.Fatalf("unexpected notification headers: %#v", notification["headers"])
	}

	channel.Subscribe(second.conn, "news")
	if got := channel.Notify("news", "hello", nil); got != 2 {
		t.Fatalf("Notify news to two subscribers = %d, want 2", got)
	}
	firstEvents := drainTestEvents(first.sent)
	secondEvents := drainTestEvents(second.sent)
	if len(firstEvents) != 1 || len(secondEvents) != 1 {
		t.Fatalf("expected one notification each, got first=%d second=%d", len(firstEvents), len(secondEvents))
	}
	emptyHeaderNotification := notificationMapFromEvent(t, firstEvents[0])
	if headers, ok := emptyHeaderNotification["headers"].(map[string]interface{}); !ok || headers == nil || len(headers) != 0 {
		t.Fatalf("expected empty headers object, got %#v", emptyHeaderNotification["headers"])
	}

	// Empty, whitespace and "*all*" target every registered connection.
	for _, allChannel := range []string{"*all*", "", "   ", "\t"} {
		if got := channel.Notify(allChannel, "broadcast", nil); got != 2 {
			t.Fatalf("Notify(%q) = %d, want 2", allChannel, got)
		}
		for _, conn := range []*testNotificationConn{first, second} {
			event := drainTestEvents(conn.sent)
			if len(event) != 1 {
				t.Fatalf("connection %s received %d broadcasts, want 1", conn.id, len(event))
			}
			item := notificationMapFromEvent(t, event[0])
			if item["channel"] != AllChannel {
				t.Fatalf("broadcast channel = %v, want %q", item["channel"], AllChannel)
			}
		}
	}

	// A connection can subscribe to multiple channels.
	channel.Subscribe(first.conn, "alerts")
	if got := channel.Notify("alerts", "fire", nil); got != 1 {
		t.Fatalf("Notify alerts = %d, want 1", got)
	}
	if len(drainTestEvents(first.sent)) != 1 {
		t.Fatal("first should receive alerts notification")
	}
	if len(drainTestEvents(second.sent)) != 0 {
		t.Fatal("second should not receive alerts notification")
	}

	// Unsubscribe removes membership and deletes empty channels.
	channel.Unsubscribe(first.conn, " news ")
	if got := channel.Notify("news", "still", nil); got != 1 {
		t.Fatalf("Notify news after first unsubscribed = %d, want 1", got)
	}
	drainTestEvents(first.sent)
	drainTestEvents(second.sent)
	channel.Unsubscribe(second.conn, "news")
	if got := channel.Notify("news", "gone", nil); got != 0 {
		t.Fatalf("Notify emptied news = %d, want 0", got)
	}
	_, channels := channelSnapshot(channel)
	if _, exists := channels["news"]; exists {
		t.Fatalf("news channel should be deleted, got %v", channels)
	}

	channel.RemoveConnection(first.conn)
	if got := channel.Notify("alerts", "gone", nil); got != 0 {
		t.Fatalf("Notify alerts after removal = %d, want 0", got)
	}
	channel.RemoveConnection(second.conn)
	if got := channel.Notify("*all*", "gone", nil); got != 0 {
		t.Fatalf("Notify all after removal = %d, want 0", got)
	}
}

func TestNotificationChannelSubscribeAllNoOpAndAutoRegister(t *testing.T) {
	channel := NewNotificationChannel()
	conn := newTestNotificationConn("conn-1")

	for _, value := range []string{"*all*", " *all* ", "", "   "} {
		channel.Subscribe(conn.conn, value)
		channel.Unsubscribe(conn.conn, value)
	}
	if count, channels := channelSnapshot(channel); count != 0 || len(channels) != 0 {
		t.Fatalf("subscribing/unsubscribing all/empty must be a no-op, got count=%d channels=%v", count, channels)
	}

	channel.Subscribe(conn.conn, "orders")
	channel.Subscribe(conn.conn, "alerts")
	if count, channels := channelSnapshot(channel); count != 1 || channels["orders"] != 1 || channels["alerts"] != 1 {
		t.Fatalf("unexpected state after subscribe: count=%d channels=%v", count, channels)
	}

	// Unsubscribing from an unknown/empty channel keeps existing subscriptions.
	channel.Unsubscribe(conn.conn, "")
	channel.Unsubscribe(conn.conn, "unknown")
	if _, channels := channelSnapshot(channel); channels["orders"] != 1 || channels["alerts"] != 1 {
		t.Fatalf("unexpected state after no-op unsubscribes: %v", channels)
	}
}

func TestNotificationChannelReplacingConnectionClearsSubscriptionsAndIgnoresStale(t *testing.T) {
	channel := NewNotificationChannel()
	first := newTestNotificationConn("first")
	replacement := newTestNotificationConn("first")

	channel.Subscribe(first.conn, "news")
	channel.Subscribe(first.conn, "old-only")
	if count, channels := channelSnapshot(channel); count != 1 || channels["news"] != 1 || channels["old-only"] != 1 {
		t.Fatalf("unexpected state before replacement: count=%d channels=%v", count, channels)
	}

	channel.AddConnection(replacement.conn)
	if count, channels := channelSnapshot(channel); count != 1 || len(channels) != 0 {
		t.Fatalf("replacement must clear old subscriptions, got count=%d channels=%v", count, channels)
	}
	if got := channel.Notify("news", "gone", nil); got != 0 {
		t.Fatalf("Notify news after replacement = %d, want 0", got)
	}
	if len(drainTestEvents(first.sent)) != 0 || len(drainTestEvents(replacement.sent)) != 0 {
		t.Fatal("replacement must not inherit old subscriptions")
	}

	channel.Subscribe(replacement.conn, "news")
	channel.Subscribe(replacement.conn, "alerts")

	// Stale subscribe/unsubscribe and late removal are ignored.
	channel.Subscribe(first.conn, "stale")
	channel.Unsubscribe(first.conn, "news")
	channel.RemoveConnection(first.conn)
	if count, channels := channelSnapshot(channel); count != 1 || channels["news"] != 1 || channels["alerts"] != 1 {
		t.Fatalf("stale instance affected active state: count=%d channels=%v", count, channels)
	}
	if _, exists := channel.channels["stale"]; exists {
		t.Fatal("stale subscribe must be ignored")
	}
	if got := channel.Notify("news", "still", nil); got != 1 {
		t.Fatalf("Notify news after stale cleanup = %d, want 1", got)
	}
	if len(drainTestEvents(replacement.sent)) != 1 || len(drainTestEvents(first.sent)) != 0 {
		t.Fatal("notification must go to active replacement only")
	}

	// Re-adding the same instance preserves its subscriptions.
	channel.AddConnection(replacement.conn)
	if count, channels := channelSnapshot(channel); count != 1 || channels["news"] != 1 || channels["alerts"] != 1 {
		t.Fatalf("re-adding same instance cleared subscriptions: count=%d channels=%v", count, channels)
	}
	if got := channel.Notify("alerts", "still", nil); got != 1 {
		t.Fatalf("Notify alerts after re-add = %d, want 1", got)
	}
	drainTestEvents(replacement.sent)

	channel.RemoveConnection(replacement.conn)
	if count, channels := channelSnapshot(channel); count != 0 || len(channels) != 0 {
		t.Fatalf("removing active connection should clear everything, got count=%d channels=%v", count, channels)
	}
	if got := channel.Notify("*all*", "nobody", nil); got != 0 {
		t.Fatalf("Notify all after removal = %d, want 0", got)
	}
}

func TestNotificationChannelSendErrorsIsolated(t *testing.T) {
	channel := NewNotificationChannel()
	broken := newTestNotificationConn("broken")
	broken.conn.setConnected(false)
	working := newTestNotificationConn("working")

	channel.AddConnection(broken.conn)
	channel.AddConnection(working.conn)

	if got := channel.Notify("*all*", "hello", nil); got != 1 {
		t.Fatalf("Notify all with one broken connection = %d, want 1", got)
	}
	if len(drainTestEvents(working.sent)) != 1 {
		t.Fatal("working connection should receive notification")
	}
	if len(drainTestEvents(broken.sent)) != 0 {
		t.Fatal("broken connection should not receive notification")
	}

	channel.Subscribe(broken.conn, "news")
	channel.Subscribe(working.conn, "news")
	if got := channel.Notify("news", "world", nil); got != 1 {
		t.Fatalf("Notify news with one broken subscriber = %d, want 1", got)
	}
	if len(drainTestEvents(working.sent)) != 1 {
		t.Fatal("working subscriber should receive notification")
	}
}

func TestNotificationChannelInternalHandlers(t *testing.T) {
	channel := NewNotificationChannel()
	conn := newTestNotificationConn("conn-1")
	channel.AddConnection(conn.conn)

	channel.dispatchInternalEvent(&EventContext{
		EventData:  &EventData{EventName: "connected", Payload: map[string]interface{}{}, Headers: map[string]interface{}{}},
		Connection: conn.conn,
	})
	events := drainTestEvents(conn.sent)
	if len(events) != 1 {
		t.Fatalf("connected internal handler sent %d notifications, want 1", len(events))
	}
	connected := notificationMapFromEvent(t, events[0])
	if connected["type"] != "status" || connected["status"] != "connected" || connected["channel"] != nil || connected["payload"] != nil {
		t.Fatalf("unexpected connected status: %v", connected)
	}

	channel.dispatchInternalEvent(&EventContext{
		EventData:  &EventData{EventName: "error", Payload: map[string]interface{}{"message": "boom"}, Headers: map[string]interface{}{}},
		Connection: conn.conn,
	})
	events = drainTestEvents(conn.sent)
	if len(events) != 1 {
		t.Fatalf("error internal handler sent %d notifications, want 1", len(events))
	}
	errorNotification := notificationMapFromEvent(t, events[0])
	if errorNotification["type"] != "status" || errorNotification["status"] != "error" {
		t.Fatalf("unexpected error status: %v", errorNotification)
	}
	errorPayload, ok := errorNotification["payload"].(map[string]interface{})
	if !ok || errorPayload["message"] != "boom" {
		t.Fatalf("unexpected error payload: %#v", errorNotification["payload"])
	}

	// Subscribe/unsubscribe extract channels from map and string payloads.
	channel.dispatchInternalEvent(&EventContext{
		EventData:  &EventData{EventName: SubscribeEvent, Payload: map[string]interface{}{"channel": " news "}},
		Connection: conn.conn,
	})
	channel.dispatchInternalEvent(&EventContext{
		EventData:  &EventData{EventName: SubscribeEvent, Payload: "  sports  "},
		Connection: conn.conn,
	})
	if _, channels := channelSnapshot(channel); channels["news"] != 1 || channels["sports"] != 1 {
		t.Fatalf("unexpected channels after subscribe handlers: %v", channels)
	}
	channel.dispatchInternalEvent(&EventContext{
		EventData:  &EventData{EventName: UnsubscribeEvent, Payload: map[string]interface{}{"channel": " news "}},
		Connection: conn.conn,
	})
	channel.dispatchInternalEvent(&EventContext{
		EventData:  &EventData{EventName: UnsubscribeEvent, Payload: "sports"},
		Connection: conn.conn,
	})
	if _, channels := channelSnapshot(channel); len(channels) != 0 {
		t.Fatalf("unexpected channels after unsubscribe handlers: %v", channels)
	}

	// Invalid/all payloads are no-ops and must not auto-register a connection.
	unused := newTestNotificationConn("unused")
	for _, payload := range []interface{}{
		nil,
		"",
		"   ",
		"*all*",
		42,
		map[string]interface{}{"channel": nil},
		map[string]interface{}{"channel": 5},
		map[string]interface{}{"other": "x"},
		[]interface{}{"x"},
	} {
		channel.dispatchInternalEvent(&EventContext{
			EventData:  &EventData{EventName: SubscribeEvent, Payload: payload},
			Connection: unused.conn,
		})
		channel.dispatchInternalEvent(&EventContext{
			EventData:  &EventData{EventName: UnsubscribeEvent, Payload: payload},
			Connection: unused.conn,
		})
	}
	if count, channels := channelSnapshot(channel); count != 1 || len(channels) != 0 {
		t.Fatalf("invalid/all subscription payloads must be no-ops, got count=%d channels=%v", count, channels)
	}
}

func TestNotificationChannelInternalEventBookIsolation(t *testing.T) {
	channel := NewNotificationChannel()
	register := NewEventRegister()
	if channel.eventBook == register.eventBook {
		t.Fatal("channel event book must not be shared with an application register")
	}

	for _, name := range []string{"connected", "error", SubscribeEvent, UnsubscribeEvent} {
		if _, err := channel.eventBook.GetEvent(name); err != nil {
			t.Fatalf("channel event book missing internal handler %q: %v", name, err)
		}
	}
	for _, name := range []string{"connected", "error", SubscribeEvent, UnsubscribeEvent} {
		if _, err := register.eventBook.GetEvent(name); err == nil {
			t.Fatalf("application register must not contain internal handler %q", name)
		}
	}

	userCalls := 0
	register.OnEvent("connected", func(ctx *EventContext) {
		userCalls++
	})
	register.OnEvent(SubscribeEvent, func(ctx *EventContext) {
		userCalls++
	})

	conn := newTestNotificationConn("conn-1")
	channel.AddConnection(conn.conn)
	channel.dispatchInternalEvent(&EventContext{
		EventData:  &EventData{EventName: "connected"},
		Connection: conn.conn,
	})
	channel.dispatchInternalEvent(&EventContext{
		EventData:  &EventData{EventName: SubscribeEvent, Payload: map[string]interface{}{"channel": "news"}},
		Connection: conn.conn,
	})
	if userCalls != 0 {
		t.Fatalf("internal channel events invoked application register %d times", userCalls)
	}
}

func TestNotificationChannelConcurrentAccess(t *testing.T) {
	channel := NewNotificationChannel()
	shared := make([]*testNotificationConn, 4)
	for i := range shared {
		shared[i] = newTestNotificationConnWithBuffer(fmt.Sprintf("shared-%d", i), 65536)
		channel.AddConnection(shared[i].conn)
	}
	replaceA := newTestNotificationConnWithBuffer("replace", 65536)
	replaceB := newTestNotificationConnWithBuffer("replace", 65536)

	var wg sync.WaitGroup
	workers := 8
	iterations := 150
	for worker := 0; worker < workers; worker++ {
		wg.Add(1)
		go func(worker int) {
			defer wg.Done()
			for i := 0; i < iterations; i++ {
				conn := shared[(worker+i)%len(shared)]
				switch (worker + i) % 4 {
				case 0:
					channel.Subscribe(conn.conn, fmt.Sprintf("chan-%d", i%5))
					channel.Notify(fmt.Sprintf("chan-%d", i%5), i, nil)
				case 1:
					channel.Unsubscribe(conn.conn, fmt.Sprintf("chan-%d", i%5))
					channel.Notify("*all*", i, map[string]interface{}{"worker": worker})
				case 2:
					channel.AddConnection(replaceA.conn)
					channel.Subscribe(replaceA.conn, "replace")
					channel.Notify("replace", i, nil)
				case 3:
					channel.RemoveConnection(replaceB.conn)
					channel.Notify("", i, nil)
				}
			}
		}(worker)
	}
	wg.Add(1)
	go func() {
		defer wg.Done()
		for i := 0; i < iterations; i++ {
			channel.AddConnection(replaceB.conn)
			channel.Subscribe(replaceB.conn, "replace")
			channel.RemoveConnection(replaceA.conn)
			channel.Subscribe(replaceA.conn, "replace")
			channel.Unsubscribe(replaceB.conn, "replace")
			time.Sleep(100 * time.Microsecond)
		}
	}()

	done := make(chan struct{})
	go func() {
		wg.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("concurrent channel operations deadlocked")
	}
}
