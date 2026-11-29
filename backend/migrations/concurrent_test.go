package migrations_test

import (
	"context"
	"database/sql"
	"sync"
	"testing"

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
