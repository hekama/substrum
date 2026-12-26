package events

import (
	"testing"
	"time"
)

func TestBrokerSubscribePublishUnsubscribe(t *testing.T) {
	b := NewBroker()

	ch1, unsub1 := b.Subscribe()
	ch2, unsub2 := b.Subscribe()
	if got := b.ClientCount(); got != 2 {
		t.Fatalf("ClientCount = %d, want 2", got)
	}

	payload := `{"id":1,"machine_id":"line-1","event_type":"status"}`
	b.Publish(payload)

	for i, ch := range []<-chan SSEMessage{ch1, ch2} {
		select {
		case got := <-ch:
			if got.Event != EventMachineEvent || got.Data != payload {
				t.Fatalf("client %d msg = %+v, want event=%q data=%q", i+1, got, EventMachineEvent, payload)
			}
		case <-time.After(time.Second):
			t.Fatalf("client %d timed out waiting for event", i+1)
		}
	}

	unsub1()
	if got := b.ClientCount(); got != 1 {
		t.Fatalf("ClientCount after unsub1 = %d, want 1", got)
	}
	unsub2()
	if got := b.ClientCount(); got != 0 {
		t.Fatalf("ClientCount after unsub2 = %d, want 0", got)
	}
}
