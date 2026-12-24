# Changelog

## 0.3.0

- Added the server-side notification layer in package `zap`:
  - `NotificationEvent`, `NotificationType`, `NotificationStatus`, `NormalizeChannel` and protocol constants (`AllChannel`, `NotificationEventName`, `SubscribeEvent`, `UnsubscribeEvent`).
  - `NotificationChannel` hub with thread-safe connection registry, dynamic channel subscriptions, `*all*` broadcasts, isolated per-connection delivery errors and an internal `EventBook` for `connected`, `error` and subscription handlers.
  - `NotificationConnector` with `Start()`, `Register` support for normal events, reserved subscription event isolation, handler panic recovery with `status: error` notifications, and ordered connection cleanup with a single isolated `disconnected` dispatch.
  - Root package helpers `NewNotificationChannel`, `NewNotificationConnector` and `NotificationConnectorOptions`.
  - Wire format compatible with the Python 0.7.0 and Dart 0.7.0 notification clients (server-only; no Go client).
- Added the `/notifications` example in `example/notifications/main.go`.
- Concurrency hardening:
  - Fixed the data race in `EventBook.GetEvent` by copying the event while holding the read lock, and made `EventBook.SaveEvent` safe on zero-value books.
  - Made `WebSocketConnection.Close` idempotent and prevented `SendEvent` from blocking on an uninitialized connection.
  - Isolated event callbacks from panics in `EventCaller`, stopped double-closing connections in `EventProcessor`, and ensured write failures close the connection safely.
- Added unit and concurrency tests for the notification hub, notification connector, `EventBook`, and connection hardening.
