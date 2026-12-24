package zap

import (
	"encoding/json"
	"log"
	"strings"
	"sync"
)

// Reserved notification protocol names. They match the Python and Dart
// notification protocol implementations.
const (
	AllChannel            = "*all*"
	NotificationEventName = "__zap_notification"
	SubscribeEvent        = "__zap_subscribe"
	UnsubscribeEvent      = "__zap_unsubscribe"
)

// NotificationType identifies the kind of notification message.
type NotificationType string

const (
	NotificationTypeStatus  NotificationType = "status"
	NotificationTypeMessage NotificationType = "message"
)

// NotificationStatus identifies a status notification.
type NotificationStatus string

const (
	NotificationStatusConnected    NotificationStatus = "connected"
	NotificationStatusDisconnected NotificationStatus = "disconnected"
	NotificationStatusError        NotificationStatus = "error"
)

// NotificationEvent is the payload carried by the reserved
// NotificationEventName event.
type NotificationEvent struct {
	Type    NotificationType       `json:"type"`
	Status  NotificationStatus     `json:"status"`
	Channel string                 `json:"channel"`
	Payload interface{}            `json:"payload"`
	Headers map[string]interface{} `json:"headers"`
}

// MarshalJSON keeps the wire format compatible with the Python/Dart clients:
// all five fields are present, absent status/channel values are encoded as
// null and a nil headers map is encoded as an empty object.
func (n NotificationEvent) MarshalJSON() ([]byte, error) {
	var status *NotificationStatus
	if n.Status != "" {
		value := n.Status
		status = &value
	}
	var channel *string
	if n.Channel != "" {
		value := n.Channel
		channel = &value
	}
	headers := n.Headers
	if headers == nil {
		headers = map[string]interface{}{}
	}
	wire := struct {
		Type    NotificationType       `json:"type"`
		Status  *NotificationStatus    `json:"status"`
		Channel *string                `json:"channel"`
		Payload interface{}            `json:"payload"`
		Headers map[string]interface{} `json:"headers"`
	}{
		Type:    n.Type,
		Status:  status,
		Channel: channel,
		Payload: n.Payload,
		Headers: headers,
	}
	return json.Marshal(wire)
}

// UnmarshalJSON decodes a notification and normalizes missing or non-object
// headers to an empty map.
func (n *NotificationEvent) UnmarshalJSON(data []byte) error {
	var wire struct {
		Type    NotificationType   `json:"type"`
		Status  NotificationStatus `json:"status"`
		Channel string             `json:"channel"`
		Payload interface{}        `json:"payload"`
		Headers json.RawMessage    `json:"headers"`
	}
	if err := json.Unmarshal(data, &wire); err != nil {
		return err
	}
	headers := map[string]interface{}{}
	if len(wire.Headers) > 0 && string(wire.Headers) != "null" {
		var parsed map[string]interface{}
		if err := json.Unmarshal(wire.Headers, &parsed); err == nil && parsed != nil {
			headers = parsed
		}
	}
	n.Type = wire.Type
	n.Status = wire.Status
	n.Channel = wire.Channel
	n.Payload = wire.Payload
	n.Headers = headers
	return nil
}

// NormalizeChannel trims whitespace from channel and maps empty values to
// AllChannel.
func NormalizeChannel(channel string) string {
	normalized := strings.TrimSpace(channel)
	if normalized == "" {
		return AllChannel
	}
	return normalized
}

func newNotificationEnvelope(notification NotificationEvent) *EventData {
	return &EventData{
		EventName: NotificationEventName,
		Payload:   notification,
		Headers:   map[string]interface{}{},
	}
}

func copyHeaders(headers map[string]interface{}) map[string]interface{} {
	copied := make(map[string]interface{}, len(headers))
	for key, value := range headers {
		copied[key] = value
	}
	return copied
}

func extractChannel(payload interface{}) string {
	switch value := payload.(type) {
	case string:
		return NormalizeChannel(value)
	case map[string]interface{}:
		rawChannel, ok := value["channel"]
		if !ok {
			return AllChannel
		}
		channel, ok := rawChannel.(string)
		if !ok {
			return AllChannel
		}
		return NormalizeChannel(channel)
	case map[string]string:
		channel, ok := value["channel"]
		if !ok {
			return AllChannel
		}
		return NormalizeChannel(channel)
	default:
		return AllChannel
	}
}

// NotificationChannel is the server-side notification hub.
//
// Connections receive "*all*" notifications once registered and concrete
// channels are created dynamically when a connection subscribes to them.
type NotificationChannel struct {
	mu          sync.RWMutex
	connections map[string]*WebSocketConnection
	channels    map[string]map[string]struct{}
	eventBook   *EventBook
}

// NewNotificationChannel creates a notification hub with its own internal
// event book, isolated from any application EventRegister.
func NewNotificationChannel() *NotificationChannel {
	channel := &NotificationChannel{
		connections: make(map[string]*WebSocketConnection),
		channels:    make(map[string]map[string]struct{}),
		eventBook: &EventBook{
			events: make(map[string]Event),
		},
	}

	channel.eventBook.SaveEvent(Event{
		Name: "connected",
		callback: func(ctx *EventContext) {
			if ctx == nil || ctx.Connection == nil {
				return
			}
			channel.sendStatus(ctx.Connection, NotificationStatusConnected, nil)
		},
	})
	channel.eventBook.SaveEvent(Event{
		Name: "error",
		callback: func(ctx *EventContext) {
			if ctx == nil || ctx.Connection == nil {
				return
			}
			var payload interface{}
			if ctx.EventData != nil {
				payload = ctx.EventData.Payload
			}
			channel.sendStatus(ctx.Connection, NotificationStatusError, payload)
		},
	})
	channel.eventBook.SaveEvent(Event{
		Name: SubscribeEvent,
		callback: func(ctx *EventContext) {
			if ctx == nil || ctx.Connection == nil || ctx.EventData == nil {
				return
			}
			channel.Subscribe(ctx.Connection, extractChannel(ctx.EventData.Payload))
		},
	})
	channel.eventBook.SaveEvent(Event{
		Name: UnsubscribeEvent,
		callback: func(ctx *EventContext) {
			if ctx == nil || ctx.Connection == nil || ctx.EventData == nil {
				return
			}
			channel.Unsubscribe(ctx.Connection, extractChannel(ctx.EventData.Payload))
		},
	})
	return channel
}

func (t *NotificationChannel) sendStatus(conn *WebSocketConnection, status NotificationStatus, payload interface{}) {
	if conn == nil {
		return
	}
	notification := NotificationEvent{
		Type:    NotificationTypeStatus,
		Status:  status,
		Payload: payload,
		Headers: map[string]interface{}{},
	}
	if err := conn.SendEvent(newNotificationEnvelope(notification)); err != nil {
		log.Printf("zap: error sending notification to connection %s: %v", conn.Id, err)
	}
}

func (t *NotificationChannel) clearSubscriptionsLocked(connectionId string) {
	for name, connectionIds := range t.channels {
		delete(connectionIds, connectionId)
		if len(connectionIds) == 0 {
			delete(t.channels, name)
		}
	}
}

// AddConnection registers conn. Replacing a different instance with the same
// id discards the previous subscriptions; re-adding the same instance keeps
// them.
func (t *NotificationChannel) AddConnection(conn *WebSocketConnection) {
	if t == nil || conn == nil {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.connections == nil {
		t.connections = make(map[string]*WebSocketConnection)
	}
	if t.channels == nil {
		t.channels = make(map[string]map[string]struct{})
	}
	if existing, ok := t.connections[conn.Id]; ok && existing != conn {
		t.clearSubscriptionsLocked(conn.Id)
	}
	t.connections[conn.Id] = conn
}

// RemoveConnection removes conn only if it is still the active instance for
// its id, cleaning up its subscriptions in that case.
func (t *NotificationChannel) RemoveConnection(conn *WebSocketConnection) {
	if t == nil || conn == nil {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if registered, ok := t.connections[conn.Id]; !ok || registered != conn {
		return
	}
	delete(t.connections, conn.Id)
	t.clearSubscriptionsLocked(conn.Id)
}

// Subscribe adds conn to channel, auto-registering it if its id is unknown.
// Subscribing to "*all*" is a no-op and stale instances cannot replace the
// active connection.
func (t *NotificationChannel) Subscribe(conn *WebSocketConnection, channel string) {
	if t == nil || conn == nil {
		return
	}
	normalized := NormalizeChannel(channel)
	if normalized == AllChannel {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.connections == nil {
		t.connections = make(map[string]*WebSocketConnection)
	}
	if t.channels == nil {
		t.channels = make(map[string]map[string]struct{})
	}
	if registered, ok := t.connections[conn.Id]; ok {
		if registered != conn {
			return
		}
	} else {
		t.connections[conn.Id] = conn
	}
	connectionIds := t.channels[normalized]
	if connectionIds == nil {
		connectionIds = make(map[string]struct{})
		t.channels[normalized] = connectionIds
	}
	connectionIds[conn.Id] = struct{}{}
}

// Unsubscribe removes conn from channel, deleting the channel when it becomes
// empty. Unknown connections, stale instances and "*all*" are ignored.
func (t *NotificationChannel) Unsubscribe(conn *WebSocketConnection, channel string) {
	if t == nil || conn == nil {
		return
	}
	normalized := NormalizeChannel(channel)
	if normalized == AllChannel {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	registered, ok := t.connections[conn.Id]
	if !ok || registered != conn {
		return
	}
	connectionIds, ok := t.channels[normalized]
	if !ok {
		return
	}
	delete(connectionIds, conn.Id)
	if len(connectionIds) == 0 {
		delete(t.channels, normalized)
	}
}

// Notify sends a message notification to channel and returns the number of
// successful deliveries. "*all*" (and empty/whitespace channels) targets every
// registered connection; unknown channels return 0 without being created.
func (t *NotificationChannel) Notify(channel string, payload interface{}, headers map[string]interface{}) int {
	if t == nil {
		return 0
	}
	normalized := NormalizeChannel(channel)

	t.mu.RLock()
	var targets []*WebSocketConnection
	if normalized == AllChannel {
		targets = make([]*WebSocketConnection, 0, len(t.connections))
		for _, conn := range t.connections {
			if conn != nil {
				targets = append(targets, conn)
			}
		}
	} else if connectionIds := t.channels[normalized]; len(connectionIds) > 0 {
		targets = make([]*WebSocketConnection, 0, len(connectionIds))
		for connectionId := range connectionIds {
			if conn := t.connections[connectionId]; conn != nil {
				targets = append(targets, conn)
			}
		}
	}
	t.mu.RUnlock()

	if len(targets) == 0 {
		return 0
	}

	notification := NotificationEvent{
		Type:    NotificationTypeMessage,
		Channel: normalized,
		Payload: payload,
		Headers: copyHeaders(headers),
	}
	delivered := 0
	for _, conn := range targets {
		envelope := &EventData{
			EventName: NotificationEventName,
			Payload:   notification,
			Headers:   map[string]interface{}{},
		}
		if err := conn.SendEvent(envelope); err != nil {
			log.Printf("zap: error sending notification to connection %s: %v", conn.Id, err)
			continue
		}
		delivered++
	}
	return delivered
}

// dispatchInternalEvent invokes the internal handler registered in the
// channel's own event book, if any. Missing handlers are silent.
func (t *NotificationChannel) dispatchInternalEvent(ctx *EventContext) {
	if t == nil || t.eventBook == nil || ctx == nil || ctx.EventData == nil {
		return
	}
	event, err := t.eventBook.GetEvent(ctx.EventData.EventName)
	if err != nil {
		return
	}
	if recovered, stack := invokeEventCallback(event.callback, ctx); recovered != nil {
		log.Printf("zap: panic in channel event %q: %v\n%s", ctx.EventData.EventName, recovered, stack)
	}
}
