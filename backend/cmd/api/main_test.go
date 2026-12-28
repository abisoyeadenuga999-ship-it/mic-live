package main

import (
	"testing"
	"time"

	"github.com/bisoye/mic/backend/internal/metering"
)

func TestSyncPollIntervalNeonFriendly(t *testing.T) {
	t.Setenv("SYNC_POLL_INTERVAL_MINUTES", "")
	t.Setenv("RENDER", "")

	if got := syncPollInterval("postgres://user:pass@ep-cool-river.eu-central-1.aws.neon.tech/neondb"); got != 6*time.Hour {
		t.Fatalf("expected 6h poll interval for Neon DB, got %s", got)
	}
	if got := syncPollInterval("postgres://mic:dev@localhost:5432/mic"); got != 1*time.Hour {
		t.Fatalf("expected 1h poll interval for local Postgres, got %s", got)
	}

	t.Setenv("RENDER", "true")
	if got := syncPollInterval("postgres://mic:dev@localhost:5432/mic"); got != 6*time.Hour {
		t.Fatalf("expected 6h poll interval when RENDER=true, got %s", got)
	}

	t.Setenv("SYNC_POLL_INTERVAL_MINUTES", "30")
	if got := syncPollInterval("postgres://user:pass@ep.neon.tech/neondb"); got != 30*time.Minute {
		t.Fatalf("expected env override 30m, got %s", got)
	}
}

func TestPendingRollupFlagSkipsIdleDBWrites(t *testing.T) {
	// Reset first, then verify idle state returns false until MarkEventsPending is called.
	_ = metering.ConsumeEventsPending()
	if metering.ConsumeEventsPending() {
		t.Fatalf("expected ConsumeEventsPending to be false when idle")
	}
	metering.MarkEventsPending()
	if !metering.ConsumeEventsPending() {
		t.Fatalf("expected ConsumeEventsPending to return true after MarkEventsPending")
	}
	if metering.ConsumeEventsPending() {
		t.Fatalf("expected ConsumeEventsPending to reset to false after consuming")
	}
}
