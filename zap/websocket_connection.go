package zap

import (
	"errors"
	"sync"
)

type StdConn interface {
	ReadMessage() (messageType int, p []byte, err error)
	WriteMessage(messageType int, data []byte) error
	Close() error
}

type WebSocketConnection struct {
	Id           string
	conn         StdConn
	writeChannel chan<- *EventData
	done         chan struct{}
	closeOnce    sync.Once
	closeErr     error
	isConnected  bool
	mu           sync.RWMutex
}

func (t *WebSocketConnection) SendEvent(eventData *EventData) error {
	if !t.GetIsConnected() {
		return errors.New("client is not connected")
	}
	if t.writeChannel == nil {
		return errors.New("connection is not initialized")
	}
	select {
	case <-t.done:
		return errors.New("client is disconnected")
	case t.writeChannel <- eventData:
		return nil
	}
}

func (t *WebSocketConnection) Close() error {
	t.setConnected(false)
	t.closeOnce.Do(func() {
		if t.done != nil {
			close(t.done)
		}
		if t.conn != nil {
			t.closeErr = t.conn.Close()
		}
	})
	return t.closeErr
}

func (t *WebSocketConnection) GetIsConnected() bool {
	t.mu.RLock()
	defer t.mu.RUnlock()
	return t.isConnected
}

func (t *WebSocketConnection) setConnected(value bool) {
	t.mu.Lock()
	t.isConnected = value
	t.mu.Unlock()
}
