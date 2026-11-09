package postgres

import (
	"context"
	"fmt"

	"gorm.io/gorm"

	"github.com/mushroomyuan/vpp-backend/decision/domain/policy"
)

// specStore persists the typed body of one policy kind. One store exists per
// kind, mirroring the one-to-one spec tables (decision_soc_threshold_specs
// today). Kinds register their store in init; the repository dispatches by
// policy kind, so adding a kind does not touch the envelope code.
type specStore interface {
	// Kind is the policy kind this store persists.
	Kind() policy.Kind
	// create inserts the spec row inside an existing transaction.
	create(tx *gorm.DB, policyID string, spec policy.Spec) error
	// update replaces the spec row inside an existing transaction.
	update(tx *gorm.DB, policyID string, spec policy.Spec) error
	// load reads the spec for one policy.
	load(ctx context.Context, db *gorm.DB, policyID string) (policy.Spec, error)
	// loadBatch reads specs for many policies of this kind, keyed by policy id.
	loadBatch(ctx context.Context, db *gorm.DB, policyIDs []string) (map[string]policy.Spec, error)
}

// specStores is the per-kind registry, filled by init in the store files.
var specStores = map[policy.Kind]specStore{}

// registerSpecStore adds a store to the registry. It panics on nil stores
// and duplicate kinds so a bad build fails at startup, not at query time.
func registerSpecStore(store specStore) {
	if store == nil {
		panic("registerSpecStore: store must not be nil")
	}
	if _, dup := specStores[store.Kind()]; dup {
		panic(fmt.Sprintf("registerSpecStore: duplicate store for kind %q", store.Kind()))
	}
	specStores[store.Kind()] = store
}

func specStoreFor(kind policy.Kind) (specStore, error) {
	store, ok := specStores[kind]
	if !ok {
		return nil, fmt.Errorf("postgres: no spec store registered for kind %q", kind)
	}
	return store, nil
}
