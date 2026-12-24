package events

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
)

const (
	ChannelBatchUpdated    = "batch_updated"
	ChannelShiftUpdated    = "shift_updated"
	ChannelScheduleUpdated = "schedule_updated"
	ChannelArticleUpdated  = "article_updated"
	ChannelOrdersUpdated   = "orders_updated"
)

// Hub fans out batch, shift, schedule, article, and order queue update notifications to active SSE subscribers.
type Hub struct {
	mu           sync.RWMutex
	subs         map[int64]map[chan struct{}]struct{}
	shiftSubs    map[int64]map[chan struct{}]struct{}
	scheduleSubs map[chan struct{}]struct{}
	articleSubs  map[chan struct{}]struct{}
	ordersSubs   map[chan struct{}]struct{}
}

func NewHub() *Hub {
	return &Hub{
		subs:         make(map[int64]map[chan struct{}]struct{}),
		shiftSubs:    make(map[int64]map[chan struct{}]struct{}),
		scheduleSubs: make(map[chan struct{}]struct{}),
		articleSubs:  make(map[chan struct{}]struct{}),
		ordersSubs:   make(map[chan struct{}]struct{}),
	}
}

// Subscribe registers a listener for updates to batchID.
// The returned channel is buffered (size 1) so burst notifications coalesce.
func (h *Hub) Subscribe(batchID int64) (<-chan struct{}, func()) {
	return h.subscribeMap(h.subs, batchID)
}

// SubscribeShift registers a listener for updates to shiftID.
func (h *Hub) SubscribeShift(shiftID int64) (<-chan struct{}, func()) {
	return h.subscribeMap(h.shiftSubs, shiftID)
}

// SubscribeSchedule registers a listener for Personalplanering / staff schedule updates.
func (h *Hub) SubscribeSchedule() (<-chan struct{}, func()) {
	ch := make(chan struct{}, 1)
	h.mu.Lock()
	h.scheduleSubs[ch] = struct{}{}
	h.mu.Unlock()

	return ch, func() {
		h.mu.Lock()
		delete(h.scheduleSubs, ch)
		h.mu.Unlock()
	}
}

// PublishSchedule notifies all active schedule subscribers without blocking.
func (h *Hub) PublishSchedule() {
	h.mu.RLock()
	defer h.mu.RUnlock()
	for ch := range h.scheduleSubs {
		select {
		case ch <- struct{}{}:
		default:
		}
	}
}

// ScheduleSubscriberCount returns the number of active schedule subscribers.
func (h *Hub) ScheduleSubscriberCount() int {
	h.mu.RLock()
	defer h.mu.RUnlock()
	return len(h.scheduleSubs)
}

// SubscribeArticle registers a listener for Artiklar updates.
func (h *Hub) SubscribeArticle() (<-chan struct{}, func()) {
	ch := make(chan struct{}, 1)
	h.mu.Lock()
	h.articleSubs[ch] = struct{}{}
	h.mu.Unlock()

	return ch, func() {
		h.mu.Lock()
		delete(h.articleSubs, ch)
		h.mu.Unlock()
	}
}

// PublishArticle notifies all active article subscribers without blocking.
func (h *Hub) PublishArticle() {
	h.mu.RLock()
	defer h.mu.RUnlock()
	for ch := range h.articleSubs {
		select {
		case ch <- struct{}{}:
		default:
		}
	}
}

// ArticleSubscriberCount returns the number of active article subscribers.
func (h *Hub) ArticleSubscriberCount() int {
	h.mu.RLock()
	defer h.mu.RUnlock()
	return len(h.articleSubs)
}

// SubscribeOrders registers a listener for production order queue updates.
func (h *Hub) SubscribeOrders() (<-chan struct{}, func()) {
	ch := make(chan struct{}, 1)
	h.mu.Lock()
	h.ordersSubs[ch] = struct{}{}
	h.mu.Unlock()

	return ch, func() {
		h.mu.Lock()
		delete(h.ordersSubs, ch)
		h.mu.Unlock()
	}
}

// PublishOrders notifies all active production order subscribers without blocking.
func (h *Hub) PublishOrders() {
	h.mu.RLock()
	defer h.mu.RUnlock()
	for ch := range h.ordersSubs {
		select {
		case ch <- struct{}{}:
		default:
		}
	}
}

// OrdersSubscriberCount returns the number of active production order subscribers.
func (h *Hub) OrdersSubscriberCount() int {
	h.mu.RLock()
	defer h.mu.RUnlock()
	return len(h.ordersSubs)
}

func (h *Hub) subscribeMap(m map[int64]map[chan struct{}]struct{}, id int64) (<-chan struct{}, func()) {
	ch := make(chan struct{}, 1)

	h.mu.Lock()
	if m[id] == nil {
		m[id] = make(map[chan struct{}]struct{})
	}
	m[id][ch] = struct{}{}
	h.mu.Unlock()

	unsubscribe := func() {
		h.mu.Lock()
		if set, ok := m[id]; ok {
			delete(set, ch)
			if len(set) == 0 {
				delete(m, id)
			}
		}
		h.mu.Unlock()
	}

	return ch, unsubscribe
}

// Publish notifies all active subscribers for batchID without blocking.
func (h *Hub) Publish(batchID int64) {
	h.publishMap(h.subs, batchID)
}

// PublishShift notifies all active subscribers for shiftID without blocking.
func (h *Hub) PublishShift(shiftID int64) {
	h.publishMap(h.shiftSubs, shiftID)
}

func (h *Hub) publishMap(m map[int64]map[chan struct{}]struct{}, id int64) {
	h.mu.RLock()
	defer h.mu.RUnlock()

	for ch := range m[id] {
		select {
		case ch <- struct{}{}:
		default:
		}
	}
}

// SubscriberCount returns the number of active subscribers for batchID.
func (h *Hub) SubscriberCount(batchID int64) int {
	h.mu.RLock()
	defer h.mu.RUnlock()
	return len(h.subs[batchID])
}

// ShiftSubscriberCount returns the number of active subscribers for shiftID.
func (h *Hub) ShiftSubscriberCount(shiftID int64) int {
	h.mu.RLock()
	defer h.mu.RUnlock()
	return len(h.shiftSubs[shiftID])
}

// ParseBatchID extracts a positive batch ID from a PostgreSQL NOTIFY payload.
// Supports both plain integer strings ("42") and JSON payloads ({"batch_id": 42}).
func ParseBatchID(payload string) (int64, bool) {
	return parsePositiveID(payload, "batch_id")
}

// ParseShiftID extracts a positive shift ID from a PostgreSQL NOTIFY payload.
// Supports both plain integer strings ("12") and JSON payloads ({"shift_id": 12}).
func ParseShiftID(payload string) (int64, bool) {
	return parsePositiveID(payload, "shift_id")
}

func parsePositiveID(payload, jsonKey string) (int64, bool) {
	p := strings.TrimSpace(payload)
	if p == "" {
		return 0, false
	}

	if id, err := strconv.ParseInt(p, 10, 64); err == nil && id > 0 {
		return id, true
	}

	var rawMap map[string]json.RawMessage
	if err := json.Unmarshal([]byte(p), &rawMap); err != nil {
		return 0, false
	}
	raw, ok := rawMap[jsonKey]
	if !ok || len(raw) == 0 {
		return 0, false
	}

	var id int64
	if err := json.Unmarshal(raw, &id); err == nil && id > 0 {
		return id, true
	}

	var idStr string
	if err := json.Unmarshal(raw, &idStr); err == nil {
		if id, err := strconv.ParseInt(strings.TrimSpace(idStr), 10, 64); err == nil && id > 0 {
			return id, true
		}
	}

	return 0, false
}

// StartPostgresListener opens a single dedicated pgx connection running
// LISTEN batch_updated and LISTEN shift_updated and dispatches notifications.
func (h *Hub) StartPostgresListener(ctx context.Context, databaseURL string) error {
	conn, err := connectAndListen(ctx, databaseURL)
	if err != nil {
		return err
	}
	log.Printf("Listening on PostgreSQL channels %q, %q, %q, %q and %q", ChannelBatchUpdated, ChannelShiftUpdated, ChannelScheduleUpdated, ChannelArticleUpdated, ChannelOrdersUpdated)

	go h.listenLoop(ctx, databaseURL, conn)
	return nil
}

func connectAndListen(ctx context.Context, databaseURL string) (*pgx.Conn, error) {
	conn, err := pgx.Connect(ctx, databaseURL)
	if err != nil {
		return nil, fmt.Errorf("connect listener to PostgreSQL: %w", err)
	}
	for _, ch := range []string{ChannelBatchUpdated, ChannelShiftUpdated, ChannelScheduleUpdated, ChannelArticleUpdated, ChannelOrdersUpdated} {
		if _, err := conn.Exec(ctx, "LISTEN "+ch); err != nil {
			_ = conn.Close(ctx)
			return nil, fmt.Errorf("LISTEN %s: %w", ch, err)
		}
	}
	return conn, nil
}

func (h *Hub) listenLoop(ctx context.Context, databaseURL string, conn *pgx.Conn) {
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
			conn, err = connectAndListen(ctx, databaseURL)
			if err != nil {
				if ctx.Err() != nil {
					return
				}
				log.Printf("PostgreSQL listener reconnect failed: %v (retrying in 2s)", err)
				select {
				case <-ctx.Done():
					return
				case <-time.After(2 * time.Second):
					continue
				}
			}
			log.Printf("Reconnected PostgreSQL listener on channels %q and %q", ChannelBatchUpdated, ChannelShiftUpdated)
		}

		notif, err := conn.WaitForNotification(ctx)
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			log.Printf("PostgreSQL listener error: %v", err)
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

		h.Dispatch(notif.Channel, notif.Payload)
	}
}

// Dispatch routes a PostgreSQL notification channel + payload to matching subscribers.
func (h *Hub) Dispatch(channel, payload string) {
	switch channel {
	case ChannelBatchUpdated:
		if batchID, ok := ParseBatchID(payload); ok {
			h.Publish(batchID)
		}
		if shiftID, ok := ParseShiftID(payload); ok && strings.HasPrefix(strings.TrimSpace(payload), "{") {
			h.PublishShift(shiftID)
		}
	case ChannelShiftUpdated:
		if shiftID, ok := ParseShiftID(payload); ok {
			h.PublishShift(shiftID)
		}
	case ChannelScheduleUpdated:
		h.PublishSchedule()
	case ChannelArticleUpdated:
		h.PublishArticle()
	case ChannelOrdersUpdated:
		h.PublishOrders()
	}
}
