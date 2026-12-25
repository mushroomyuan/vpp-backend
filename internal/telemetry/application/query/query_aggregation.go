package query

import (
	"context"
	"fmt"
	"time"

	"github.com/mushroomyuan/vpp-backend/platform/decorator"
	"github.com/mushroomyuan/vpp-backend/telemetry/application/types"
	"github.com/mushroomyuan/vpp-backend/telemetry/domain"
	"github.com/mushroomyuan/vpp-backend/telemetry/domain/model"
	"github.com/mushroomyuan/vpp-backend/telemetry/domain/port"
)

// maxAggregationBuckets caps the number of downsampled buckets a single query
// may produce, preventing OOM from tiny steps over wide time windows.
const maxAggregationBuckets = 10000

type QueryAggregation struct {
	TenantID  string
	CUCode    string
	MetricID  string
	StartTime time.Time
	EndTime   time.Time
	// Step is the downsampling window, e.g. time.Minute, 15*time.Minute.
	Step      time.Duration
	Functions []model.AggFunction
}

type QueryAggregationHandler = decorator.QueryHandler[QueryAggregation, []*model.AggregatedPoint]

type queryAggregationHandler struct {
	aggRepo port.AggregationRepository
}

func NewQueryAggregationHandler(
	aggRepo port.AggregationRepository,
	metricsClient decorator.MetricsClient,
	opts ...decorator.Option[QueryAggregation, []*model.AggregatedPoint],
) QueryAggregationHandler {
	if aggRepo == nil {
		panic("NewQueryAggregationHandler: aggRepo is required")
	}
	return decorator.ApplyQueryDecorators[QueryAggregation, []*model.AggregatedPoint](
		queryAggregationHandler{aggRepo: aggRepo},
		metricsClient,
		opts...,
	)
}

func (h queryAggregationHandler) Handle(ctx context.Context, q QueryAggregation) ([]*model.AggregatedPoint, error) {
	domainQuery := model.AggregationQuery{
		TenantID:  q.TenantID,
		CUCode:    q.CUCode,
		MetricID:  q.MetricID,
		StartTime: q.StartTime,
		EndTime:   q.EndTime,
		Step:      q.Step,
		Functions: q.Functions,
	}
	if err := domainQuery.Validate(); err != nil {
		return nil, err
	}
	// Apply the same 30-day window policy as raw-record queries.
	window := q.EndTime.Sub(q.StartTime)
	if window > maxQueryRange {
		return nil, fmt.Errorf("%w (requested: %v)", types.ErrQueryRangeExceeded, window)
	}
	if buckets := window / q.Step; buckets > maxAggregationBuckets {
		return nil, fmt.Errorf("%w: aggregation bucket count %d exceeds maximum %d", domain.ErrInvalidArgument, buckets, maxAggregationBuckets)
	}
	return h.aggRepo.Query(ctx, domainQuery)
}
