package migrations_test

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/nandini7486/fincore/backend/internal/testutil/testdb"
	"github.com/nandini7486/fincore/backend/migrations"
)

// Two deploys (or several replicas each running "migrate up" on start) can
// race on an empty database. Every runner must succeed, and every migration
// must be applied exactly once.
func TestConcurrentMigrateUp(t *testing.T) {
	const runners = 4
	for round := 0; round < 3; round++ {
		dsn := testdb.NewEmpty(t)
		ctx := context.Background()
		start := make(chan struct{})
		errs := make([]error, runners)
		var wg sync.WaitGroup
		for i := 0; i < runners; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				db, err := sql.Open("pgx", dsn)
				if err != nil {
					errs[i] = err
					return
				}
				defer db.Close()
				p, err := migrations.NewProvider(db)
				if err != nil {
					errs[i] = err
					return
				}
				<-start
				_, errs[i] = p.Up(ctx)
			}()
		}
		close(start)
		wg.Wait()
		for i, err := range errs {
			if err != nil {
				t.Fatalf("round %d: runner %d failed: %v", round, i, err)
			}
		}

		db, err := sql.Open("pgx", dsn)
		if err != nil {
			t.Fatal(err)
		}
		var applied, distinct, treasuries int
		if err := db.QueryRowContext(ctx, `SELECT count(*), count(DISTINCT version_id) FROM goose_db_version WHERE version_id > 0 AND is_applied`).Scan(&applied, &distinct); err != nil {
			t.Fatal(err)
		}
		if err := db.QueryRowContext(ctx, `SELECT count(*) FROM accounts WHERE type = 'TREASURY'`).Scan(&treasuries); err != nil {
			t.Fatal(err)
		}
		db.Close()
		if applied != distinct || treasuries != 1 {
			t.Fatalf("round %d: %d applications of %d migrations, %d treasuries; want each once", round, applied, distinct, treasuries)
		}
	}
}

// Roles are cluster-wide. Databases migrating at the same moment (parallel
// test packages on a fresh CI server, or two environments on one cluster)
// all run the "create the role if missing" block at once; every one must
// succeed. Each migration's block is run concurrently for a fresh role name.
func TestRoleCreationIsSafeUnderConcurrency(t *testing.T) {
	admin := os.Getenv(testdb.EnvVar)
	if admin == "" {
		t.Skip("no test database")
	}
	ctx := context.Background()
	for _, file := range []string{"00008_create_app_role_grants.sql", "00012_ai_readonly_role.sql"} {
		src, err := migrations.FS.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		block := regexp.MustCompile(`(?s)DO \$\$.*?\$\$;`).FindString(string(src))
		oldRole := regexp.MustCompile(`CREATE ROLE (\w+) NOLOGIN`).FindStringSubmatch(block)[1]
		role := fmt.Sprintf("fincore_race_%d", time.Now().UnixNano())
		block = strings.ReplaceAll(block, oldRole, role)
		t.Cleanup(func() {
			c, err := pgx.Connect(ctx, admin)
			if err == nil {
				_, _ = c.Exec(ctx, `DROP ROLE IF EXISTS `+role)
				_ = c.Close(ctx)
			}
		})

		const runners = 8
		conns := make([]*pgx.Conn, runners)
		for i := range conns {
			if conns[i], err = pgx.Connect(ctx, admin); err != nil {
				t.Fatal(err)
			}
			defer conns[i].Close(ctx)
		}
		start := make(chan struct{})
		errs := make([]error, runners)
		var wg sync.WaitGroup
		for i := range conns {
			wg.Add(1)
			go func() {
				defer wg.Done()
				<-start
				_, errs[i] = conns[i].Exec(ctx, block)
			}()
		}
		close(start)
		wg.Wait()
		for i, err := range errs {
			if err != nil {
				t.Errorf("%s: runner %d: %v", file, i, err)
			}
		}
	}
}
