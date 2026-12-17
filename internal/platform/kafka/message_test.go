package kafka

import "testing"

func TestPeekEventType(t *testing.T) {
	t.Parallel()

	if got := PeekEventType([]byte(`{"event_type":"resource.deleted"}`)); got != "resource.deleted" {
		t.Fatalf("got %q", got)
	}
	if got := PeekEventType([]byte(`not-json`)); got != "" {
		t.Fatalf("got %q", got)
	}
	if got := PeekEventType(nil); got != "" {
		t.Fatalf("got %q", got)
	}
}
