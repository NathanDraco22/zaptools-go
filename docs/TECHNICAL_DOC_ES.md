# Documentación Técnica de Zaptools-go

## Visión General
`zaptools-go` es un kit de herramientas para la gestión de WebSockets orientados a eventos en Go. Abstrae la implementación subyacente del WebSocket (como Gorilla WebSocket, Echo o Fiber) a través de una interfaz estándar, permitiendo a los desarrolladores construir aplicaciones en tiempo real basadas en eventos de forma similar a Socket.io.

## Arquitectura

### 1. Interfaz `StdConn`
La abstracción central de la biblioteca. Cualquier framework de WebSocket que implemente esta interfaz puede ser utilizado nativamente con Zaptools.
```go
type StdConn interface {
	ReadMessage() (messageType int, p []byte, err error)
	WriteMessage(messageType int, data []byte) error
	Close() error
}
```

### 2. Registro de Eventos (`EventRegister` & `EventBook`)
- **`EventBook`**: Un mapa concurrente seguro para hilos (usando `sync.RWMutex`) que almacena los eventos registrados evitando colisiones (Data Races).
- **`EventRegister`**: Expone el método `OnEvent` para vincular nombres de eventos (cadenas de texto) a funciones *callback* (`func(ctx *EventContext)`).

### 3. Ciclo de Vida de la Conexión (`ZapConnector` & `EventProcessor`)
Cuando ocurre una nueva conexión WebSocket, se crea un `ZapConnector` con `ConnectorOptions`. Al llamar a `Start()`, se inicializa un `EventProcessor` que coordina el ciclo de vida:
1. Dispara el evento `"connected"`.
2. Inicia una *goroutine* dedicada exclusivamente a escribir mensajes salientes (el *Write Stream*).
3. Entra en un bucle bloqueante para leer los mensajes entrantes desde el socket.
4. Analiza el JSON entrante convirtiéndolo en un objeto `EventData` y dispara el *callback* correspondiente.
5. Al desconectarse o fallar la conexión, cierra de forma segura los flujos de datos mediante un canal `done` y dispara el evento `"disconnected"`.

### 4. Concurrencia y Seguridad (Thread-Safety)
- **Flujo de Escritura**: Todos los mensajes salientes se envían a un canal interno (`writeChannel`). Una goroutine dedicada escucha este canal y escribe en el socket TCP, evitando que clientes con conexión lenta bloqueen el hilo principal u otras conexiones.
- **Sincronización de Canales**: La biblioteca utiliza el patrón de canal `done` y `sync.Once` para prevenir escenarios de `panic` (como intentar escribir en un canal cerrado) durante desconexiones concurrentes.
- **Mapas Seguros**: El almacenamiento de eventos y los estados de conexión (`isConnected`) están fuertemente protegidos por candados de lectura y escritura (`sync.RWMutex`). `EventBook.GetEvent` copia el evento mientras mantiene el candado.
- **Cierre Idempotente**: `WebSocketConnection.Close` usa `sync.Once` para cerrar el socket subyacente una sola vez incluso durante limpiezas concurrentes.
- **Aislamiento de Panics**: Los callbacks de eventos se invocan mediante despachadores que recuperan panics. El conector de notificaciones convierte los panics de handlers en notificaciones `status: error` y mantiene usable la conexión; un panic en el handler `disconnected` del usuario solo se registra en el log y nunca emite `status: error`.

### 5. Canal de Notificaciones (Solo Servidor)
`zaptools-go` expone el lado servidor del protocolo de notificaciones compartido con los clientes de Python 0.7.0 y Dart 0.7.0. Este repositorio no incluye un cliente Go.

- **`NotificationChannel`**: Hub seguro para hilos creado con `zap.NewNotificationChannel()` (también disponible como `zaptools.NewNotificationChannel()`). Mantiene un mapa de conexiones por id y suscripciones dinámicas por canal.
  - `AddConnection(conn)` registra una conexión; reemplazar una instancia distinta con el mismo id limpia las suscripciones antiguas. Volver a agregar la misma instancia las conserva.
  - `RemoveConnection(conn)` solo actúa si `conn` es la instancia activa para su id (comparación de identidad), limpiando sus suscripciones.
  - `Subscribe(conn, channel)` y `Unsubscribe(conn, channel)` normalizan el canal (`TrimSpace`; vacío/solo espacios pasa a `*all*`). Suscribirse a `*all*` no hace nada. Las instancias obsoletas no pueden reemplazar ni alterar la conexión activa. `Subscribe` autorregistra un id desconocido.
  - `Notify(channel, payload, headers)` devuelve la cantidad de envíos exitosos. `*all*` (y canales vacíos/solo espacios) apunta a todas las conexiones registradas; los canales concretos solo a sus suscriptores; los canales desconocidos devuelven `0` sin crearse. Los destinos se copian bajo el candado y los envíos se hacen fuera de él, aislando y registrando errores por conexión.
  - El canal posee un `EventBook` interno propio (nunca compartido con el `EventRegister` de la aplicación) con handlers para `connected` (envía `status: connected`), `error` (envía `status: error` con el payload del evento), `__zap_subscribe` y `__zap_unsubscribe` (extraen el canal desde `{"channel":"..."}` o un string).
- **`NotificationConnector`**: Se crea con `zaptools.NewNotificationConnector(zaptools.NotificationConnectorOptions{Channel, Register, StdConn, ConnectionId, BufferSize})` o directamente con la estructura `zap.NotificationConnector`. `Start()` bloquea como `ZapConnector.Start()`:
  1. Crea la `WebSocketConnection` (id generado si está vacío), inicia la goroutine escritora y registra la conexión en el canal.
  2. Dispara el handler interno `connected` del canal y luego el handler `connected` opcional del usuario de forma aislada. Un panic en el handler `connected` del usuario se registra, emite `status: error`, invoca el handler `error` del usuario si existe y deja la conexión usable.
  3. Lee frames JSON `EventData`. `eventName` debe ser un string no vacío; `headers` ausente o no-objeto se normaliza a `{}`. Los frames inválidos se registran y se ignoran.
  4. Los eventos reservados `__zap_subscribe` / `__zap_unsubscribe` van solo al libro interno del canal y nunca a `Register`.
  5. Los eventos normales se despachan primero al libro interno del canal (así nombres homónimos como `connected`/`error` alcanzan los handlers internos) y luego al handler de `Register` si existe. La ausencia de handler no es error ni genera ruido en el log.
  6. Si un handler normal del usuario entra en panic, se construye el detalle `An error occurred in the event "<nombre>" \n <panic/stack>`, el handler interno `error` envía `status: error`, se llama al handler `error` del usuario de forma aislada y la conexión sigue usable.
  7. Al terminar el bucle de lectura, la conexión se elimina por identidad, se marca desconectada, se detiene y espera al escritor, y el handler `disconnected` del usuario se ejecuta una sola vez de forma aislada. Un panic allí solo se registra y no emite `status: error`.

## Referencia de la API

### `EventData`
El payload JSON estándar esperado y enviado por la biblioteca.
```json
{
  "eventName": "string",
  "payload": "any",
  "headers": { "key": "value" }
}
```

### `EventContext`
Se pasa como argumento a cada callback de evento. Proporciona acceso a los datos entrantes (`EventData`) y al objeto `WebSocketConnection` para poder enviar respuestas directamente a ese cliente.
```go
func(ctx *zap.EventContext) {
    // Acceder al contenido del evento
    data := ctx.EventData.Payload
    
    // Enviar una respuesta al cliente
    ctx.Connection.SendEvent(&zap.EventData{...})
}
```

### `NotificationEvent`
Payload transportado dentro del envelope reservado `__zap_notification`:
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
`type` es `"status"` o `"message"`. Las notificaciones de estado usan `status` (`"connected"`, `"error"`; `"disconnected"` forma parte del protocolo pero lo sintetizan los clientes) y dejan `channel` en null; las de mensaje usan el `channel` normalizado y dejan `status` en null. `headers` siempre es `{}` cuando no se pasan cabeceras.

### Resumen de la API de Notificaciones
- Constantes: `zap.AllChannel` (`"*all*"`), `zap.NotificationEventName` (`"__zap_notification"`), `zap.SubscribeEvent` (`"__zap_subscribe"`), `zap.UnsubscribeEvent` (`"__zap_unsubscribe"`).
- Tipos: `zap.NotificationType` (`NotificationTypeStatus`, `NotificationTypeMessage`), `zap.NotificationStatus` (`NotificationStatusConnected`, `NotificationStatusDisconnected`, `NotificationStatusError`), `zap.NotificationEvent`.
- `zap.NormalizeChannel(channel string) string`.
- `zap.NewNotificationChannel()` / `zaptools.NewNotificationChannel()`; métodos `AddConnection`, `RemoveConnection`, `Subscribe`, `Unsubscribe`, `Notify`.
- `zaptools.NewNotificationConnector(zaptools.NotificationConnectorOptions{Channel, Register, StdConn, ConnectionId, BufferSize})`; `Start()` bloquea hasta que la conexión termina.
- El protocolo de cable coincide con los clientes de notificaciones de Python y Dart; este repositorio no incluye un cliente Go.

### Eventos de Sistema Integrados
Zaptools reserva ciertos nombres de eventos para el ciclo de vida de la conexión:
- `"connected"`: Se dispara al iniciar exitosamente un `ZapConnector` (y al registrarse un conector de notificaciones, despachándose al libro interno del canal y opcionalmente a `Register`).
- `"disconnected"`: Se dispara cuando el socket se cierra limpiamente o la lectura de red falla (en `NotificationConnector` solo se despacha al `Register` del usuario).
- `"error"`: Se dispara por errores de parsing/JSON o datos corruptos en `ZapConnector`/`EventProcessor`, y cuando un handler de notificaciones entra en panic (con el detalle del error como payload).
- `"send-error"`: Se dispara si ocurre un fallo interno al intentar escribir un mensaje en el socket TCP subyacente.

`__zap_subscribe` y `__zap_unsubscribe` son eventos reservados exclusivos de notificaciones y los maneja únicamente el libro interno del canal.
