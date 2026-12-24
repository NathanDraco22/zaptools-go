# Zaptools-go Technical Documentation

## Overview
`zaptools-go` is an Event-Driven WebSocket management toolkit for Go. It abstracts the underlying WebSocket implementation (such as Gorilla WebSocket, Echo, or Fiber) via a standard interface, allowing developers to build robust, event-based real-time applications similar to Socket.io.

## Architecture

### 1. `StdConn` Interface
The core abstraction of the library. Any WebSocket framework that implements this interface can be used seamlessly with Zaptools.
```go
type StdConn interface {
	ReadMessage() (messageType int, p []byte, err error)
	WriteMessage(messageType int, data []byte) error
	Close() error
}
```

### 2. Event Registration (`EventRegister` & `EventBook`)
- **`EventBook`**: A thread-safe concurrent map (`sync.RWMutex`) that safely stores registered events.
- **`EventRegister`**: Exposes the `OnEvent` method to bind string event names to callback functions (`func(ctx *EventContext)`). 

### 3. Connection Lifecycle (`ZapConnector` & `EventProcessor`)
When a new WebSocket upgrade occurs, a `ZapConnector` is created with `ConnectorOptions`. Calling `Start()` initializes an `EventProcessor` which handles the lifecycle:
1. Triggers the `"connected"` event.
2. Spawns a dedicated goroutine for writing outgoing messages (the *Write Stream*).
3. Enters a blocking loop to read incoming messages from the socket.
4. Parses incoming JSON into `EventData` and triggers the corresponding registered callback.
5. On disconnect or error, safely shuts down the streams via the `done` channel and triggers `"disconnected"`.

### 4. Concurrency & Safety
- **Write Stream**: All outgoing messages are sent to an internal channel (`writeChannel`). A dedicated goroutine listens to this channel and writes to the TCP socket, preventing slow clients from blocking the main thread or other connections.
- **Channel Synchronization**: The library uses a `done` channel pattern and `sync.Once` to prevent `panic` scenarios (such as writing to a closed channel) during concurrent disconnects.
- **Thread-safe Mutexes**: Event storage mapping and connection states (`isConnected`) are protected against race conditions by `sync.RWMutex`. `EventBook.GetEvent` copies the event while holding the lock.
- **Idempotent Close**: `WebSocketConnection.Close` uses `sync.Once` so the underlying socket is closed only once even under concurrent cleanup.
- **Panic Isolation**: Event callbacks are invoked through panic-recovering dispatchers. The notification connector converts handler panics into `status: error` notifications and keeps the connection usable; a panic in the user `disconnected` handler is only logged and never emits a `status: error` notification.

### 5. Notification Channel (Server Only)
`zaptools-go` exposes the server side of the notification protocol shared with the Python 0.7.0 and Dart 0.7.0 clients. No Go client is included.

- **`NotificationChannel`**: Thread-safe hub created with `zap.NewNotificationChannel()` (also available as `zaptools.NewNotificationChannel()`). It keeps a map of connections by id and dynamic channel subscriptions.
  - `AddConnection(conn)` registers a connection; replacing a different instance with the same id clears the old subscriptions. Re-adding the same instance preserves them.
  - `RemoveConnection(conn)` only acts when `conn` is the active instance for its id (identity check), cleaning up its subscriptions.
  - `Subscribe(conn, channel)` and `Unsubscribe(conn, channel)` normalize the channel (`TrimSpace`; empty/whitespace becomes `*all*`). Subscribing to `*all*` is a no-op. Stale instances cannot replace or alter the active connection. `Subscribe` auto-registers an unknown connection id.
  - `Notify(channel, payload, headers)` returns the number of successful deliveries. `*all*` (and empty/whitespace channels) targets every registered connection; concrete channels target only their subscribers; unknown channels return `0` without being created. Targets are snapshotted under the lock and sends happen outside it, with per-connection errors logged and isolated.
  - The channel owns an internal `EventBook` (never shared with an application `EventRegister`) with handlers for `connected` (sends `status: connected`), `error` (sends `status: error` with the event payload), `__zap_subscribe` and `__zap_unsubscribe` (extract the channel from `{"channel":"..."}` or a string payload).
- **`NotificationConnector`**: Created with `zaptools.NewNotificationConnector(zaptools.NotificationConnectorOptions{Channel, Register, StdConn, ConnectionId, BufferSize})` or the `zap.NotificationConnector` struct. `Start()` blocks like `ZapConnector.Start()`:
  1. Creates a `WebSocketConnection` (generated id when empty), starts the writer goroutine and registers the connection with the channel.
  2. Fires the channel's internal `connected` handler, then the optional user `connected` handler in isolation. A panic in the user `connected` handler is logged, emits `status: error`, invokes the user `error` handler if present, and leaves the connection usable.
  3. Reads JSON `EventData` frames. `eventName` must be a non-empty string; non-object or missing `headers` normalize to `{}`. Invalid frames are logged and ignored.
  4. Reserved `__zap_subscribe` / `__zap_unsubscribe` events go only to the channel's internal event book and never to `Register`.
  5. Normal events first dispatch to the channel's internal book (so homonymous names like `connected`/`error` still reach internal handlers), then to the matching `Register` handler if it exists. Missing handlers are silent.
  6. If a user normal handler panics, the detail `An error occurred in the event "<name>" \n <panic/stack>` is built, the internal `error` handler sends `status: error`, the user `error` handler is called in isolation, and the connection stays usable.
  7. When the read loop ends, the connection is removed by identity, marked disconnected, the writer is stopped and waited for, and the user `disconnected` handler runs once in isolation. A panic there is only logged and emits no `status: error`.

## API Reference

### `EventData`
The standard JSON payload expected and sent by the library.
```json
{
  "eventName": "string",
  "payload": "any",
  "headers": { "key": "value" }
}
```

### `EventContext`
Passed to every event callback. Provides access to the incoming `EventData` and the `WebSocketConnection` to send responses back to the specific client.
```go
func(ctx *zap.EventContext) {
    // Access incoming payload
    data := ctx.EventData.Payload
    
    // Respond back to the client
    ctx.Connection.SendEvent(&zap.EventData{...})
}
```

### `NotificationEvent`
Payload carried inside the reserved `__zap_notification` envelope:
```json
{
  "eventName": "__zap_notification",
  "payload": {
    "type": "message",
    "status": null,
    "channel": "news",
    "payload": { "title": "Hello" },
    "headers": {}
  },
  "headers": {}
}
```
`type` is `"status"` or `"message"`. Status notifications set `status` (`"connected"`, `"error"`; `"disconnected"` is part of the protocol but synthesized by clients) and keep `channel` null; message notifications set the normalized `channel` and keep `status` null. `headers` is always `{}` when none are provided.

### Notification API Summary
- Constants: `zap.AllChannel` (`"*all*"`), `zap.NotificationEventName` (`"__zap_notification"`), `zap.SubscribeEvent` (`"__zap_subscribe"`), `zap.UnsubscribeEvent` (`"__zap_unsubscribe"`).
- Types: `zap.NotificationType` (`NotificationTypeStatus`, `NotificationTypeMessage`), `zap.NotificationStatus` (`NotificationStatusConnected`, `NotificationStatusDisconnected`, `NotificationStatusError`), `zap.NotificationEvent`.
- `zap.NormalizeChannel(channel string) string`.
- `zap.NewNotificationChannel()` / `zaptools.NewNotificationChannel()`; methods `AddConnection`, `RemoveConnection`, `Subscribe`, `Unsubscribe`, `Notify`.
- `zaptools.NewNotificationConnector(zaptools.NotificationConnectorOptions{Channel, Register, StdConn, ConnectionId, BufferSize})`; `Start()` blocks until the connection ends.
- The wire protocol matches the Python and Dart notification clients; this repository has no Go client.

### Built-in System Events
Zaptools reserves specific event names for connection lifecycle hooks:
- `"connected"`: Triggered immediately when a `ZapConnector` successfully starts (and when a notification connector registers, dispatching to the channel's internal book and optionally to `Register`).
- `"disconnected"`: Triggered when the socket closes gracefully or reading fails (only dispatched to the user `Register` by `NotificationConnector`).
- `"error"`: Triggered on JSON parsing errors or corrupted incoming data in `ZapConnector`/`EventProcessor`, and when a notification handler panics (with the detailed error message as payload).
- `"send-error"`: Triggered if writing data to the underlying socket fails.

`__zap_subscribe` and `__zap_unsubscribe` are notification-only reserved events handled exclusively by the channel's internal event book.
