package zap

import (
	"errors"
	"strings"
	"sync/atomic"
	"testing"
)

func TestNotificationConnectorSendsConnectedStatusAndCleansUp(t *testing.T) {
	fake := newFakeStdConn()
	channel := NewNotificationChannel()
	connector := &NotificationConnector{
		Channel:      channel,
		StdConn:      fake,
		ConnectionId: "conn-1",
		BufferSize:   4,
	}

	done := startNotificationConnector(t, connector)
	connected := decodeNotification(t, fake.nextMessage(t, testTimeout))
	if connected["type"] != string(NotificationTypeStatus) || connected["status"] != string(NotificationStatusConnected) {
		t.Fatalf("unexpected connected notification: %v", connected)
	}
	if connected["channel"] != nil || connected["payload"] != nil {
		t.Fatalf("connected status must omit channel/payload: %v", connected)
	}
	if count, _ := channelSnapshot(channel); count != 1 {
		t.Fatalf("channel has %d connections, want 1", count)
	}

	fake.Close()
	waitForDone(t, done, testTimeout)
	if count, channels := channelSnapshot(channel); count != 0 || len(channels) != 0 {
		t.Fatalf("cleanup left channel state: count=%d channels=%v", count, channels)
	}
	if got := channel.Notify("*all*", "after close", nil); got != 0 {
		t.Fatalf("Notify after close = %d, want 0", got)
	}
}

func TestNotificationConnectorSubscribeNotifyAndHeaders(t *testing.T) {
	fake := newFakeStdConn()
	channel := NewNotificationChannel()
	connector := &NotificationConnector{
		Channel:      channel,
		StdConn:      fake,
		ConnectionId: "conn-1",
		BufferSize:   8,
	}

	done := startNotificationConnector(t, connector)
	decodeNotification(t, fake.nextMessage(t, testTimeout))

	fake.push(t, `{"eventName":"__zap_subscribe","payload":{"channel":"  news  "}}`)
	waitForCondition(t, testTimeout, "subscription to news", func() bool {
		return channelHasSubscription(channel, "conn-1", "news")
	})

	if got := channel.Notify(" news ", map[string]interface{}{"text": "hello"}, map[string]interface{}{"priority": "high"}); got != 1 {
		t.Fatalf("Notify news = %d, want 1", got)
	}
	message := decodeNotification(t, fake.nextMessage(t, testTimeout))
	if message["type"] != string(NotificationTypeMessage) || message["channel"] != "news" || message["status"] != nil {
		t.Fatalf("unexpected message notification: %v", message)
	}
	payload, ok := message["payload"].(map[string]interface{})
	if !ok || payload["text"] != "hello" {
		t.Fatalf("unexpected message payload: %#v", message["payload"])
	}
	headers, ok := message["headers"].(map[string]interface{})
	if !ok || headers["priority"] != "high" {
		t.Fatalf("unexpected message headers: %#v", message["headers"])
	}

	if got := channel.Notify("news", "plain payload", nil); got != 1 {
		t.Fatalf("Notify news plain = %d, want 1", got)
	}
	plain := decodeNotification(t, fake.nextMessage(t, testTimeout))
	if plain["payload"] != "plain payload" {
		t.Fatalf("unexpected plain payload: %#v", plain["payload"])
	}
	plainHeaders, ok := plain["headers"].(map[string]interface{})
	if !ok || len(plainHeaders) != 0 {
		t.Fatalf("expected empty headers, got %#v", plain["headers"])
	}

	// Unsubscribe with a string payload removes the subscription.
	fake.push(t, `{"eventName":"__zap_unsubscribe","payload":"news"}`)
	waitForCondition(t, testTimeout, "unsubscribe from news", func() bool {
		return !channelHasSubscription(channel, "conn-1", "news")
	})
	if got := channel.Notify("news", "nobody", nil); got != 0 {
		t.Fatalf("Notify after unsubscribe = %d, want 0", got)
	}

	// Subscribe with a plain string payload as well.
	fake.push(t, `{"eventName":"__zap_subscribe","payload":"  alerts  "}`)
	waitForCondition(t, testTimeout, "subscription to alerts", func() bool {
		return channelHasSubscription(channel, "conn-1", "alerts")
	})
	if got := channel.Notify("alerts", "fire", nil); got != 1 {
		t.Fatalf("Notify alerts = %d, want 1", got)
	}
	alert := decodeNotification(t, fake.nextMessage(t, testTimeout))
	if alert["channel"] != "alerts" || alert["payload"] != "fire" {
		t.Fatalf("unexpected alerts notification: %v", alert)
	}

	fake.Close()
	waitForDone(t, done, testTimeout)
}

type chatCall struct {
	payload    interface{}
	headers    map[string]interface{}
	deliveries int
}

func TestNotificationConnectorNormalEventCallsNotifyFromRegister(t *testing.T) {
	fake := newFakeStdConn()
	channel := NewNotificationChannel()
	register := NewEventRegister()
	handled := make(chan chatCall, 4)

	register.OnEvent("chat", func(ctx *EventContext) {
		headers := ctx.EventData.Headers
		deliveries := channel.Notify(
			"chat_reply",
			map[string]interface{}{"echo": ctx.EventData.Payload},
			headers,
		)
		handled <- chatCall{
			payload:    ctx.EventData.Payload,
			headers:    headers,
			deliveries: deliveries,
		}
	})

	// Unbuffered writeChannel verifies that Notify/SendEvent inside a handler
	// does not deadlock while the writer goroutine is active.
	connector := &NotificationConnector{
		Channel:      channel,
		Register:     register,
		StdConn:      fake,
		ConnectionId: "conn-chat",
		BufferSize:   0,
	}

	done := startNotificationConnector(t, connector)
	decodeNotification(t, fake.nextMessage(t, testTimeout))

	fake.push(t, `{"eventName":"__zap_subscribe","payload":{"channel":"chat_reply"}}`)
	waitForCondition(t, testTimeout, "subscription to chat_reply", func() bool {
		return channelHasSubscription(channel, "conn-chat", "chat_reply")
	})

	fake.push(t, `{"eventName":"chat","payload":{"text":"hola"},"headers":{"trace":"abc"}}`)
	call := receiveWithin(t, handled, testTimeout, "chat handler")
	if call.deliveries != 1 {
		t.Fatalf("Notify inside chat handler delivered %d, want 1", call.deliveries)
	}
	requestPayload, ok := call.payload.(map[string]interface{})
	if !ok || requestPayload["text"] != "hola" {
		t.Fatalf("unexpected handler payload: %#v", call.payload)
	}
	if call.headers["trace"] != "abc" {
		t.Fatalf("unexpected handler headers: %#v", call.headers)
	}

	reply := decodeNotification(t, fake.nextMessage(t, testTimeout))
	if reply["type"] != string(NotificationTypeMessage) || reply["channel"] != "chat_reply" {
		t.Fatalf("unexpected chat_reply notification: %v", reply)
	}
	replyPayload, ok := reply["payload"].(map[string]interface{})
	if !ok {
		t.Fatalf("unexpected chat_reply payload: %#v", reply["payload"])
	}
	echo, ok := replyPayload["echo"].(map[string]interface{})
	if !ok || echo["text"] != "hola" {
		t.Fatalf("unexpected chat_reply echo: %#v", replyPayload)
	}
	replyHeaders, ok := reply["headers"].(map[string]interface{})
	if !ok || replyHeaders["trace"] != "abc" {
		t.Fatalf("unexpected chat_reply headers: %#v", reply["headers"])
	}

	// Missing or non-object headers are normalized to an empty object.
	fake.push(t, `{"eventName":"chat","payload":{"text":"raw"},"headers":"not-a-map"}`)
	call = receiveWithin(t, handled, testTimeout, "chat handler with invalid headers")
	if call.headers == nil || len(call.headers) != 0 {
		t.Fatalf("expected normalized empty headers, got %#v", call.headers)
	}
	rawReply := decodeNotification(t, fake.nextMessage(t, testTimeout))
	rawHeaders, ok := rawReply["headers"].(map[string]interface{})
	if !ok || len(rawHeaders) != 0 {
		t.Fatalf("expected empty notification headers, got %#v", rawReply["headers"])
	}

	fake.push(t, `{"eventName":"chat","payload":{"text":"missing"},"headers":null}`)
	call = receiveWithin(t, handled, testTimeout, "chat handler with null headers")
	if call.headers == nil || len(call.headers) != 0 {
		t.Fatalf("expected null headers normalized to empty map, got %#v", call.headers)
	}
	decodeNotification(t, fake.nextMessage(t, testTimeout))

	fake.Close()
	waitForDone(t, done, testTimeout)
}

func TestNotificationConnectorReservedEventsNeverReachRegister(t *testing.T) {
	fake := newFakeStdConn()
	channel := NewNotificationChannel()
	register := NewEventRegister()

	var subscribeCalls int32
	var unsubscribeCalls int32
	register.OnEvent(SubscribeEvent, func(ctx *EventContext) {
		atomic.AddInt32(&subscribeCalls, 1)
	})
	register.OnEvent(UnsubscribeEvent, func(ctx *EventContext) {
		atomic.AddInt32(&unsubscribeCalls, 1)
	})
	marker := make(chan struct{}, 1)
	register.OnEvent("marker", func(ctx *EventContext) {
		marker <- struct{}{}
	})

	connector := &NotificationConnector{
		Channel:      channel,
		Register:     register,
		StdConn:      fake,
		ConnectionId: "conn-reserved",
		BufferSize:   8,
	}

	done := startNotificationConnector(t, connector)
	decodeNotification(t, fake.nextMessage(t, testTimeout))

	fake.push(t, `{"eventName":"__zap_subscribe","payload":{"channel":"orders"}}`)
	fake.push(t, `{"eventName":"__zap_unsubscribe","payload":{"channel":"orders"}}`)
	fake.push(t, `{"eventName":"marker","payload":{}}`)
	receiveWithin(t, marker, testTimeout, "marker event")

	if got := atomic.LoadInt32(&subscribeCalls); got != 0 {
		t.Fatalf("user subscribe handler called %d times, want 0", got)
	}
	if got := atomic.LoadInt32(&unsubscribeCalls); got != 0 {
		t.Fatalf("user unsubscribe handler called %d times, want 0", got)
	}
	if count, channels := channelSnapshot(channel); count != 1 || len(channels) != 0 {
		t.Fatalf("unexpected channel state after subscribe/unsubscribe: count=%d channels=%v", count, channels)
	}

	fake.Close()
	waitForDone(t, done, testTimeout)
}

func TestNotificationConnectorNormalHandlerPanicEmitsStatusErrorAndStaysUsable(t *testing.T) {
	fake := newFakeStdConn()
	channel := NewNotificationChannel()
	register := NewEventRegister()
	userErrors := make(chan interface{}, 4)

	register.OnEvent("explode", func(ctx *EventContext) {
		panic("boom from explode")
	})
	register.OnEvent("error", func(ctx *EventContext) {
		userErrors <- ctx.EventData.Payload
	})
	register.OnEvent("ping", func(ctx *EventContext) {
		_ = ctx.Connection.SendEvent(&EventData{
			EventName: "pong",
			Payload:   map[string]interface{}{"ok": true},
			Headers:   map[string]interface{}{},
		})
	})

	connector := &NotificationConnector{
		Channel:      channel,
		Register:     register,
		StdConn:      fake,
		ConnectionId: "conn-panic",
		BufferSize:   0,
	}

	done := startNotificationConnector(t, connector)
	connected := decodeNotification(t, fake.nextMessage(t, testTimeout))
	if connected["status"] != string(NotificationStatusConnected) {
		t.Fatalf("unexpected connected status: %v", connected)
	}

	fake.push(t, `{"eventName":"explode","payload":{}}`)
	errorNotification := decodeNotification(t, fake.nextMessage(t, testTimeout))
	if errorNotification["type"] != string(NotificationTypeStatus) || errorNotification["status"] != string(NotificationStatusError) {
		t.Fatalf("unexpected error notification: %v", errorNotification)
	}
	if errorNotification["channel"] != nil {
		t.Fatalf("error status channel should be null: %v", errorNotification)
	}
	detail, ok := errorNotification["payload"].(string)
	if !ok {
		t.Fatalf("error payload should be a string, got %#v", errorNotification["payload"])
	}
	if !strings.Contains(detail, `An error occurred in the event "explode" `) || !strings.Contains(detail, "boom from explode") {
		t.Fatalf("unexpected error detail: %q", detail)
	}
	if !strings.Contains(detail, "goroutine") {
		t.Fatalf("error detail should include the panic stack, got %q", detail)
	}

	userDetail := receiveWithin(t, userErrors, testTimeout, "user error handler")
	if s, ok := userDetail.(string); !ok || s != detail {
		t.Fatalf("unexpected user error detail: %#v", userDetail)
	}

	fake.push(t, `{"eventName":"ping","payload":{}}`)
	pong := fake.nextMessage(t, testTimeout)
	if pong.EventName != "pong" {
		t.Fatalf("expected pong event, got %q (raw %s)", pong.EventName, pong.Raw)
	}
	pongPayload := decodeCustomEvent(t, pong)
	if pongPayload["ok"] != true {
		t.Fatalf("unexpected pong payload: %#v", pongPayload)
	}

	select {
	case <-done:
		t.Fatal("Start returned after handler panic; connection should stay usable")
	default:
	}

	fake.Close()
	waitForDone(t, done, testTimeout)
}

func TestNotificationConnectorConnectedPanicEmitsConnectedAndErrorThenStaysUsable(t *testing.T) {
	fake := newFakeStdConn()
	channel := NewNotificationChannel()
	register := NewEventRegister()
	userErrors := make(chan interface{}, 4)
	var connectedCalls int32

	register.OnEvent("connected", func(ctx *EventContext) {
		atomic.AddInt32(&connectedCalls, 1)
		panic("boom from connected")
	})
	register.OnEvent("error", func(ctx *EventContext) {
		userErrors <- ctx.EventData.Payload
		panic("boom from error handler")
	})
	register.OnEvent("chat", func(ctx *EventContext) {
		_ = ctx.Connection.SendEvent(&EventData{
			EventName: "ack",
			Payload:   map[string]interface{}{"ok": true},
			Headers:   map[string]interface{}{},
		})
	})

	connector := &NotificationConnector{
		Channel:      channel,
		Register:     register,
		StdConn:      fake,
		ConnectionId: "conn-connected-panic",
		BufferSize:   8,
	}

	done := startNotificationConnector(t, connector)
	connectedStatus := decodeNotification(t, fake.nextMessage(t, testTimeout))
	if connectedStatus["type"] != string(NotificationTypeStatus) || connectedStatus["status"] != string(NotificationStatusConnected) {
		t.Fatalf("expected initial connected status, got %v", connectedStatus)
	}
	errorStatus := decodeNotification(t, fake.nextMessage(t, testTimeout))
	if errorStatus["type"] != string(NotificationTypeStatus) || errorStatus["status"] != string(NotificationStatusError) {
		t.Fatalf("expected error status after connected panic, got %v", errorStatus)
	}
	detail, ok := errorStatus["payload"].(string)
	if !ok || !strings.Contains(detail, `"connected"`) || !strings.Contains(detail, "boom from connected") {
		t.Fatalf("unexpected connected panic detail: %#v", errorStatus["payload"])
	}
	userDetail := receiveWithin(t, userErrors, testTimeout, "user error handler")
	if s, ok := userDetail.(string); !ok || s != detail {
		t.Fatalf("unexpected user error detail: %#v", userDetail)
	}
	if got := atomic.LoadInt32(&connectedCalls); got != 1 {
		t.Fatalf("connected handler called %d times, want 1", got)
	}

	select {
	case <-done:
		t.Fatal("Start returned after connected panic; connection should stay usable")
	default:
	}
	if count, _ := channelSnapshot(channel); count != 1 {
		t.Fatalf("channel has %d connections after connected panic, want 1", count)
	}

	fake.push(t, `{"eventName":"chat","payload":{"text":"hola"}}`)
	ack := fake.nextMessage(t, testTimeout)
	if ack.EventName != "ack" {
		t.Fatalf("expected ack after connected panic, got %q (raw %s)", ack.EventName, ack.Raw)
	}

	fake.Close()
	waitForDone(t, done, testTimeout)
	assertNoBufferedMessage(t, fake)
}

func TestNotificationConnectorDisconnectedPanicIsLoggedOnlyAndCalledOnce(t *testing.T) {
	fake := newFakeStdConn()
	channel := NewNotificationChannel()
	register := NewEventRegister()
	var disconnectedCalls int32
	var errorCalls int32

	register.OnEvent("error", func(ctx *EventContext) {
		atomic.AddInt32(&errorCalls, 1)
	})
	register.OnEvent("disconnected", func(ctx *EventContext) {
		atomic.AddInt32(&disconnectedCalls, 1)
		panic("boom from disconnected")
	})

	connector := &NotificationConnector{
		Channel:      channel,
		Register:     register,
		StdConn:      fake,
		ConnectionId: "conn-disconnected-panic",
		BufferSize:   8,
	}

	done := startNotificationConnector(t, connector)
	decodeNotification(t, fake.nextMessage(t, testTimeout))

	fake.push(t, `{"eventName":"__zap_subscribe","payload":{"channel":"orders"}}`)
	waitForCondition(t, testTimeout, "subscription before close", func() bool {
		return channelHasSubscription(channel, "conn-disconnected-panic", "orders")
	})

	fake.Close()
	waitForDone(t, done, testTimeout)

	if got := atomic.LoadInt32(&disconnectedCalls); got != 1 {
		t.Fatalf("disconnected handler called %d times, want 1", got)
	}
	if got := atomic.LoadInt32(&errorCalls); got != 0 {
		t.Fatalf("error handler called %d times after disconnected panic, want 0", got)
	}
	if count, channels := channelSnapshot(channel); count != 0 || len(channels) != 0 {
		t.Fatalf("channel not cleaned after disconnect: count=%d channels=%v", count, channels)
	}
	if got := channel.Notify("orders", "x", nil); got != 0 {
		t.Fatalf("Notify orders after disconnect = %d, want 0", got)
	}
	// Only the initial connected notification was sent; no STATUS error frame.
	assertNoBufferedMessage(t, fake)
}

func TestNotificationConnectorDuplicateIdReplacementAndStaleCleanup(t *testing.T) {
	channel := NewNotificationChannel()

	fakeA := newFakeStdConn()
	registerA := NewEventRegister()
	var disconnectedA int32
	registerA.OnEvent("disconnected", func(ctx *EventContext) {
		atomic.AddInt32(&disconnectedA, 1)
	})
	connectorA := &NotificationConnector{
		Channel:      channel,
		Register:     registerA,
		StdConn:      fakeA,
		ConnectionId: "dup",
		BufferSize:   8,
	}
	doneA := startNotificationConnector(t, connectorA)
	decodeNotification(t, fakeA.nextMessage(t, testTimeout))

	fakeA.push(t, `{"eventName":"__zap_subscribe","payload":{"channel":"orders"}}`)
	waitForCondition(t, testTimeout, "A subscription to orders", func() bool {
		return channelHasSubscription(channel, "dup", "orders")
	})
	if got := channel.Notify("orders", "to A", nil); got != 1 {
		t.Fatalf("Notify orders to A = %d, want 1", got)
	}
	toA := decodeNotification(t, fakeA.nextMessage(t, testTimeout))
	if toA["payload"] != "to A" {
		t.Fatalf("unexpected message to A: %v", toA)
	}

	fakeB := newFakeStdConn()
	connectorB := &NotificationConnector{
		Channel:      channel,
		StdConn:      fakeB,
		ConnectionId: "dup",
		BufferSize:   8,
	}
	doneB := startNotificationConnector(t, connectorB)
	decodeNotification(t, fakeB.nextMessage(t, testTimeout))

	if count, channels := channelSnapshot(channel); count != 1 || len(channels) != 0 {
		t.Fatalf("replacement must clear old subscriptions: count=%d channels=%v", count, channels)
	}
	if got := channel.Notify("orders", "gone", nil); got != 0 {
		t.Fatalf("Notify orders after replacement = %d, want 0", got)
	}
	assertNoBufferedMessage(t, fakeA)
	assertNoBufferedMessage(t, fakeB)

	fakeB.push(t, `{"eventName":"__zap_subscribe","payload":{"channel":"orders"}}`)
	waitForCondition(t, testTimeout, "B subscription to orders", func() bool {
		return channelHasSubscription(channel, "dup", "orders")
	})
	if got := channel.Notify("orders", "to B", nil); got != 1 {
		t.Fatalf("Notify orders to B = %d, want 1", got)
	}
	toB := decodeNotification(t, fakeB.nextMessage(t, testTimeout))
	if toB["payload"] != "to B" {
		t.Fatalf("unexpected message to B: %v", toB)
	}
	assertNoBufferedMessage(t, fakeA)

	// Late cleanup of the replaced connection must not remove B or its
	// subscriptions.
	fakeA.Close()
	waitForDone(t, doneA, testTimeout)
	if got := atomic.LoadInt32(&disconnectedA); got != 1 {
		t.Fatalf("A disconnected handler called %d times, want 1", got)
	}
	if count, channels := channelSnapshot(channel); count != 1 || channels["orders"] != 1 {
		t.Fatalf("A cleanup affected B: count=%d channels=%v", count, channels)
	}
	if got := channel.Notify("orders", "still B", nil); got != 1 {
		t.Fatalf("Notify orders after A cleanup = %d, want 1", got)
	}
	afterCleanup := decodeNotification(t, fakeB.nextMessage(t, testTimeout))
	if afterCleanup["payload"] != "still B" {
		t.Fatalf("unexpected message to B after A cleanup: %v", afterCleanup)
	}
	assertNoBufferedMessage(t, fakeA)

	fakeB.Close()
	waitForDone(t, doneB, testTimeout)
	if count, channels := channelSnapshot(channel); count != 0 || len(channels) != 0 {
		t.Fatalf("channel not clean after B close: count=%d channels=%v", count, channels)
	}
}

func TestNotificationConnectorInvalidFramesAndHeaderNormalization(t *testing.T) {
	fake := newFakeStdConn()
	channel := NewNotificationChannel()
	register := NewEventRegister()
	handled := make(chan *EventData, 8)

	register.OnEvent("echo", func(ctx *EventContext) {
		handled <- &EventData{
			EventName: ctx.EventData.EventName,
			Payload:   ctx.EventData.Payload,
			Headers:   ctx.EventData.Headers,
		}
	})

	connector := &NotificationConnector{
		Channel:      channel,
		Register:     register,
		StdConn:      fake,
		ConnectionId: "conn-invalid",
		BufferSize:   8,
	}

	done := startNotificationConnector(t, connector)
	decodeNotification(t, fake.nextMessage(t, testTimeout))

	// Invalid frames are ignored without killing the connection.
	fake.push(t, `{not json`)
	fake.push(t, `{}`)
	fake.push(t, `{"eventName":123,"payload":{}}`)
	fake.push(t, `{"eventName":"","payload":{}}`)
	fake.push(t, `{"eventName":"   ","payload":{}}`)
	fake.push(t, `{"eventName":null,"payload":{}}`)

	fake.push(t, `{"eventName":"echo","payload":{"n":1}}`)
	event := receiveWithin(t, handled, testTimeout, "echo event with missing headers")
	if event.Headers == nil || len(event.Headers) != 0 {
		t.Fatalf("missing headers should normalize to empty map, got %#v", event.Headers)
	}
	payload, ok := event.Payload.(map[string]interface{})
	if !ok || payload["n"] != float64(1) {
		t.Fatalf("unexpected echo payload: %#v", event.Payload)
	}

	fake.push(t, `{"eventName":"echo","payload":"null-headers","headers":null}`)
	event = receiveWithin(t, handled, testTimeout, "echo event with null headers")
	if event.Headers == nil || len(event.Headers) != 0 {
		t.Fatalf("null headers should normalize to empty map, got %#v", event.Headers)
	}

	fake.push(t, `{"eventName":"echo","payload":"bad-headers","headers":"not-a-map"}`)
	event = receiveWithin(t, handled, testTimeout, "echo event with non-map headers")
	if event.Headers == nil || len(event.Headers) != 0 {
		t.Fatalf("non-map headers should normalize to empty map, got %#v", event.Headers)
	}

	fake.push(t, `{"eventName":"echo","payload":"good-headers","headers":{"trace":"abc"}}`)
	event = receiveWithin(t, handled, testTimeout, "echo event with headers")
	if event.Headers["trace"] != "abc" {
		t.Fatalf("unexpected headers: %#v", event.Headers)
	}

	// No unexpected status notifications should have been emitted.
	assertNoBufferedMessage(t, fake)

	fake.Close()
	waitForDone(t, done, testTimeout)
}

func TestNotificationConnectorWriteErrorTerminatesAndCleansUp(t *testing.T) {
	fake := newFakeStdConn()
	fake.setWriteErr(errors.New("write failed"))
	channel := NewNotificationChannel()
	connector := &NotificationConnector{
		Channel:      channel,
		StdConn:      fake,
		ConnectionId: "conn-write-error",
		BufferSize:   1,
	}

	done := startNotificationConnector(t, connector)
	waitForDone(t, done, testTimeout)
	if count, channels := channelSnapshot(channel); count != 0 || len(channels) != 0 {
		t.Fatalf("write failure cleanup left state: count=%d channels=%v", count, channels)
	}
}
