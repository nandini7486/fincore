package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"sort"
	"time"

	"github.com/nandini7486/fincore/backend/internal/synthetic"
)

// labelsFile is the ground truth written by -labels (ADR 0012).
type labelsFile struct {
	Seed      uint64        `json:"seed"`
	Users     int           `json:"users"`
	Days      int           `json:"days"`
	Start     time.Time     `json:"start"`
	End       time.Time     `json:"end"`
	Anomalies bool          `json:"anomalies"`
	Digest    string        `json:"digest"`
	Labels    []labelRecord `json:"labels"`
}

type labelRecord struct {
	PaymentID string    `json:"payment_id"`
	AccountID string    `json:"account_id"`
	Kind      string    `json:"kind"`
	At        time.Time `json:"at"`
}

// seedSynthetic generates a seeded, back-dated history and loads it into
// an empty database (or, with -dry-run, only prints what it would load).
func seedSynthetic(args []string, now time.Time) error {
	fs := flag.NewFlagSet("seed synthetic", flag.ContinueOnError)
	seed := fs.Uint64("seed", 1, "random seed: the same seed and flags give the same data")
	users := fs.Int("users", 200, fmt.Sprintf("number of users (2-%d)", synthetic.MaxUsers))
	days := fs.Int("days", 120, fmt.Sprintf("days of history (1-%d)", synthetic.MaxDays))
	endFlag := fs.String("end", "", "end of the history, RFC 3339 or YYYY-MM-DD (UTC); default: today 00:00 UTC")
	anomalies := fs.Bool("anomalies", true, "inject labelled anomalies")
	labels := fs.String("labels", "", "write the anomaly labels (ground truth) to this JSON file")
	dryRun := fs.Bool("dry-run", false, "generate and print a summary; do not touch the database")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() > 0 {
		return fmt.Errorf("unexpected argument %q", fs.Arg(0))
	}
	end := now.UTC().Truncate(24 * time.Hour)
	if *endFlag != "" {
		var err error
		if end, err = time.Parse(time.RFC3339Nano, *endFlag); err != nil {
			if end, err = time.Parse(time.DateOnly, *endFlag); err != nil {
				return fmt.Errorf("-end: want RFC 3339 or YYYY-MM-DD, got %q", *endFlag)
			}
		}
	}
	cfg := synthetic.Config{Seed: *seed, Users: *users, Days: *days, End: end.UTC(), Anomalies: *anomalies}
	if err := cfg.Validate(now); err != nil {
		return err
	}
	plan, err := synthetic.Generate(cfg)
	if err != nil {
		return err
	}
	printPlan(plan)

	if !*dryRun {
		ctx := context.Background()
		pool, err := openPool(ctx)
		if err != nil {
			return err
		}
		defer pool.Close()
		w, err := synthetic.Write(ctx, pool, plan, now)
		if err != nil {
			return err
		}
		fmt.Printf("Loaded %d users, %d accounts, %d payments, %d ledger entries.\n", w.Users, w.Accounts, w.Payments, w.LedgerEntries)
		fmt.Println("Reconciliation inside the load: OK, the books balance.")
	}
	if *labels != "" {
		if err := writeLabels(*labels, plan); err != nil {
			return err
		}
		fmt.Printf("Wrote %d labels to %s\n", len(plan.Labels), *labels)
	}
	return nil
}

func printPlan(p *synthetic.Plan) {
	reasons := map[string]int{}
	var topups, failed int
	for _, x := range p.Payments {
		if x.Type == "TOPUP" {
			topups++
		}
		if x.Status == "FAILED" {
			failed++
			reasons[x.FailureReason]++
		}
	}
	kinds := map[string]int{}
	for _, l := range p.Labels {
		kinds[l.Kind]++
	}
	c := p.Config
	fmt.Printf("Synthetic history: seed %d, %d users, %d days, %s to %s (UTC)\n", c.Seed, c.Users, c.Days,
		p.Start.Format(time.RFC3339), c.End.Format(time.RFC3339))
	fmt.Printf("  %d accounts (%d frozen), %d payments (%d top-ups, %d transfers), %d FAILED\n",
		len(p.Accounts), len(p.StatusChanges), len(p.Payments), topups, len(p.Payments)-topups, failed)
	for _, r := range sortedKeys(reasons) {
		fmt.Printf("    %-20s %d\n", r, reasons[r])
	}
	fmt.Printf("  %d anomaly labels\n", len(p.Labels))
	for _, k := range sortedKeys(kinds) {
		fmt.Printf("    %-20s %d\n", k, kinds[k])
	}
	fmt.Printf("  digest %s\n", p.Digest())
}

func sortedKeys(m map[string]int) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

func writeLabels(path string, p *synthetic.Plan) error {
	c := p.Config
	out := labelsFile{Seed: c.Seed, Users: c.Users, Days: c.Days, Start: p.Start, End: c.End,
		Anomalies: c.Anomalies, Digest: p.Digest(), Labels: []labelRecord{}}
	for _, l := range p.Labels {
		out.Labels = append(out.Labels, labelRecord{PaymentID: l.PaymentID.String(), AccountID: l.AccountID.String(), Kind: l.Kind, At: l.At})
	}
	b, err := json.MarshalIndent(out, "", "  ")
	if err != nil {
		return err
	}
	if err := os.WriteFile(path, append(b, '\n'), 0o644); err != nil {
		return errors.Join(errors.New("write labels"), err)
	}
	return nil
}
