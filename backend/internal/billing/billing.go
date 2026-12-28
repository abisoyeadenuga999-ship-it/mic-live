package billing

import (
	"context"
	"database/sql"
	"fmt"
	"time"
)

type RecomputeResult struct {
	RowsUpdated int64     `json:"rows_updated"`
	ComputedAt  time.Time `json:"computed_at"`
}

// RecomputeOpenTotals recomputes all non-finalized period rows in billing_totals using pure set-based
// PostgreSQL numeric(20,8) math:
//   - Rule 4: Each event is priced with the latest billing_rates row where effective_date <= event.timestamp
//     (site-specific rate override wins over account-wide rate).
//   - Rule 5: storage_snapshot events are time-weighted across the period rather than summed.
//   - Shared-site split: When multiple customer_ids share a site in a period, the site's cloud_cost splits
//     proportionally by each customer's usage_charges share (falling back to raw quantity share when rates are 0).
//   - Rule 10: Any (site_id, period_start) that already has status = 'final' is strictly untouched.
func RecomputeOpenTotals(ctx context.Context, db *sql.DB, filterUserID string) (*RecomputeResult, error) {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()

	if _, err := tx.ExecContext(ctx, `SET LOCAL TIME ZONE 'UTC'`); err != nil {
		return nil, err
	}
	if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(424243)`); err != nil {
		return nil, err
	}

	nowUTC := time.Now().UTC()

	// 1. Delete existing 'open' rows for non-finalized periods of the target user(s) before set-based re-insert.
	_, err = tx.ExecContext(ctx, `
		DELETE FROM billing_totals bt
		USING sites s
		WHERE bt.site_id = s.id
		  AND ($1 = '' OR s.user_id::text = $1)
		  AND bt.status = 'open'
		  AND NOT EXISTS (
		      SELECT 1 FROM billing_totals f
		      WHERE f.site_id = bt.site_id
		        AND f.period_start = bt.period_start
		        AND f.status = 'final'
		  )
	`, filterUserID)
	if err != nil {
		return nil, fmt.Errorf("clear open totals: %w", err)
	}

	// 2. Single set-based INSERT computing priced usage, category breakdown, proportional cloud_cost, and margin.
	res, err := tx.ExecContext(ctx, `
		WITH target_sites AS (
			SELECT id AS site_id, user_id
			FROM sites
			WHERE ($1 = '' OR user_id::text = $1)
		),
		candidate_periods AS (
			SELECT site_id, date_trunc('month', $2::timestamptz) AS period_start FROM target_sites
			UNION
			SELECT e.site_id, date_trunc('month', e.billing_timestamp)
			FROM usage_events e JOIN target_sites ts ON ts.site_id = e.site_id
			UNION
			SELECT c.site_id, date_trunc('month', c.usage_start)
			FROM cloud_costs c JOIN target_sites ts ON ts.site_id = c.site_id
			WHERE c.site_id IS NOT NULL
		),
		open_periods AS (
			SELECT cp.site_id, ts.user_id, cp.period_start, (cp.period_start + interval '1 month') AS period_end
			FROM candidate_periods cp
			JOIN target_sites ts ON ts.site_id = cp.site_id
			WHERE NOT EXISTS (
				SELECT 1 FROM billing_totals f
				WHERE f.site_id = cp.site_id
				  AND f.period_start = cp.period_start
				  AND f.status = 'final'
			)
		),
		-- Additive events priced individually at effective_date <= original event.timestamp (Rule 4 & Rule 10)
		additive_cat AS (
			SELECT op.site_id,
			       e.customer_id,
			       op.period_start,
			       e.event_type,
			       SUM(e.amount)::numeric(20,8) AS raw_qty,
			       SUM(e.amount * COALESCE(rt.rate_per_unit, 0))::numeric(20,8) AS charge_usd
			FROM open_periods op
			JOIN usage_events e
			  ON e.site_id = op.site_id
			 AND e.billing_timestamp >= op.period_start
			 AND e.billing_timestamp < op.period_end
			 AND e.event_type <> 'storage_snapshot'
			LEFT JOIN LATERAL (
				SELECT r.rate_per_unit
				FROM billing_rates r
				WHERE r.user_id = op.user_id
				  AND (r.site_id = op.site_id OR r.site_id IS NULL)
				  AND r.event_type = e.event_type
				  AND r.effective_date <= e.timestamp
				ORDER BY (r.site_id IS NOT NULL) DESC, r.effective_date DESC, r.created_at DESC
				LIMIT 1
			) rt ON true
			GROUP BY op.site_id, e.customer_id, op.period_start, e.event_type
		),
		-- Storage snapshots: time-weighted average GB * rate at snapshot timestamp across the period (Rule 5)
		storage_weighted AS (
			SELECT op.site_id,
			       e.customer_id,
			       op.period_start,
			       e.amount,
			       COALESCE(rt.rate_per_unit, 0) AS rate_per_unit,
			       GREATEST(
			           EXTRACT(EPOCH FROM (
			               COALESCE(
			                   LEAD(e.billing_timestamp) OVER (
			                       PARTITION BY op.site_id, e.customer_id, op.period_start
			                       ORDER BY e.billing_timestamp, e.received_at
			                   ),
			                   LEAST(op.period_end, GREATEST($2::timestamptz, e.billing_timestamp + interval '1 second'))
			               ) - e.billing_timestamp
			           )),
			           1
			       ) AS weight_sec
			FROM open_periods op
			JOIN usage_events e
			  ON e.site_id = op.site_id
			 AND e.billing_timestamp >= op.period_start
			 AND e.billing_timestamp < op.period_end
			 AND e.event_type = 'storage_snapshot'
			LEFT JOIN LATERAL (
				SELECT r.rate_per_unit
				FROM billing_rates r
				WHERE r.user_id = op.user_id
				  AND (r.site_id = op.site_id OR r.site_id IS NULL)
				  AND r.event_type = 'storage_snapshot'
				  AND r.effective_date <= e.timestamp
				ORDER BY (r.site_id IS NOT NULL) DESC, r.effective_date DESC, r.created_at DESC
				LIMIT 1
			) rt ON true
		),
		storage_cat AS (
			SELECT site_id,
			       customer_id,
			       period_start,
			       'storage_snapshot'::text AS event_type,
			       (SUM(amount * weight_sec) / SUM(weight_sec))::numeric(20,8) AS raw_qty,
			       (SUM(amount * rate_per_unit * weight_sec) / SUM(weight_sec))::numeric(20,8) AS charge_usd
			FROM storage_weighted
			GROUP BY site_id, customer_id, period_start
		),
		all_cat AS (
			SELECT * FROM additive_cat
			UNION ALL
			SELECT * FROM storage_cat
		),
		usage_by_bucket AS (
			SELECT site_id,
			       customer_id,
			       period_start,
			       SUM(charge_usd)::numeric(20,8) AS usage_charges,
			       SUM(raw_qty)::numeric(20,8) AS total_raw_qty,
			       jsonb_object_agg(event_type, to_char(charge_usd, 'FM999999999990.00000000')) AS breakdown
			FROM all_cat
			GROUP BY site_id, customer_id, period_start
		),
		-- Ensure sites with cloud_costs (or current month) but zero usage events still get a (customer_id = NULL) row
		buckets AS (
			SELECT op.site_id,
			       op.user_id,
			       ub.customer_id,
			       op.period_start,
			       op.period_end,
			       ub.usage_charges,
			       ub.total_raw_qty,
			       ub.breakdown
			FROM open_periods op
			JOIN usage_by_bucket ub ON ub.site_id = op.site_id AND ub.period_start = op.period_start
			UNION ALL
			SELECT op.site_id,
			       op.user_id,
			       NULL::uuid AS customer_id,
			       op.period_start,
			       op.period_end,
			       0::numeric(20,8) AS usage_charges,
			       0::numeric(20,8) AS total_raw_qty,
			       '{}'::jsonb AS breakdown
			FROM open_periods op
			WHERE NOT EXISTS (
				SELECT 1 FROM usage_by_bucket ub
				WHERE ub.site_id = op.site_id AND ub.period_start = op.period_start
			)
		),
		site_period_cloud AS (
			SELECT op.site_id,
			       op.period_start,
			       COALESCE(SUM(c.cost_usd), 0)::numeric(20,8) AS site_cloud_cost
			FROM open_periods op
			LEFT JOIN cloud_costs c
			       ON c.site_id = op.site_id
			      AND c.usage_start >= op.period_start
			      AND c.usage_start < op.period_end
			GROUP BY op.site_id, op.period_start
		),
		weighted_buckets AS (
			SELECT b.site_id,
			       b.user_id,
			       b.customer_id,
			       b.period_start,
			       b.period_end,
			       b.usage_charges,
			       b.breakdown,
			       spc.site_cloud_cost,
			       SUM(b.usage_charges) OVER (PARTITION BY b.site_id, b.period_start) AS site_charges_sum,
			       SUM(b.total_raw_qty) OVER (PARTITION BY b.site_id, b.period_start) AS site_qty_sum,
			       COUNT(*) OVER (PARTITION BY b.site_id, b.period_start) AS bucket_cnt,
			       b.total_raw_qty
			FROM buckets b
			JOIN site_period_cloud spc ON spc.site_id = b.site_id AND spc.period_start = b.period_start
		),
		allocated AS (
			SELECT wb.site_id,
			       wb.user_id,
			       wb.customer_id,
			       wb.period_start,
			       wb.period_end,
			       wb.usage_charges,
			       (CASE
			           WHEN wb.bucket_cnt <= 1 THEN wb.site_cloud_cost
			           WHEN wb.site_charges_sum > 0 THEN (wb.site_cloud_cost * wb.usage_charges / wb.site_charges_sum)
			           WHEN wb.site_qty_sum > 0 THEN (wb.site_cloud_cost * wb.total_raw_qty / wb.site_qty_sum)
			           ELSE (wb.site_cloud_cost / wb.bucket_cnt)
			       END)::numeric(20,8) AS allocated_cloud_cost,
			       wb.breakdown
			FROM weighted_buckets wb
		),
		freshness AS (
			SELECT ts.user_id,
			       (SELECT MAX(cost_as_of) FROM integrations i WHERE i.user_id = ts.user_id AND i.status <> 'revoked') AS cost_as_of
			FROM (SELECT DISTINCT user_id FROM target_sites) ts
		)
		INSERT INTO billing_totals (
			site_id, customer_id, period_start, period_end,
			usage_charges, cloud_cost, margin, breakdown,
			usage_as_of, cost_as_of, status, currency
		)
		SELECT a.site_id,
		       a.customer_id,
		       a.period_start,
		       a.period_end,
		       a.usage_charges,
		       a.allocated_cloud_cost,
		       (a.usage_charges - a.allocated_cloud_cost)::numeric(20,8) AS margin,
		       a.breakdown,
		       $2::timestamptz,
		       f.cost_as_of,
		       'open',
		       'USD'
		FROM allocated a
		LEFT JOIN freshness f ON f.user_id = a.user_id
	`, filterUserID, nowUTC)
	if err != nil {
		return nil, fmt.Errorf("recompute billing_totals: %w", err)
	}

	rows, _ := res.RowsAffected()
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return &RecomputeResult{RowsUpdated: rows, ComputedAt: nowUTC}, nil
}

// FinalizePeriod recomputes the target site/month one final time and locks status = 'final'.
// Any subsequent event carrying a timestamp inside this finalized period automatically rolls into
// the next open period via billing_timestamp = received_at (Rule 10).
func FinalizePeriod(ctx context.Context, db *sql.DB, userID, siteID string, periodStart time.Time) (int64, error) {
	pStart := time.Date(periodStart.UTC().Year(), periodStart.UTC().Month(), 1, 0, 0, 0, 0, time.UTC)
	pEnd := pStart.AddDate(0, 1, 0)

	var owned bool
	if err := db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM sites WHERE id = $1 AND user_id = $2)`, siteID, userID).Scan(&owned); err != nil || !owned {
		return 0, fmt.Errorf("site not found")
	}

	if _, err := RecomputeOpenTotals(ctx, db, userID); err != nil {
		return 0, err
	}

	// Ensure at least one open row exists for (siteID, pStart) even if an older empty month is closed explicitly
	_, _ = db.ExecContext(ctx, `
		INSERT INTO billing_totals (site_id, customer_id, period_start, period_end, status, currency, usage_as_of)
		SELECT $1, NULL, $2, $3, 'open', 'USD', now()
		WHERE NOT EXISTS (
			SELECT 1 FROM billing_totals WHERE site_id = $1 AND period_start = $2
		)
	`, siteID, pStart, pEnd)

	res, err := db.ExecContext(ctx, `
		UPDATE billing_totals
		SET status = 'final'
		WHERE site_id = $1 AND period_start = $2 AND status = 'open'
	`, siteID, pStart)
	if err != nil {
		return 0, err
	}
	n, _ := res.RowsAffected()
	return n, nil
}

// RunRetentionCleanup deletes expired raw usage_events (Rule 9), prunes refresh_snapshots older than 30 days,
// and prunes hourly usage_rollups older than 13 months across all accounts (background scheduler).
func RunRetentionCleanup(ctx context.Context, db *sql.DB) (int64, error) {
	return RunRetentionCleanupForUser(ctx, db, "")
}

// RunRetentionCleanupForUser enforces Rule 9 retention scoped to one user when filterUserID != "" (BUG-2).
func RunRetentionCleanupForUser(ctx context.Context, db *sql.DB, filterUserID string) (int64, error) {
	res, err := db.ExecContext(ctx, `
		DELETE FROM usage_events e
		USING sites s, users u
		WHERE e.site_id = s.id
		  AND s.user_id = u.id
		  AND ($1 = '' OR u.id::text = $1)
		  AND e.rolled_up_at IS NOT NULL
		  AND e.rolled_up_at < now() - (u.raw_retention_days * interval '1 day')
		  AND EXISTS (
		      SELECT 1 FROM billing_totals bt
		      WHERE bt.site_id = e.site_id
		        AND bt.period_start <= e.billing_timestamp
		        AND bt.period_end > e.billing_timestamp
		  )
		  AND NOT EXISTS (
		      SELECT 1 FROM billing_totals bt
		      WHERE bt.site_id = e.site_id
		        AND bt.period_start <= e.billing_timestamp
		        AND bt.period_end > e.billing_timestamp
		        AND bt.status <> 'final'
		  )
	`, filterUserID)
	if err != nil {
		return 0, err
	}
	n, _ := res.RowsAffected()

	// v4 retention: keep refresh_snapshots for 30 days and hourly rollups for 13 months
	if filterUserID != "" {
		_, _ = db.ExecContext(ctx, `DELETE FROM refresh_snapshots WHERE user_id = $1 AND taken_at < now() - interval '30 days'`, filterUserID)
		_, _ = db.ExecContext(ctx, `
			DELETE FROM usage_rollups r
			USING sites s
			WHERE r.site_id = s.id
			  AND s.user_id = $1
			  AND r.granularity = 'hour'
			  AND r.bucket_start < now() - interval '13 months'
		`, filterUserID)
	} else {
		_, _ = db.ExecContext(ctx, `DELETE FROM refresh_snapshots WHERE taken_at < now() - interval '30 days'`)
		_, _ = db.ExecContext(ctx, `DELETE FROM usage_rollups WHERE granularity = 'hour' AND bucket_start < now() - interval '13 months'`)
		// TB-6: Prune expired sessions, abandoned signup/reset OTP rows, old acknowledged alerts, and >400d visitor rows.
		_, _ = db.ExecContext(ctx, `DELETE FROM sessions WHERE expires_at < now()`)
		_, _ = db.ExecContext(ctx, `DELETE FROM signup_verifications WHERE expires_at < now() - interval '1 day'`)
		_, _ = db.ExecContext(ctx, `DELETE FROM password_resets WHERE expires_at < now() - interval '1 day'`)
		_, _ = db.ExecContext(ctx, `DELETE FROM budget_alerts WHERE acknowledged_at IS NOT NULL AND acknowledged_at < now() - interval '180 days'`)
		_, _ = db.ExecContext(ctx, `DELETE FROM site_visitors WHERE day_utc < (now() AT TIME ZONE 'UTC')::date - 400`)
	}

	return n, nil
}

// SnapshotResult reports how many site + unallocated rows were captured into refresh_snapshots.
type SnapshotResult struct {
	RowsInserted int64     `json:"rows_inserted"`
	TakenAt      time.Time `json:"taken_at"`
	PeriodStart  time.Time `json:"period_start"`
}

// CaptureRefreshSnapshots writes one refresh_snapshots row per registered site plus one row with
// site_id = NULL for unallocated cloud spend for the current UTC month, using set-based numeric(20,8) SQL.
func CaptureRefreshSnapshots(ctx context.Context, db *sql.DB, userID string, takenAt time.Time) (*SnapshotResult, error) {
	if takenAt.IsZero() {
		takenAt = time.Now().UTC()
	} else {
		takenAt = takenAt.UTC()
	}
	periodStart := time.Date(takenAt.Year(), takenAt.Month(), 1, 0, 0, 0, 0, time.UTC)
	periodEnd := periodStart.AddDate(0, 1, 0)

	// Recompute open billing_totals first so usage_charges and margin reflect latest data
	_, _ = RecomputeOpenTotals(ctx, db, userID)

	res, err := db.ExecContext(ctx, `
		WITH site_cloud AS (
			SELECT s.id AS site_id,
			       COALESCE(SUM(c.cost_usd), 0)::numeric(20,8) AS running_cost
			FROM sites s
			LEFT JOIN cloud_costs c
			       ON c.site_id = s.id
			      AND c.user_id = $1
			      AND c.usage_start >= $3
			      AND c.usage_start < $4
			WHERE s.user_id = $1
			GROUP BY s.id
		),
		site_usage AS (
			SELECT bt.site_id,
			       COALESCE(SUM(bt.usage_charges), 0)::numeric(20,8) AS usage_charges
			FROM billing_totals bt
			JOIN sites s ON s.id = bt.site_id
			WHERE s.user_id = $1
			  AND bt.period_start = $3
			GROUP BY bt.site_id
		),
		unalloc_cloud AS (
			SELECT COALESCE(SUM(c.cost_usd), 0)::numeric(20,8) AS running_cost
			FROM cloud_costs c
			WHERE c.user_id = $1
			  AND c.site_id IS NULL
			  AND c.usage_start >= $3
			  AND c.usage_start < $4
		)
		INSERT INTO refresh_snapshots (
			user_id, site_id, taken_at, period_start, running_cost, usage_charges, margin
		)
		SELECT $1::uuid,
		       sc.site_id,
		       $2::timestamptz,
		       $3::timestamptz,
		       sc.running_cost,
		       COALESCE(su.usage_charges, 0)::numeric(20,8),
		       (COALESCE(su.usage_charges, 0) - sc.running_cost)::numeric(20,8)
		FROM site_cloud sc
		LEFT JOIN site_usage su ON su.site_id = sc.site_id
		UNION ALL
		SELECT $1::uuid,
		       NULL::uuid,
		       $2::timestamptz,
		       $3::timestamptz,
		       uc.running_cost,
		       0::numeric(20,8),
		       (0 - uc.running_cost)::numeric(20,8)
		FROM unalloc_cloud uc
	`, userID, takenAt, periodStart, periodEnd)
	if err != nil {
		return nil, fmt.Errorf("capture refresh snapshots: %w", err)
	}
	n, _ := res.RowsAffected()
	return &SnapshotResult{
		RowsInserted: n,
		TakenAt:      takenAt,
		PeriodStart:  periodStart,
	}, nil
}
