package metering

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"sync/atomic"
	"time"
)

// pendingRollupEvents tracks whether new raw events arrived since the last rollup (TB-2).
// Starts true so any pre-existing unrolled events are folded once on boot, then skips idle DB wakes.
var pendingRollupEvents atomic.Bool

func init() {
	pendingRollupEvents.Store(true)
}

func MarkEventsPending() {
	pendingRollupEvents.Store(true)
}

func ConsumeEventsPending() bool {
	return pendingRollupEvents.Swap(false)
}

// Canonical unit per event type. Enforced at ingestion so rollups never mix units.
var AllowedUnits = map[string]string{
	"bandwidth":        "GB",
	"storage_snapshot": "GB",
	"api_call":         "requests",
	"page_view":        "views",
	"compute":          "minutes",
}

var (
	amountRe = regexp.MustCompile(`^\d{1,12}(\.\d{1,8})?$`)
	uuidRe   = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)
)

type ValidationError struct{ Msg string }

func (e *ValidationError) Error() string { return e.Msg }

func invalid(format string, a ...any) error { return &ValidationError{Msg: fmt.Sprintf(format, a...)} }

type EventIn struct {
	EventID    string      `json:"event_id"`
	EventType  string      `json:"event_type"`
	Amount     json.Number `json:"amount"`
	Unit       string      `json:"unit"`
	Timestamp  string      `json:"timestamp"`
	CustomerID string      `json:"customer_id"`
}

type Event struct {
	EventID    string
	EventType  string
	Amount     string // exact decimal string, never float
	Unit       string
	Timestamp  time.Time
	CustomerID sql.NullString
}

func Validate(in EventIn, now time.Time) (Event, error) {
	id := strings.TrimSpace(in.EventID)
	if id == "" || len(id) > 128 {
		return Event{}, invalid("event_id is required (max 128 characters)")
	}
	et := strings.ToLower(strings.TrimSpace(in.EventType))
	unit, ok := AllowedUnits[et]
	if !ok {
		return Event{}, invalid("event_type must be one of: bandwidth, storage_snapshot, api_call, page_view, compute")
	}
	if u := strings.TrimSpace(in.Unit); u != "" && !strings.EqualFold(u, unit) {
		return Event{}, invalid("unit for %s must be %s", et, unit)
	}
	amt := strings.TrimSpace(in.Amount.String())
	if !amountRe.MatchString(amt) {
		return Event{}, invalid("amount must be a non-negative decimal with up to 8 decimal places")
	}
	ts := now
	if s := strings.TrimSpace(in.Timestamp); s != "" {
		parsed, err := time.Parse(time.RFC3339Nano, s)
		if err != nil {
			return Event{}, invalid("timestamp must be RFC 3339, e.g. 2026-12-20T09:15:00Z")
		}
		ts = parsed.UTC()
	}
	if ts.After(now.Add(5 * time.Minute)) {
		return Event{}, invalid("timestamp cannot be in the future")
	}
	var cust sql.NullString
	if c := strings.TrimSpace(in.CustomerID); c != "" {
		if !uuidRe.MatchString(c) {
			return Event{}, invalid("customer_id must be a valid UUID")
		}
		cust = sql.NullString{String: strings.ToLower(c), Valid: true}
	}
	return Event{EventID: id, EventType: et, Amount: amt, Unit: unit, Timestamp: ts, CustomerID: cust}, nil
}

type querier interface {
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

// Insert stores one event. Rule 2: a repeated (site_id, event_id) is accepted but not counted again.
// Rule 10: if the event's period is already final, billing_timestamp = received_at (lands in next open period).
func Insert(ctx context.Context, q querier, siteID, userID string, ev Event, receivedAt time.Time) (duplicate bool, err error) {
	if ev.CustomerID.Valid {
		var owned bool
		if err := q.QueryRowContext(ctx,
			`SELECT EXISTS(SELECT 1 FROM customers WHERE id = $1 AND user_id = $2)`,
			ev.CustomerID.String, userID).Scan(&owned); err != nil {
			return false, err
		}
		if !owned {
			return false, invalid("customer_id does not belong to this account")
		}
	}

	var periodFinal bool
	if err := q.QueryRowContext(ctx, `
		SELECT EXISTS(
			SELECT 1 FROM billing_totals
			WHERE site_id = $1 AND status = 'final' AND period_start <= $2 AND period_end > $2
		)`, siteID, ev.Timestamp).Scan(&periodFinal); err != nil {
		return false, err
	}
	billingTS := ev.Timestamp
	if periodFinal {
		billingTS = receivedAt
	}

	var id string
	err = q.QueryRowContext(ctx, `
		INSERT INTO usage_events
			(site_id, customer_id, event_id, event_type, amount, unit, timestamp, received_at, billing_timestamp)
		VALUES ($1, $2, $3, $4, $5::numeric(20,8), $6, $7, $8, $9)
		ON CONFLICT (site_id, event_id) DO NOTHING
		RETURNING id
	`, siteID, ev.CustomerID, ev.EventID, ev.EventType, ev.Amount, ev.Unit, ev.Timestamp, receivedAt, billingTS).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return true, nil
	}
	if err == nil {
		MarkEventsPending()
	}
	return false, err
}

type RollupResult struct {
	EventsRolled int64     `json:"events_rolled"`
	RanAt        time.Time `json:"ran_at"`
}

// RunRollup folds unrolled raw usage_events across all accounts (used by the background scheduler).
func RunRollup(ctx context.Context, db *sql.DB) (*RollupResult, error) {
	return RunRollupForUser(ctx, db, "")
}

// RunRollupForUser marks unrolled events (optionally scoped to a single userID — BUG-2) and folds them
// into hour -> day -> month rollups in one transaction without blocking unrelated tenants.
// Additive types (bandwidth, api_call, page_view, compute) are summed incrementally, so expired raw rows
// never shrink a rollup. storage_snapshot is a time-weighted average (Rule 5), recomputed per touched hour.
func RunRollupForUser(ctx context.Context, db *sql.DB, filterUserID string) (*RollupResult, error) {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()

	ranAt := time.Now().UTC()
	if _, err := tx.ExecContext(ctx, `SET LOCAL TIME ZONE 'UTC'`); err != nil {
		return nil, fmt.Errorf("rollup setup tz: %w", err)
	}
	if filterUserID != "" {
		if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(424242, hashtext($1))`, filterUserID); err != nil {
			return nil, fmt.Errorf("rollup setup lock: %w", err)
		}
	} else {
		if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(424242)`); err != nil {
			return nil, fmt.Errorf("rollup setup lock: %w", err)
		}
	}
	if _, err := tx.ExecContext(ctx, `CREATE TEMP TABLE rollup_batch (
		site_id uuid, customer_id uuid, event_type text, unit text, bucket timestamptz, amount numeric(20,8)
	) ON COMMIT DROP`); err != nil {
		return nil, fmt.Errorf("rollup setup temp: %w", err)
	}

	var res sql.Result
	if filterUserID != "" {
		res, err = tx.ExecContext(ctx, `
			WITH marked AS (
				UPDATE usage_events e
				SET rolled_up_at = $1
				FROM sites s
				WHERE e.site_id = s.id
				  AND s.user_id = $2
				  AND e.rolled_up_at IS NULL
				RETURNING e.site_id, e.customer_id, e.event_type, e.unit, date_trunc('hour', e.billing_timestamp), e.amount
			)
			INSERT INTO rollup_batch SELECT * FROM marked
		`, ranAt, filterUserID)
	} else {
		res, err = tx.ExecContext(ctx, `
			WITH marked AS (
				UPDATE usage_events SET rolled_up_at = $1
				WHERE rolled_up_at IS NULL
				RETURNING site_id, customer_id, event_type, unit, date_trunc('hour', billing_timestamp), amount
			)
			INSERT INTO rollup_batch SELECT * FROM marked
		`, ranAt)
	}
	if err != nil {
		return nil, fmt.Errorf("mark events: %w", err)
	}
	n, _ := res.RowsAffected()

	if n > 0 {
		steps := []struct{ name, sql string }{
			{"hour additive", `
				INSERT INTO usage_rollups (site_id, customer_id, event_type, unit, granularity, bucket_start, amount, event_count)
				SELECT site_id, customer_id, event_type, MAX(unit), 'hour', bucket, SUM(amount), COUNT(*)
				FROM rollup_batch
				WHERE event_type <> 'storage_snapshot'
				GROUP BY site_id, customer_id, event_type, bucket
				ON CONFLICT (site_id, customer_id, event_type, granularity, bucket_start) DO UPDATE SET
					amount = usage_rollups.amount + EXCLUDED.amount,
					event_count = usage_rollups.event_count + EXCLUDED.event_count`},
			{"hour storage", `
				INSERT INTO usage_rollups (site_id, customer_id, event_type, unit, granularity, bucket_start, amount, event_count)
				SELECT b.site_id, b.customer_id, 'storage_snapshot', 'GB', 'hour', b.bucket, tw.avg_gb, tw.cnt
				FROM (SELECT DISTINCT site_id, customer_id, bucket FROM rollup_batch WHERE event_type = 'storage_snapshot') b
				CROSS JOIN LATERAL (
					SELECT COALESCE(SUM(x.amount * x.w) / NULLIF(SUM(x.w), 0), AVG(x.amount))::numeric(20,8) AS avg_gb,
					       COUNT(*)::int AS cnt
					FROM (
						SELECT e.amount,
						       EXTRACT(EPOCH FROM (
						           COALESCE(LEAD(e.billing_timestamp) OVER (ORDER BY e.billing_timestamp, e.received_at),
						                    b.bucket + interval '1 hour') - e.billing_timestamp)) AS w
						FROM usage_events e
						WHERE e.site_id = b.site_id
						  AND e.customer_id IS NOT DISTINCT FROM b.customer_id
						  AND e.event_type = 'storage_snapshot'
						  AND e.billing_timestamp >= b.bucket
						  AND e.billing_timestamp < b.bucket + interval '1 hour'
					) x
				) tw
				WHERE tw.cnt > 0
				ON CONFLICT (site_id, customer_id, event_type, granularity, bucket_start) DO UPDATE SET
					amount = EXCLUDED.amount, event_count = EXCLUDED.event_count`},
			{"day", rollUpFrom("hour", "day", "1 day")},
			{"month", rollUpFrom("day", "month", "1 month")},
		}
		for _, st := range steps {
			if _, err := tx.ExecContext(ctx, st.sql); err != nil {
				return nil, fmt.Errorf("rollup %s: %w", st.name, err)
			}
		}
	}

	if filterUserID == "" {
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO rollup_state (id, last_run_at) VALUES (true, $1)
			ON CONFLICT (id) DO UPDATE SET last_run_at = EXCLUDED.last_run_at
		`, ranAt); err != nil {
			return nil, fmt.Errorf("record rollup run: %w", err)
		}
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return &RollupResult{EventsRolled: n, RanAt: ranAt}, nil
}

// rollUpFrom recomputes coarser buckets touched by this batch from the finer rollup level.
// Additive types sum; storage_snapshot averages the finer time-weighted values.
func rollUpFrom(src, dst, span string) string {
	return fmt.Sprintf(`
		INSERT INTO usage_rollups (site_id, customer_id, event_type, unit, granularity, bucket_start, amount, event_count)
		SELECT t.site_id, t.customer_id, t.event_type, MAX(r.unit), '%[2]s', t.b,
		       (CASE WHEN t.event_type = 'storage_snapshot' THEN AVG(r.amount) ELSE SUM(r.amount) END)::numeric(20,8),
		       SUM(r.event_count)
		FROM (SELECT DISTINCT site_id, customer_id, event_type, date_trunc('%[2]s', bucket) AS b FROM rollup_batch) t
		JOIN usage_rollups r
		  ON r.site_id = t.site_id
		 AND r.customer_id IS NOT DISTINCT FROM t.customer_id
		 AND r.event_type = t.event_type
		 AND r.granularity = '%[1]s'
		 AND r.bucket_start >= t.b
		 AND r.bucket_start < t.b + interval '%[3]s'
		GROUP BY t.site_id, t.customer_id, t.event_type, t.b
		ON CONFLICT (site_id, customer_id, event_type, granularity, bucket_start) DO UPDATE SET
			amount = EXCLUDED.amount, event_count = EXCLUDED.event_count, unit = EXCLUDED.unit`, src, dst, span)
}
