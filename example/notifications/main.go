package main

import (
	"log"
	"net/http"

	"github.com/NathanDraco22/zaptools-go"
	"github.com/NathanDraco22/zaptools-go/zap"
	"github.com/gorilla/websocket"
)

func main() {
	channel := zaptools.NewNotificationChannel()
	register := zaptools.NewRegister()

	// Application events are optional for notification connections.
	register.OnEvent("chat", func(ctx *zap.EventContext) {
		channel.Notify(
			"chat_reply",
			map[string]interface{}{"echo": ctx.EventData.Payload},
			ctx.EventData.Headers,
		)
	})

	upgrader := websocket.Upgrader{
		CheckOrigin: func(r *http.Request) bool { return true },
	}

	http.HandleFunc("/notifications", func(w http.ResponseWriter, r *http.Request) {
		conn, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			log.Println("upgrade error:", err)
			return
		}

		connector := zaptools.NewNotificationConnector(zaptools.NotificationConnectorOptions{
			Channel:      channel,
			Register:     register,
			StdConn:      conn,
			ConnectionId: r.URL.Query().Get("id"),
			BufferSize:   16,
		})
		connector.Start()
	})

	log.Println("notification server listening on :8080 (ws://localhost:8080/notifications)")
	log.Fatal(http.ListenAndServe(":8080", nil))
}
