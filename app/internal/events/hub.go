package events

import (
	"context"
	"encoding/json"
	"strconv"
	"strings"
	"sync"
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
	mu        sync.RWMutex
	subs      map[int64]map[chan struct{}]struct{}
	shiftSubs map[int64]map[chan struct{}]struct{}
	topics    map[string]map[chan struct{}]struct{}
}

func NewHub() *Hub {
	return &Hub{
		subs:      make(map[int64]map[chan struct{}]struct{}),
		shiftSubs: make(map[int64]map[chan struct{}]struct{}),
		topics:    make(map[string]map[chan struct{}]struct{}),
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
	return h.subscribeTopic(ChannelScheduleUpdated)
}

// PublishSchedule notifies all active schedule subscribers without blocking.
func (h *Hub) PublishSchedule() { h.publishTopic(ChannelScheduleUpdated) }

// ScheduleSubscriberCount returns the number of active schedule subscribers.
func (h *Hub) ScheduleSubscriberCount() int { return h.topicCount(ChannelScheduleUpdated) }

// SubscribeArticle registers a listener for Artiklar updates.
func (h *Hub) SubscribeArticle() (<-chan struct{}, func()) {
	return h.subscribeTopic(ChannelArticleUpdated)
}

// PublishArticle notifies all active article subscribers without blocking.
func (h *Hub) PublishArticle() { h.publishTopic(ChannelArticleUpdated) }

// ArticleSubscriberCount returns the number of active article subscribers.
func (h *Hub) ArticleSubscriberCount() int { return h.topicCount(ChannelArticleUpdated) }

// SubscribeOrders registers a listener for production order queue updates.
func (h *Hub) SubscribeOrders() (<-chan struct{}, func()) {
	return h.subscribeTopic(ChannelOrdersUpdated)
}

// PublishOrders notifies all active production order subscribers without blocking.
func (h *Hub) PublishOrders() { h.publishTopic(ChannelOrdersUpdated) }

// OrdersSubscriberCount returns the number of active production order subscribers.
func (h *Hub) OrdersSubscriberCount() int { return h.topicCount(ChannelOrdersUpdated) }

func (h *Hub) subscribeTopic(topic string) (<-chan struct{}, func()) {
	ch := make(chan struct{}, 1)
	h.mu.Lock()
	if h.topics[topic] == nil {
		h.topics[topic] = make(map[chan struct{}]struct{})
	}
	h.topics[topic][ch] = struct{}{}
	h.mu.Unlock()

	return ch, func() {
		h.mu.Lock()
		if set, ok := h.topics[topic]; ok {
			delete(set, ch)
			if len(set) == 0 {
				delete(h.topics, topic)
			}
		}
		h.mu.Unlock()
	}
}

func (h *Hub) publishTopic(topic string) {
	h.mu.RLock()
	defer h.mu.RUnlock()
	for ch := range h.topics[topic] {
		select {
		case ch <- struct{}{}:
		default:
		}
	}
}

func (h *Hub) topicCount(topic string) int {
	h.mu.RLock()
	defer h.mu.RUnlock()
	return len(h.topics[topic])
}

func (h *Hub) subscribeMap(m map[int64]map[chan struct{}]struct{}, id int64) (<-chan struct{}, func()) {
	ch := make(chan struct{}, 1)

	h.mu.Lock()
	if m[id] == nil {
		m[id] = make(map[chan struct{}]struct{})
	}
	m[id][ch] = struct{}{}
	h.mu.Unlock()

	return ch, func() {
		h.mu.Lock()
		if set, ok := m[id]; ok {
			delete(set, ch)
			if len(set) == 0 {
				delete(m, id)
			}
		}
		h.mu.Unlock()
	}
}

// Publish notifies all active subscribers for batchID without blocking.
func (h *Hub) Publish(batchID int64) { h.publishMap(h.subs, batchID) }

// PublishShift notifies all active subscribers for shiftID without blocking.
func (h *Hub) PublishShift(shiftID int64) { h.publishMap(h.shiftSubs, shiftID) }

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

// StartPostgresListener opens a dedicated pgx connection running LISTEN on all Hub channels.
func (h *Hub) StartPostgresListener(ctx context.Context, databaseURL string) error {
	return startPostgresListener(ctx, databaseURL, AllHubChannels, h.Dispatch)
}

// Dispatch routes a PostgreSQL notification channel + payload to matching subscribers.
func (h *Hub) Dispatch(channel, payload string) {
	switch channel {
	case ChannelBatchUpdated:
		if batchID, ok := ParseBatchID(payload); ok {
			h.Publish(batchID)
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
