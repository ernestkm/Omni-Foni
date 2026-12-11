package main

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"google.golang.org/grpc"

	cataloguepb "omnifoni/catalogue/gen/cataloguepb"
)

// fttxBillableSource is the narrow catalogue surface the rental run needs; the
// real client is cataloguepb.CatalogueClient.
type fttxBillableSource interface {
	ListFTTXBillables(ctx context.Context, in *cataloguepb.ListFTTXBillablesRequest, opts ...grpc.CallOption) (*cataloguepb.ListFTTXBillablesResponse, error)
}

// RunFTTXRentals turns active FTTx access lines into recurring invoice lines
// for one period. The synthetic call id makes the run idempotent, and the
// period ledger is updated in the same transaction as each new line so
// reconciliation stays exact.
func RunFTTXRentals(ctx context.Context, pool *pgxpool.Pool, src fttxBillableSource, period string) (int, error) {
	if err := validPeriod(period); err != nil {
		return 0, err
	}
	resp, err := src.ListFTTXBillables(ctx, &cataloguepb.ListFTTXBillablesRequest{Period: period})
	if err != nil {
		return 0, err
	}
	created := 0
	for _, b := range resp.GetBillables() {
		if b.GetAccountId() == "" || b.GetMonthlyRentalMinor() <= 0 {
			continue
		}
		callID := fmt.Sprintf("fttx-rental:%s:%s", b.GetAccessId(), period)
		tx, err := pool.Begin(ctx)
		if err != nil {
			return created, err
		}
		tag, err := tx.Exec(ctx,
			`INSERT INTO invoice_lines (call_id, account_id, period, charged_seconds, amount_minor, rate_per_sec)
			 VALUES ($1, $2, $3, 0, $4, $5::numeric)
			 ON CONFLICT (call_id) DO NOTHING`,
			callID, b.GetAccountId(), period, b.GetMonthlyRentalMinor(), b.GetMonthlyRentalMinor())
		if err != nil {
			_ = tx.Rollback(ctx)
			return created, err
		}
		if tag.RowsAffected() == 1 {
			if _, err := tx.Exec(ctx,
				`INSERT INTO cdr_period_totals (period, cdr_count, amount_sum)
				 VALUES ($1, 1, $2)
				 ON CONFLICT (period) DO UPDATE
				 SET cdr_count = cdr_period_totals.cdr_count + 1,
				     amount_sum = cdr_period_totals.amount_sum + EXCLUDED.amount_sum`,
				period, b.GetMonthlyRentalMinor()); err != nil {
				_ = tx.Rollback(ctx)
				return created, err
			}
			created++
		}
		if err := tx.Commit(ctx); err != nil {
			return created, err
		}
	}
	return created, nil
}

// RunFTTXRentalTicker bills the current period on a cadence. Disabled by an
// empty/zero BILLING_FTTX_RENTAL_INTERVAL.
func RunFTTXRentalTicker(ctx context.Context, pool *pgxpool.Pool, src fttxBillableSource, interval time.Duration) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			period := time.Now().UTC().Format("2006-01")
			created, err := RunFTTXRentals(ctx, pool, src, period)
			if err != nil {
				slog.ErrorContext(ctx, "fttx rental run failed", "period", period, "err", err)
				continue
			}
			if created > 0 {
				slog.InfoContext(ctx, "fttx rentals billed", "period", period, "created", created)
			}
		}
	}
}

func (a *httpAPI) runFTTXRentals(w http.ResponseWriter, r *http.Request) {
	if !a.authorize(w, r) {
		return
	}
	if a.fttx == nil {
		http.Error(w, "fttx billing unavailable", http.StatusServiceUnavailable)
		return
	}
	period := r.URL.Query().Get("period")
	if period == "" {
		period = time.Now().UTC().Format("2006-01")
	}
	created, err := RunFTTXRentals(r.Context(), a.server.pool, a.fttx, period)
	if err != nil {
		slog.ErrorContext(r.Context(), "fttx rental run failed", "period", period, "err", err)
		writeGRPCErr(w, err)
		return
	}
	writeJSONPB(w, http.StatusOK, map[string]any{"period": period, "created": created})
}
