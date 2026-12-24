package zaptools

import (
	"github.com/NathanDraco22/zaptools-go/zap"
)

type ConnectorOptions struct {
	Register     *zap.EventRegister
	StdConn      zap.StdConn
	ConnectionId string
	BufferSize   int
}

func NewConnector(options ConnectorOptions) *zap.ZapConnector {
	return &zap.ZapConnector{
		Register:     options.Register,
		StdConn:      options.StdConn,
		ConnectionId: options.ConnectionId,
		BufferSize:   options.BufferSize,
	}
}

type NotificationConnectorOptions struct {
	Channel      *zap.NotificationChannel
	Register     *zap.EventRegister
	StdConn      zap.StdConn
	ConnectionId string
	BufferSize   int
}

func NewNotificationConnector(options NotificationConnectorOptions) *zap.NotificationConnector {
	return &zap.NotificationConnector{
		Channel:      options.Channel,
		Register:     options.Register,
		StdConn:      options.StdConn,
		ConnectionId: options.ConnectionId,
		BufferSize:   options.BufferSize,
	}
}

func NewNotificationChannel() *zap.NotificationChannel {
	return zap.NewNotificationChannel()
}

func NewRegister() *zap.EventRegister {
	return zap.NewEventRegister()
}
