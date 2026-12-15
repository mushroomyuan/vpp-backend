package postgres

import (
	"testing"

	"github.com/mushroomyuan/vpp-backend/resource/domain/port"
)

func TestStampEventVersionOnlyTargetsSubject(t *testing.T) {
	events := []port.ResourceEvent{
		{EventType: "resource.deleted", ResourceID: "node-1"},
		{EventType: "resource.point.deleted", ResourceID: "point-1"},
	}

	stampEventVersion(events, "node-1", 9)

	if events[0].Version != 9 {
		t.Fatalf("subject event version = %d, want 9", events[0].Version)
	}
	if events[1].Version != 0 {
		t.Fatalf("cascaded point event must keep version 0, got %d", events[1].Version)
	}
}

func TestResourceEventsToOutboxModelsCarriesSubjectVersion(t *testing.T) {
	rows, err := resourceEventsToOutboxModels([]port.ResourceEvent{{
		EventType:  "resource.lifecycle.changed",
		TenantID:   "t1",
		ResourceID: "cu-1",
		Payload:    map[string]string{"status": "disabled"},
		Version:    7,
	}})
	if err != nil {
		t.Fatalf("resourceEventsToOutboxModels: %v", err)
	}
	if len(rows) != 1 || rows[0].SubjectVersion != 7 {
		t.Fatalf("rows = %+v", rows)
	}
}
