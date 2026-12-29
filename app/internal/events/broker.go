package events

import (
	"context"
	"sync"
)

const (
	ChannelSubstrumEvents = "substrum_events"
	EventMachineEvent     = "machine_event"
)

// SSEMessage represents a typed Server-Sent Event broadcast through the Broker.
type SSEMessage struct {
	Event string
	Data  string
}

// Broker fans out PostgreSQL NOTIFY payloads from LISTEN substrum_events to connected SSE clients.
type Broker struct {
	mu      sync.RWMutex
	clients map[chan SSEMessage]struct{}
}

// NewBroker creates an in-memory SSE fan-out broker.
func NewBroker() *Broker {
	return &Broker{
		clients: make(map[chan SSEMessage]struct{}),
	}
}

// Subscribe registers a new SSE client channel and returns a cleanup unsubscribe function.
func (b *Broker) Subscribe() (<-chan SSEMessage, func()) {
	ch := make(chan SSEMessage, 16)
	b.mu.Lock()
	b.clients[ch] = struct{}{}
	b.mu.Unlock()

	return ch, func() {
		b.mu.Lock()
		delete(b.clients, ch)
		b.mu.Unlock()
	}
}

// Publish broadcasts a machine_event JSON payload to all currently connected SSE clients without blocking.
func (b *Broker) Publish(payload string) {
	b.PublishEvent(EventMachineEvent, payload)
}

// PublishEvent broadcasts a named SSE event and JSON payload to all connected clients without blocking.
func (b *Broker) PublishEvent(eventName, payload string) {
	if eventName == "" {
		eventName = EventMachineEvent
	}
	msg := SSEMessage{Event: eventName, Data: payload}

	b.mu.RLock()
	defer b.mu.RUnlock()

	for ch := range b.clients {
		select {
		case ch <- msg:
		default:
		}
	}
}

// ClientCount returns the number of active SSE subscribers.
func (b *Broker) ClientCount() int {
	b.mu.RLock()
	defer b.mu.RUnlock()
	return len(b.clients)
}

// StartPostgresListener opens a dedicated pgx.Conn running LISTEN substrum_events
// and keeps it alive in a background goroutine with automatic reconnect backoff.
func (b *Broker) StartPostgresListener(ctx context.Context, databaseURL string) error {
	return startPostgresListener(ctx, databaseURL, []string{ChannelSubstrumEvents}, func(channel, payload string) {
		if channel == ChannelSubstrumEvents {
			b.Publish(payload)
		}
	})
}
