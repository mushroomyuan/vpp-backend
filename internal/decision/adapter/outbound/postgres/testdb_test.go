package postgres

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"github.com/testcontainers/testcontainers-go"
	tcpostgres "github.com/testcontainers/testcontainers-go/modules/postgres"
	"gorm.io/gorm"

	platformpostgres "github.com/mushroomyuan/vpp-backend/platform/postgres"
)

// testGormDB is a real Postgres shared by every test in this package.
// Repository tests assert database behaviour (transactions, unique indexes,
// row locking, foreign keys); running them on in-memory sqlite produced false
// failures and hid schema features sqlite lacks, so they run against the same
// Postgres 16 image and the same migration files as production.
var testGormDB *gorm.DB

// allTables lists every table the decision migrations create. Order does not
// matter: TRUNCATE ... CASCADE follows foreign keys.
var allTables = []string{
	"decision_objectives",
	"decision_power_objectives",
	"decision_plans",
	"decision_plan_steps",
	"decision_planned_commands",
	"decision_plan_executions",
	"decision_policy_cooldowns",
	"decision_outbox",
	"decision_policies",
	"decision_soc_threshold_specs",
}

func TestMain(m *testing.M) {
	ctx := context.Background()
	container, err := tcpostgres.Run(ctx, "postgres:16-alpine",
		tcpostgres.WithDatabase("decision"),
		tcpostgres.WithUsername("postgres"),
		tcpostgres.WithPassword("postgres123"),
		tcpostgres.WithInitScripts(migrationScripts()...),
		tcpostgres.BasicWaitStrategies(),
	)
	if err != nil {
		fmt.Fprintln(os.Stderr, "start postgres container:", err)
		os.Exit(1)
	}
	dsn, err := container.ConnectionString(ctx, "sslmode=disable")
	if err != nil {
		fmt.Fprintln(os.Stderr, "postgres connection string:", err)
		os.Exit(1)
	}
	testGormDB = platformpostgres.NewPostgres(platformpostgres.Config{DSN: dsn}).DB()

	code := m.Run()
	if err := testcontainers.TerminateContainer(container); err != nil {
		fmt.Fprintln(os.Stderr, "terminate postgres container:", err)
	}
	os.Exit(code)
}

// migrationScripts returns the production up-migrations in filename order.
// Scanning the directory keeps the test schema in sync automatically when a
// new migration is added.
func migrationScripts() []string {
	dir := filepath.Join("..", "..", "..", "..", "..", "migrations", "decision")
	entries, err := os.ReadDir(dir)
	if err != nil {
		panic(fmt.Errorf("read migrations dir: %w", err))
	}
	var scripts []string
	for _, entry := range entries {
		if strings.HasSuffix(entry.Name(), ".up.sql") {
			abs, err := filepath.Abs(filepath.Join(dir, entry.Name()))
			if err != nil {
				panic(err)
			}
			scripts = append(scripts, abs)
		}
	}
	sort.Strings(scripts)
	return scripts
}

// resetTables empties every decision table so each test starts from a clean
// database. Tests in this package run sequentially and share testGormDB.
func resetTables(t *testing.T) {
	t.Helper()
	if err := testGormDB.Exec("TRUNCATE " + strings.Join(allTables, ", ") + " CASCADE").Error; err != nil {
		t.Fatalf("truncate tables: %v", err)
	}
}
