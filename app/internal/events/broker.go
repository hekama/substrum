package events

import (
	"context"
	"fmt"
	"log"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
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
	conn, err := connectSubstrumEvents(ctx, databaseURL)
	if err != nil {
		return err
	}
	log.Printf("Listening on PostgreSQL channel %q (SSE broker)", ChannelSubstrumEvents)

	go b.listenLoop(ctx, databaseURL, conn)
	return nil
}

func connectSubstrumEvents(ctx context.Context, databaseURL string) (*pgx.Conn, error) {
	conn, err := pgx.Connect(ctx, databaseURL)
	if err != nil {
		return nil, fmt.Errorf("connect broker listener to PostgreSQL: %w", err)
	}
	if _, err := conn.Exec(ctx, "LISTEN "+ChannelSubstrumEvents); err != nil {
		_ = conn.Close(ctx)
		return nil, fmt.Errorf("LISTEN %s: %w", ChannelSubstrumEvents, err)
	}
	return conn, nil
}

func (b *Broker) listenLoop(ctx context.Context, databaseURL string, conn *pgx.Conn) {
	defer func() {
		if conn != nil {
			closeCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			_ = conn.Close(closeCtx)
			cancel()
		}
	}()

	for {
		if conn == nil {
			var err error
			conn, err = connectSubstrumEvents(ctx, databaseURL)
			if err != nil {
				if ctx.Err() != nil {
					return
				}
				log.Printf("PostgreSQL broker listener reconnect failed: %v (retrying in 2s)", err)
				select {
				case <-ctx.Done():
					return
				case <-time.After(2 * time.Second):
					continue
				}
			}
			log.Printf("Reconnected PostgreSQL broker listener on channel %q", ChannelSubstrumEvents)
		}

		notif, err := conn.WaitForNotification(ctx)
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			log.Printf("PostgreSQL broker listener error: %v", err)
			closeCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			_ = conn.Close(closeCtx)
			cancel()
			conn = nil
			select {
			case <-ctx.Done():
				return
			case <-time.After(2 * time.Second):
				continue
			}
		}

		if notif.Channel == ChannelSubstrumEvents {
			b.Publish(notif.Payload)
		}
	}
}
