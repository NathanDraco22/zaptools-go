package zap

import (
	"fmt"
	"log"
	"runtime/debug"
	"sync"
)

// -----------------------------------

type EventCaller struct {
	eventBook      *EventBook
	contextChannel chan *EventContext
	stopOnce       sync.Once
}

func (t *EventCaller) TriggerEvent(ctx *EventContext) {
	t.contextChannel <- ctx
}

func (t *EventCaller) TriggerEventSync(ctx *EventContext) {
	event, err := t.eventBook.GetEvent(ctx.EventData.EventName)
	if err != nil {
		log.Println(err)
		return
	}
	if recovered, stack := invokeEventCallback(event.callback, ctx); recovered != nil {
		log.Printf("zap: panic in event handler %q: %v\n%s", ctx.EventData.EventName, recovered, stack)
	}
}

func (t *EventCaller) Run(ready chan<- bool, primaryEventCtx *EventContext) {
	t.contextChannel = make(chan *EventContext)
	go func() {
		defer func() {
			primaryEventCtx.Connection.setConnected(false)
			endEvent, err := t.eventBook.GetEvent("disconnected")
			if err == nil {
				primaryEventCtx.EventData.EventName = "disconnected"
				if recovered, stack := invokeEventCallback(endEvent.callback, primaryEventCtx); recovered != nil {
					log.Printf("zap: panic in disconnected handler: %v\n%s", recovered, stack)
				}
			}
		}()

		primaryEventCtx.Connection.setConnected(true)
		ready <- true
		initEvent, err := t.eventBook.GetEvent("connected")
		if err == nil {
			primaryEventCtx.EventData.EventName = "connected"
			if recovered, stack := invokeEventCallback(initEvent.callback, primaryEventCtx); recovered != nil {
				log.Printf("zap: panic in connected handler: %v\n%s", recovered, stack)
				t.triggerErrorEvent(primaryEventCtx.Connection, formatEventErrorDetail("connected", recovered, stack))
			}
		}

		for ctx := range t.contextChannel {
			event, err := t.eventBook.GetEvent(ctx.EventData.EventName)
			if err != nil {
				log.Println(err)
				continue
			}
			if recovered, stack := invokeEventCallback(event.callback, ctx); recovered != nil {
				eventName := ctx.EventData.EventName
				log.Printf("zap: panic in event handler %q: %v\n%s", eventName, recovered, stack)
				t.triggerErrorEvent(ctx.Connection, formatEventErrorDetail(eventName, recovered, stack))
			}
		}
	}()
}

func (t *EventCaller) triggerErrorEvent(connection *WebSocketConnection, detail string) {
	errorEvent, err := t.eventBook.GetEvent("error")
	if err != nil {
		return
	}
	ctx := &EventContext{
		EventData: &EventData{
			EventName: "error",
			Payload:   detail,
			Headers:   map[string]interface{}{},
		},
		Connection: connection,
	}
	if recovered, stack := invokeEventCallback(errorEvent.callback, ctx); recovered != nil {
		log.Printf("zap: panic in error handler: %v\n%s", recovered, stack)
	}
}

func (t *EventCaller) Stop() {
	t.stopOnce.Do(func() {
		if t.contextChannel != nil {
			close(t.contextChannel)
		}
	})
}

// invokeEventCallback runs callback and converts a panic into a value and
// stack trace so callers can isolate failing user handlers.
func invokeEventCallback(callback func(ctx *EventContext), ctx *EventContext) (recovered interface{}, stack []byte) {
	defer func() {
		if r := recover(); r != nil {
			recovered = r
			stack = debug.Stack()
		}
	}()
	callback(ctx)
	return nil, nil
}

func formatEventErrorDetail(eventName string, recovered interface{}, stack []byte) string {
	return fmt.Sprintf("An error occurred in the event \"%s\" \n %v\n%s", eventName, recovered, stack)
}
