package model

import (
	"fmt"
	"time"

	"github.com/mushroomyuan/vpp-backend/telemetry/domain"
)

// QueryCondition 时序数据查询条件（领域值对象）
type QueryCondition struct {
	TenantID  string
	CUCode    string
	MetricID  string
	StartTime time.Time
	EndTime   time.Time
}

// NewQueryCondition 领域工厂函数
func NewQueryCondition(tenantID, cuCode, metricID string, start, end time.Time) QueryCondition {
	return QueryCondition{
		TenantID:  tenantID,
		CUCode:    cuCode,
		MetricID:  metricID,
		StartTime: start,
		EndTime:   end,
	}
}

// Validate 领域能力：校验查询条件的结构性约束。
// 查询时间窗口的上限（30 天）是部署策略，属于应用层关注点，不在此处强制。
func (q QueryCondition) Validate() error {
	if q.TenantID == "" || q.CUCode == "" {
		return fmt.Errorf("domain_err: %w: query condition must specify tenant_id and cu_code", domain.ErrInvalidArgument)
	}
	if q.MetricID != "" {
		if err := RequireNumericMetricID(q.MetricID); err != nil {
			return err
		}
	}
	if q.StartTime.IsZero() || q.EndTime.IsZero() {
		return fmt.Errorf("domain_err: %w: query time range cannot be zero", domain.ErrInvalidArgument)
	}
	if q.StartTime.After(q.EndTime) {
		return fmt.Errorf("domain_err: %w: start_time cannot be after end_time", domain.ErrInvalidArgument)
	}
	return nil
}
