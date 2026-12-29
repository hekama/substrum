package events

import (
	"testing"
	"time"
)

func TestHubSubscribePublishUnsubscribe(t *testing.T) {
	hub := NewHub()

	ch1, unsub1 := hub.Subscribe(42)
	ch2, unsub2 := hub.Subscribe(42)
	otherCh, unsubOther := hub.Subscribe(99)
	defer unsubOther()

	if got := hub.SubscriberCount(42); got != 2 {
		t.Fatalf("expected 2 subscribers for batch 42, got %d", got)
	}

	// Publish twice rapidly: should not block and should coalesce into buffered channel.
	hub.Publish(42)
	hub.Publish(42)

	for i, ch := range []<-chan struct{}{ch1, ch2} {
		select {
		case <-ch:
		case <-time.After(200 * time.Millisecond):
			t.Fatalf("subscriber %d did not receive notification", i+1)
		}
	}

	select {
	case <-otherCh:
		t.Fatal("subscriber for batch 99 unexpectedly received batch 42 event")
	default:
	}

	unsub1()
	if got := hub.SubscriberCount(42); got != 1 {
		t.Fatalf("expected 1 subscriber after unsub1, got %d", got)
	}
	unsub2()
	if got := hub.SubscriberCount(42); got != 0 {
		t.Fatalf("expected 0 subscribers after unsub2, got %d", got)
	}
}

func TestHubShiftDispatch(t *testing.T) {
	hub := NewHub()

	shiftCh, unsubShift := hub.SubscribeShift(17)
	defer unsubShift()
	batchCh, unsubBatch := hub.Subscribe(88)
	defer unsubBatch()

	hub.Dispatch(ChannelBatchUpdated, `{"table":"batches","op":"UPDATE","batch_id":88,"shift_id":17}`)

	select {
	case <-batchCh:
	case <-time.After(200 * time.Millisecond):
		t.Fatal("expected batch subscriber 88 to receive event")
	}

	select {
	case <-shiftCh:
		t.Fatal("batch_updated must not duplicate shift_updated delivery to shift subscribers")
	default:
	}

	hub.Dispatch(ChannelShiftUpdated, `{"table":"batches","op":"UPDATE","batch_id":88,"shift_id":17}`)
	select {
	case <-shiftCh:
	case <-time.After(200 * time.Millisecond):
		t.Fatal("expected shift subscriber 17 to receive JSON shift_updated event")
	}

	hub.Dispatch(ChannelShiftUpdated, "17")
	select {
	case <-shiftCh:
	case <-time.After(200 * time.Millisecond):
		t.Fatal("expected shift subscriber 17 to receive plain shift_updated event")
	}

	schedCh, unsubSched := hub.SubscribeSchedule()
	defer unsubSched()
	hub.Dispatch(ChannelScheduleUpdated, `{"table":"staff_schedule","op":"INSERT"}`)
	select {
	case <-schedCh:
	case <-time.After(200 * time.Millisecond):
		t.Fatal("expected schedule subscriber to receive schedule_updated event")
	}

	artCh, unsubArt := hub.SubscribeArticle()
	defer unsubArt()
	if got := hub.ArticleSubscriberCount(); got != 1 {
		t.Fatalf("ArticleSubscriberCount = %d, want 1", got)
	}
	hub.Dispatch(ChannelArticleUpdated, `{"table":"articles","op":"UPDATE","banco_art":"13899"}`)
	select {
	case <-artCh:
	case <-time.After(200 * time.Millisecond):
		t.Fatal("expected article subscriber to receive article_updated event")
	}

	ordersCh, unsubOrders := hub.SubscribeOrders()
	defer unsubOrders()
	if got := hub.OrdersSubscriberCount(); got != 1 {
		t.Fatalf("OrdersSubscriberCount = %d, want 1", got)
	}
	hub.Dispatch(ChannelOrdersUpdated, `{"table":"production_orders","op":"UPDATE","line":"B02"}`)
	select {
	case <-ordersCh:
	case <-time.After(200 * time.Millisecond):
		t.Fatal("expected orders subscriber to receive orders_updated event")
	}
}

func TestParseBatchID(t *testing.T) {
	cases := []struct {
		name    string
		payload string
		wantID  int64
		wantOK  bool
	}{
		{name: "plain integer", payload: "42", wantID: 42, wantOK: true},
		{name: "plain integer with whitespace", payload: "  1022 \n", wantID: 1022, wantOK: true},
		{name: "trigger JSON payload", payload: `{"table":"batch_controls","op":"INSERT","batch_id":30,"row_id":99}`, wantID: 30, wantOK: true},
		{name: "JSON payload with string batch_id", payload: `{"batch_id":"546"}`, wantID: 546, wantOK: true},
		{name: "empty payload", payload: "", wantID: 0, wantOK: false},
		{name: "zero id", payload: "0", wantID: 0, wantOK: false},
		{name: "negative id", payload: "-3", wantID: 0, wantOK: false},
		{name: "invalid json", payload: "{not-json", wantID: 0, wantOK: false},
		{name: "missing batch_id", payload: `{"table":"stops"}`, wantID: 0, wantOK: false},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			gotID, gotOK := ParseBatchID(tc.payload)
			if gotID != tc.wantID || gotOK != tc.wantOK {
				t.Fatalf("ParseBatchID(%q) = (%d, %v), want (%d, %v)", tc.payload, gotID, gotOK, tc.wantID, tc.wantOK)
			}
		})
	}
}
