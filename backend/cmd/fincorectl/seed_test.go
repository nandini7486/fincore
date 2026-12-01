package main

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/nandini7486/fincore/backend/internal/synthetic"
	"github.com/nandini7486/fincore/backend/internal/testutil/testdb"
)

var now = time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)

func TestSeedFlagsRefused(t *testing.T) {
	t.Setenv("DATABASE_URL", "postgres://nobody@127.0.0.1:1/none") // must never be reached
	for name, args := range map[string][]string{
		"future end":      {"-end", "2026-12-01", "-dry-run"},
		"bad end":         {"-end", "30/11/2026", "-dry-run"},
		"naive timestamp": {"-end", "2026-11-01T00:00:00", "-dry-run"},
		"zero users":      {"-users", "0", "-dry-run"},
		"too many days":   {"-days", "401", "-dry-run"},
		"negative seed":   {"-seed", "-1", "-dry-run"},
		"stray argument":  {"-dry-run", "extra"},
		"unknown flag":    {"-force"},
	} {
		t.Run(name, func(t *testing.T) {
			if err := seedSynthetic(args, now); err == nil {
				t.Fatalf("%v accepted", args)
			}
		})
	}
	if err := seedSynthetic([]string{"-end", "2026-12-01"}, now); !errors.Is(err, synthetic.ErrInvalidConfig) {
		t.Fatalf("future end: %v", err)
	}
}

// -dry-run never connects (DATABASE_URL points nowhere) and still writes
// the same labels a real load would.
func TestSeedDryRunWritesLabels(t *testing.T) {
	t.Setenv("DATABASE_URL", "postgres://nobody@127.0.0.1:1/none")
	path := filepath.Join(t.TempDir(), "labels.json")
	if err := seedSynthetic([]string{"-seed", "9", "-users", "60", "-days", "40", "-end", "2026-11-01", "-dry-run", "-labels", path}, now); err != nil {
		t.Fatal(err)
	}
	var f labelsFile
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(b, &f); err != nil {
		t.Fatal(err)
	}
	plan, _ := synthetic.Generate(synthetic.Config{Seed: 9, Users: 60, Days: 40, End: time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC), Anomalies: true})
	if f.Digest != plan.Digest() || len(f.Labels) != len(plan.Labels) || len(f.Labels) == 0 {
		t.Fatalf("labels file: digest %s (want %s), %d labels (want %d)", f.Digest, plan.Digest(), len(f.Labels), len(plan.Labels))
	}
	if f.Labels[0].PaymentID != plan.Labels[0].PaymentID.String() || !f.End.Equal(plan.Config.End) || !f.Start.Equal(plan.Start) {
		t.Fatalf("labels file content differs from the plan: %+v", f.Labels[0])
	}
}

func TestSeedLoadsAndRefusesASecondTime(t *testing.T) {
	d := testdb.New(t)
	t.Setenv("DATABASE_URL", d.DSN)
	args := []string{"-seed", "5", "-users", "30", "-days", "20", "-end", "2026-11-01T06:30:00Z"}
	if err := seedSynthetic(args, now); err != nil {
		t.Fatal(err)
	}
	var n int64
	if err := d.Owner.QueryRow(context.Background(), `SELECT count(*) FROM users WHERE email LIKE '%@synthetic.fincore.invalid'`).Scan(&n); err != nil || n != 31 {
		t.Fatalf("%d synthetic users (%v)", n, err)
	}
	if err := seedSynthetic(args, now); !errors.Is(err, synthetic.ErrNotEmpty) {
		t.Fatalf("second load: %v, want ErrNotEmpty", err)
	}
}
