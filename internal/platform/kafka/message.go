package kafka

import "encoding/json"

// PeekEventType best-effort extracts the event_type field from a raw envelope
// so a consumer can tag its span before full deserialisation. An unparseable
// value or a missing field returns "".
func PeekEventType(value []byte) string {
	var head struct {
		EventType string `json:"event_type"`
	}
	_ = json.Unmarshal(value, &head)
	return head.EventType
}
