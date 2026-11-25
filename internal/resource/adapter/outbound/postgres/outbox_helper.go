package postgres

import (
	"encoding/json"
	"fmt"
	"time"

	"github.com/mushroomyuan/vpp-backend/platform/idgen"
	"github.com/mushroomyuan/vpp-backend/resource/domain/model"
	"github.com/mushroomyuan/vpp-backend/resource/domain/port"
	"github.com/mushroomyuan/vpp-backend/resource/infrastructure/persistent/postgres"
)

// resourceEventsToOutboxModels converts application-facing events into outbox
// rows ready to be inserted in the caller's transaction. The payload is
// marshalled once here; the relay re-uses the stored JSON verbatim.
func resourceEventsToOutboxModels(events []port.ResourceEvent) ([]postgres.OutboxEventModel, error) {
	if len(events) == 0 {
		return nil, nil
	}
	rows := make([]postgres.OutboxEventModel, 0, len(events))
	for _, e := range events {
		payload, err := json.Marshal(e.Payload)
		if err != nil {
			return nil, fmt.Errorf("marshal outbox payload for %s: %w", e.EventType, err)
		}
		rows = append(rows, postgres.OutboxEventModel{
			ID:            idgen.Must(),
			TenantID:      e.TenantID,
			EventType:     e.EventType,
			ResourceID:    e.ResourceID,
			Payload:       payload,
			Status:        model.OutboxStatusPending,
			NextAttemptAt: time.Now(),
		})
	}
	return rows, nil
}
