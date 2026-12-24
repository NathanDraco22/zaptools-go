package zap

import (
	"encoding/json"
	"log"
	"strings"
)

const webSocketTextMessage = 1

// NotificationConnector connects a StdConn to a NotificationChannel.
//
// Start blocks while reading frames from the connection, mirroring
// ZapConnector.Start. When Register is provided, normal application events and
// lifecycle events (connected/disconnected/error) are also dispatched to it;
// reserved subscription events are never exposed to Register.
type NotificationConnector struct {
	Channel      *NotificationChannel
	Register     *EventRegister
	StdConn      StdConn
	ConnectionId string
	BufferSize   int
}

// Start registers the connection with the channel, sends the initial
// connected status notification, dispatches the optional user connected
// handler, and blocks reading incoming frames until the socket is closed or
// fails. Cleanup and the user disconnected handler run once before Start
// returns.
func (t *NotificationConnector) Start() {
	if t.Channel == nil {
		log.Println("zap: NotificationConnector requires a non-nil Channel")
		return
	}
	if t.StdConn == nil {
		log.Println("zap: NotificationConnector requires a non-nil StdConn")
		return
	}

	connId := t.ConnectionId
	if connId == "" {
		connId = GenerateID()
	}
	conn := &WebSocketConnection{
		Id:   connId,
		conn: t.StdConn,
		done: make(chan struct{}),
	}
	writeChannel := make(chan *EventData, t.BufferSize)
	conn.writeChannel = writeChannel

	writerDone := make(chan struct{})
	go t.writeLoop(conn, writeChannel, writerDone)

	conn.setConnected(true)
	t.Channel.AddConnection(conn)

	defer func() {
		t.Channel.RemoveConnection(conn)
		conn.setConnected(false)
		_ = conn.Close()
		<-writerDone
		t.dispatchUserDisconnected(conn)
	}()

	t.Channel.dispatchInternalEvent(&EventContext{
		EventData: &EventData{
			EventName: "connected",
			Payload:   map[string]interface{}{},
			Headers:   map[string]interface{}{},
		},
		Connection: conn,
	})
	t.dispatchUserConnected(conn)

	for {
		_, data, err := t.StdConn.ReadMessage()
		if err != nil {
			return
		}
		eventData, ok := parseIncomingEventData(data)
		if !ok {
			continue
		}
		ctx := &EventContext{
			EventData:  eventData,
			Connection: conn,
		}
		if eventData.EventName == SubscribeEvent || eventData.EventName == UnsubscribeEvent {
			// Subscription events belong exclusively to the channel's internal
			// event book and are never exposed to the application Register.
			t.Channel.dispatchInternalEvent(ctx)
			continue
		}
		t.Channel.dispatchInternalEvent(ctx)
		t.dispatchUserEvent(ctx)
	}
}

func (t *NotificationConnector) writeLoop(conn *WebSocketConnection, writeChannel <-chan *EventData, writerDone chan<- struct{}) {
	defer close(writerDone)
	defer func() {
		if recovered := recover(); recovered != nil {
			log.Printf("zap: panic in notification writer for connection %s: %v", conn.Id, recovered)
			conn.setConnected(false)
			_ = conn.Close()
		}
	}()

	for {
		select {
		case <-conn.done:
			return
		default:
		}
		select {
		case <-conn.done:
			return
		case eventData := <-writeChannel:
			if eventData == nil {
				continue
			}
			messageData, err := json.Marshal(eventData)
			if err != nil {
				log.Printf("zap: error marshaling event %q for connection %s: %v", eventData.EventName, conn.Id, err)
				continue
			}
			if err := t.StdConn.WriteMessage(webSocketTextMessage, messageData); err != nil {
				log.Printf("zap: error writing to connection %s: %v", conn.Id, err)
				conn.setConnected(false)
				_ = conn.Close()
				return
			}
		}
	}
}

func parseIncomingEventData(data []byte) (*EventData, bool) {
	var raw struct {
		EventName json.RawMessage `json:"eventName"`
		Payload   json.RawMessage `json:"payload"`
		Headers   json.RawMessage `json:"headers"`
	}
	if err := json.Unmarshal(data, &raw); err != nil {
		log.Printf("zap: failed to decode event data: %v", err)
		return nil, false
	}
	if len(raw.EventName) == 0 {
		log.Println("zap: invalid event: eventName is missing")
		return nil, false
	}
	var eventName string
	if err := json.Unmarshal(raw.EventName, &eventName); err != nil {
		log.Println("zap: invalid event: eventName must be a string")
		return nil, false
	}
	if strings.TrimSpace(eventName) == "" {
		log.Println("zap: invalid event: eventName is empty")
		return nil, false
	}

	var payload interface{}
	if len(raw.Payload) > 0 {
		if err := json.Unmarshal(raw.Payload, &payload); err != nil {
			log.Printf("zap: failed to decode event payload: %v", err)
			return nil, false
		}
	}

	headers := map[string]interface{}{}
	if len(raw.Headers) > 0 {
		var parsed map[string]interface{}
		if err := json.Unmarshal(raw.Headers, &parsed); err == nil && parsed != nil {
			headers = parsed
		}
	}

	return &EventData{
		EventName: eventName,
		Payload:   payload,
		Headers:   headers,
	}, true
}

func (t *NotificationConnector) lookupUserEvent(name string) (Event, bool) {
	if t.Register == nil || t.Register.eventBook == nil {
		return Event{}, false
	}
	event, err := t.Register.eventBook.GetEvent(name)
	if err != nil {
		return Event{}, false
	}
	return event, true
}

func (t *NotificationConnector) dispatchUserConnected(conn *WebSocketConnection) {
	event, ok := t.lookupUserEvent("connected")
	if !ok {
		return
	}
	ctx := &EventContext{
		EventData: &EventData{
			EventName: "connected",
			Payload:   map[string]interface{}{},
			Headers:   map[string]interface{}{},
		},
		Connection: conn,
	}
	if recovered, stack := invokeEventCallback(event.callback, ctx); recovered != nil {
		log.Printf("zap: panic in user event handler %q: %v\n%s", "connected", recovered, stack)
		t.notifyHandlerPanic(conn, formatEventErrorDetail("connected", recovered, stack))
	}
}

func (t *NotificationConnector) dispatchUserEvent(ctx *EventContext) {
	if ctx == nil || ctx.EventData == nil {
		return
	}
	event, ok := t.lookupUserEvent(ctx.EventData.EventName)
	if !ok {
		return
	}
	if recovered, stack := invokeEventCallback(event.callback, ctx); recovered != nil {
		eventName := ctx.EventData.EventName
		log.Printf("zap: panic in user event handler %q: %v\n%s", eventName, recovered, stack)
		t.notifyHandlerPanic(ctx.Connection, formatEventErrorDetail(eventName, recovered, stack))
	}
}

func (t *NotificationConnector) notifyHandlerPanic(conn *WebSocketConnection, detail string) {
	t.Channel.dispatchInternalEvent(&EventContext{
		EventData: &EventData{
			EventName: "error",
			Payload:   detail,
			Headers:   map[string]interface{}{},
		},
		Connection: conn,
	})
	event, ok := t.lookupUserEvent("error")
	if !ok {
		return
	}
	ctx := &EventContext{
		EventData: &EventData{
			EventName: "error",
			Payload:   detail,
			Headers:   map[string]interface{}{},
		},
		Connection: conn,
	}
	if recovered, stack := invokeEventCallback(event.callback, ctx); recovered != nil {
		log.Printf("zap: panic in user error handler: %v\n%s", recovered, stack)
	}
}

func (t *NotificationConnector) dispatchUserDisconnected(conn *WebSocketConnection) {
	event, ok := t.lookupUserEvent("disconnected")
	if !ok {
		return
	}
	ctx := &EventContext{
		EventData: &EventData{
			EventName: "disconnected",
			Payload:   map[string]interface{}{},
			Headers:   map[string]interface{}{},
		},
		Connection: conn,
	}
	if recovered, stack := invokeEventCallback(event.callback, ctx); recovered != nil {
		// Disconnected handler failures are only logged (no STATUS error
		// notification), matching the Python implementation.
		log.Printf("zap: panic in user disconnected handler: %v\n%s", recovered, stack)
	}
}
