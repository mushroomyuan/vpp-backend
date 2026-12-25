package timescaledb

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5/pgxpool"
)

// ApplySchema creates the telemetry hypertable and index if they do not yet
// exist, drops the retired unused telemetry_15m continuous aggregate if
// present, and configures an optional chunk retention policy. Safe to call on
// every service startup (all statements are idempotent).
//
// A pre-existing table that still uses metric_name is dropped and recreated.
// There is no production history to preserve and no dual-write.
func ApplySchema(ctx context.Context, pool *pgxpool.Pool, retentionDays int) error {
	if err := dropLegacyMetricNameSchema(ctx, pool); err != nil {
		return err
	}
	// Clean up retired unused continuous aggregate from earlier revisions.
	_, _ = pool.Exec(ctx, `SELECT remove_continuous_aggregate_policy('telemetry_15m', if_exists => TRUE)`)
	_, _ = pool.Exec(ctx, `DROP MATERIALIZED VIEW IF EXISTS telemetry_15m CASCADE`)

	statements := []struct {
		name string
		sql  string
	}{
		{
			"create telemetry_records table",
			`CREATE TABLE IF NOT EXISTS telemetry_records (
				ts          TIMESTAMPTZ      NOT NULL,
				tenant_id   TEXT             NOT NULL,
				cu_code     TEXT             NOT NULL,
				metric_id   TEXT             NOT NULL,
				metric_type TEXT             NOT NULL,
				value       DOUBLE PRECISION NOT NULL,
				CONSTRAINT telemetry_records_pkey
					PRIMARY KEY (ts, tenant_id, cu_code, metric_id)
			)`,
		},
		{
			"convert to hypertable",
			// chunk_time_interval = 1 day is a good default for 400 points/sec.
			// Increase to 1 week for lower-frequency deployments.
			`SELECT create_hypertable(
				'telemetry_records', 'ts',
				chunk_time_interval => INTERVAL '1 day',
				if_not_exists => TRUE
			)`,
		},
		{
			"create retention index on cu_code",
			// Speeds up the most common query pattern: tenant + CU + time range.
			`CREATE INDEX IF NOT EXISTS idx_telemetry_cu
				ON telemetry_records (tenant_id, cu_code, ts DESC)`,
		},
	}

	if retentionDays > 0 {
		statements = append(statements, struct {
			name string
			sql  string
		}{
			"add retention policy",
			fmt.Sprintf(`SELECT add_retention_policy(
				'telemetry_records',
				drop_after => INTERVAL '%d days',
				if_not_exists => TRUE
			)`, retentionDays),
		})
	}

	for _, s := range statements {
		if _, err := pool.Exec(ctx, s.sql); err != nil {
			return fmt.Errorf("timescaledb schema [%s]: %w", s.name, err)
		}
	}
	return nil
}

func dropLegacyMetricNameSchema(ctx context.Context, pool *pgxpool.Pool) error {
	var legacy bool
	err := pool.QueryRow(ctx, `
		SELECT EXISTS (
			SELECT 1
			FROM information_schema.columns
			WHERE table_schema = 'public'
			  AND table_name = 'telemetry_records'
			  AND column_name = 'metric_name'
		)`).Scan(&legacy)
	if err != nil {
		return fmt.Errorf("timescaledb schema [detect legacy metric_name]: %w", err)
	}
	if !legacy {
		return nil
	}
	// Policy removal errors when the view is already gone; the drops below are authoritative.
	_, _ = pool.Exec(ctx, `SELECT remove_continuous_aggregate_policy('telemetry_15m', if_exists => TRUE)`)
	if _, err := pool.Exec(ctx, `DROP MATERIALIZED VIEW IF EXISTS telemetry_15m CASCADE`); err != nil {
		return fmt.Errorf("timescaledb schema [drop legacy telemetry_15m]: %w", err)
	}
	if _, err := pool.Exec(ctx, `DROP TABLE IF EXISTS telemetry_records CASCADE`); err != nil {
		return fmt.Errorf("timescaledb schema [drop legacy telemetry_records]: %w", err)
	}
	return nil
}
