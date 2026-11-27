package postgres

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mushroomyuan/vpp-backend/decision/domain/policy"
	platformpostgres "github.com/mushroomyuan/vpp-backend/platform/postgres"
)

func TestCooldownStore_TriggerWindowSemantics(t *testing.T) {
	_, db := newPlanDB(t)
	store := NewCooldownStore(platformpostgres.NewPostgresWithDB(db))
	now := planNow()
	until := now.Add(time.Minute)
	key := policy.CooldownKey{TenantID: "tenant-1", PolicyID: policyID, Slot: "charge"}

	ok, err := store.TryTrigger(context.Background(), key, now, until)
	if err != nil || !ok {
		t.Fatalf("first acquire ok=%v err=%v", ok, err)
	}
	ok, err = store.TryTrigger(context.Background(), key, now.Add(time.Second), until.Add(time.Minute))
	if err != nil || ok {
		t.Fatalf("live window ok=%v err=%v", ok, err)
	}
	cooling, err := store.CoolingDown(context.Background(), key, now.Add(time.Second))
	if err != nil || !cooling {
		t.Fatalf("cooling=%v err=%v", cooling, err)
	}
	ok, err = store.TryTrigger(context.Background(), key, until, until.Add(time.Minute))
	if err != nil || !ok {
		t.Fatalf("expired window ok=%v err=%v", ok, err)
	}
	if countRows(t, db, &CooldownModel{}) != 1 {
		t.Fatalf("rows=%d, want the window overwritten in place", countRows(t, db, &CooldownModel{}))
	}
}

// TestCooldownStore_ConcurrentTriggerOneWinner races several goroutines on the
// same cooldown key. Row locking plus the unique index on
// (tenant_id, policy_id, slot) must let exactly one racer win; the losers must
// observe the live window, not an error.
func TestCooldownStore_ConcurrentTriggerOneWinner(t *testing.T) {
	resetTables(t)
	pg := platformpostgres.NewPostgresWithDB(testGormDB)

	// decision_policy_cooldowns references decision_policies, so the key must
	// point at a stored policy row.
	holder := mustPolicy(t, "55555555-5555-4555-8555-555555555555", "tenant-race", "cooldown race")
	if err := NewPolicyRepository(pg).Create(context.Background(), holder); err != nil {
		t.Fatalf("create holder policy: %v", err)
	}

	store := NewCooldownStore(pg)
	now := planNow()
	until := now.Add(time.Minute)
	key := policy.CooldownKey{TenantID: holder.TenantID, PolicyID: holder.ID, Slot: "charge"}

	const racers = 8
	var wins atomic.Int32
	var wg sync.WaitGroup
	start := make(chan struct{})
	errCh := make(chan error, racers)
	for i := 0; i < racers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			acquired, err := store.TryTrigger(context.Background(), key, now, until)
			if err != nil {
				errCh <- err
				return
			}
			if acquired {
				wins.Add(1)
			}
		}()
	}
	close(start)
	wg.Wait()
	close(errCh)
	for err := range errCh {
		t.Error(err)
	}
	if wins.Load() != 1 || countRows(t, testGormDB, &CooldownModel{}) != 1 {
		t.Fatalf("wins=%d rows=%d, want exactly one winner", wins.Load(), countRows(t, testGormDB, &CooldownModel{}))
	}

	cooling, err := store.CoolingDown(context.Background(), key, now.Add(time.Second))
	if err != nil || !cooling {
		t.Fatalf("cooling=%v err=%v", cooling, err)
	}
}
