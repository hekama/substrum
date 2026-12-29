package events

import (
	"context"
	"fmt"
	"log"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// AllHubChannels lists every PostgreSQL LISTEN channel dispatched by Hub.
var AllHubChannels = []string{
	ChannelBatchUpdated,
	ChannelShiftUpdated,
	ChannelScheduleUpdated,
	ChannelArticleUpdated,
	ChannelOrdersUpdated,
}

// StartUnifiedListener opens a single dedicated PostgreSQL LISTEN connection for all Hub
// and Broker channels, dispatching notifications to both fans with automatic backoff reconnect.
func StartUnifiedListener(ctx context.Context, databaseURL string, hub *Hub, broker *Broker) error {
	channels := make([]string, 0, len(AllHubChannels)+1)
	if hub != nil {
		channels = append(channels, AllHubChannels...)
	}
	if broker != nil {
		channels = append(channels, ChannelSubstrumEvents)
	}
	return startPostgresListener(ctx, databaseURL, channels, func(channel, payload string) {
		if channel == ChannelSubstrumEvents {
			if broker != nil {
				broker.Publish(payload)
			}
			return
		}
		if hub != nil {
			hub.Dispatch(channel, payload)
		}
	})
}

func startPostgresListener(ctx context.Context, databaseURL string, channels []string, onNotify func(channel, payload string)) error {
	if len(channels) == 0 {
		return nil
	}
	conn, err := connectAndListenChannels(ctx, databaseURL, channels)
	if err != nil {
		return err
	}
	channelList := strings.Join(channels, ", ")
	log.Printf("Listening on PostgreSQL channels [%s]", channelList)

	go func() {
		defer closeListenerConn(conn)
		backoff := time.Second
		const maxBackoff = 15 * time.Second

		for {
			if conn == nil {
				var err error
				conn, err = connectAndListenChannels(ctx, databaseURL, channels)
				if err != nil {
					if ctx.Err() != nil {
						return
					}
					log.Printf("PostgreSQL listener reconnect failed: %v (retrying in %s)", err, backoff)
					if !sleepContext(ctx, backoff) {
						return
					}
					backoff = min(backoff*2, maxBackoff)
					continue
				}
				backoff = time.Second
				log.Printf("Reconnected PostgreSQL listener on channels [%s]", channelList)
			}

			notif, err := conn.WaitForNotification(ctx)
			if err != nil {
				if ctx.Err() != nil {
					return
				}
				log.Printf("PostgreSQL listener error: %v", err)
				closeListenerConn(conn)
				conn = nil
				if !sleepContext(ctx, backoff) {
					return
				}
				backoff = min(backoff*2, maxBackoff)
				continue
			}

			onNotify(notif.Channel, notif.Payload)
		}
	}()
	return nil
}

func connectAndListenChannels(ctx context.Context, databaseURL string, channels []string) (*pgx.Conn, error) {
	conn, err := pgx.Connect(ctx, databaseURL)
	if err != nil {
		return nil, fmt.Errorf("connect listener to PostgreSQL: %w", err)
	}
	for _, ch := range channels {
		if _, err := conn.Exec(ctx, "LISTEN "+ch); err != nil {
			_ = conn.Close(ctx)
			return nil, fmt.Errorf("LISTEN %s: %w", ch, err)
		}
	}
	return conn, nil
}

func closeListenerConn(conn *pgx.Conn) {
	if conn == nil {
		return
	}
	closeCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	_ = conn.Close(closeCtx)
	cancel()
}

func sleepContext(ctx context.Context, d time.Duration) bool {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}
