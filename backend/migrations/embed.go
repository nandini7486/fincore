// Package migrations holds FinCore's versioned SQL schema migrations and
// a small helper to apply them with goose.
package migrations

import (
	"database/sql"
	"embed"
	"fmt"

	"github.com/pressly/goose/v3"
	"github.com/pressly/goose/v3/lock"
)

//go:embed *.sql
var FS embed.FS

// NewProvider returns a goose provider for the embedded migrations.
//
// It holds a PostgreSQL advisory lock while migrating, so concurrent
// runners (two deploys, or replicas that migrate on start) queue instead of
// racing: without it, two runners on an empty database both try to create
// the same tables and one fails part-way. A waiting runner checks every
// second for up to 5 minutes.
func NewProvider(db *sql.DB) (*goose.Provider, error) {
	locker, err := lock.NewPostgresSessionLocker(lock.WithLockTimeout(1, 300))
	if err != nil {
		return nil, fmt.Errorf("create migration lock: %w", err)
	}
	p, err := goose.NewProvider(goose.DialectPostgres, db, FS, goose.WithSessionLocker(locker))
	if err != nil {
		return nil, fmt.Errorf("create migration provider: %w", err)
	}
	return p, nil
}
