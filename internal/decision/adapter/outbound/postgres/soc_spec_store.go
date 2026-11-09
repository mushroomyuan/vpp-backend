package postgres

import (
	"context"
	"errors"
	"fmt"

	"gorm.io/gorm"

	"github.com/mushroomyuan/vpp-backend/decision/domain/policy"
)

func init() {
	registerSpecStore(socSpecStore{})
}

// SOCThresholdSpecModel is the one-to-one typed spec. It is not a JSON document.
type SOCThresholdSpecModel struct {
	PolicyID         string  `gorm:"column:policy_id;primaryKey;type:uuid"`
	MinSOC           float64 `gorm:"column:min_soc;not null"`
	MaxSOC           float64 `gorm:"column:max_soc;not null"`
	ChargePowerKW    float64 `gorm:"column:charge_power_kw;not null"`
	DischargePowerKW float64 `gorm:"column:discharge_power_kw;not null"`
}

func (SOCThresholdSpecModel) TableName() string { return "decision_soc_threshold_specs" }

// socSpecStore persists SOCThresholdSpec in decision_soc_threshold_specs.
type socSpecStore struct{}

func (socSpecStore) Kind() policy.Kind { return policy.KindSOCThreshold }

func (socSpecStore) create(tx *gorm.DB, policyID string, spec policy.Spec) error {
	model, err := socModelOf(policyID, spec)
	if err != nil {
		return err
	}
	return tx.Create(model).Error
}

func (socSpecStore) update(tx *gorm.DB, policyID string, spec policy.Spec) error {
	model, err := socModelOf(policyID, spec)
	if err != nil {
		return err
	}
	result := tx.Model(&SOCThresholdSpecModel{}).
		Where("policy_id = ?", policyID).
		Updates(map[string]any{
			"min_soc":            model.MinSOC,
			"max_soc":            model.MaxSOC,
			"charge_power_kw":    model.ChargePowerKW,
			"discharge_power_kw": model.DischargePowerKW,
		})
	if result.Error != nil {
		return result.Error
	}
	if result.RowsAffected == 0 {
		return fmt.Errorf("policy %s is missing its soc spec", policyID)
	}
	return nil
}

func (socSpecStore) load(ctx context.Context, db *gorm.DB, policyID string) (policy.Spec, error) {
	var model SOCThresholdSpecModel
	err := db.WithContext(ctx).Where("policy_id = ?", policyID).First(&model).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, fmt.Errorf("policy %s is missing its soc spec", policyID)
	}
	if err != nil {
		return nil, err
	}
	return socSpecOf(model), nil
}

func (socSpecStore) loadBatch(ctx context.Context, db *gorm.DB, policyIDs []string) (map[string]policy.Spec, error) {
	var models []SOCThresholdSpecModel
	if err := db.WithContext(ctx).Where("policy_id IN ?", policyIDs).Find(&models).Error; err != nil {
		return nil, err
	}
	out := make(map[string]policy.Spec, len(models))
	for _, model := range models {
		out[model.PolicyID] = socSpecOf(model)
	}
	return out, nil
}

func socModelOf(policyID string, spec policy.Spec) (*SOCThresholdSpecModel, error) {
	soc, ok := spec.(*policy.SOCThresholdSpec)
	if !ok {
		return nil, fmt.Errorf("postgres: spec for policy %s is not a SOC threshold spec", policyID)
	}
	return &SOCThresholdSpecModel{
		PolicyID:         policyID,
		MinSOC:           soc.MinSOC,
		MaxSOC:           soc.MaxSOC,
		ChargePowerKW:    soc.ChargePowerKW,
		DischargePowerKW: soc.DischargePowerKW,
	}, nil
}

func socSpecOf(model SOCThresholdSpecModel) *policy.SOCThresholdSpec {
	return &policy.SOCThresholdSpec{
		MinSOC:           model.MinSOC,
		MaxSOC:           model.MaxSOC,
		ChargePowerKW:    model.ChargePowerKW,
		DischargePowerKW: model.DischargePowerKW,
	}
}
