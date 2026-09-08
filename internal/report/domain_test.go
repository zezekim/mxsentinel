package report

import (
	"testing"

	chstore "github.com/zezekim/mxsentinel/internal/store/clickhouse"
)

// countsFrom is the join between the store's per-message rollup and the customer-facing
// report. Getting the mapping wrong is exactly the bug this reporting path had: "deferred"
// must mean "still retrying, no verdict yet", not "was deferred at some point", or a domain
// whose mail is merely slow reads as a domain whose mail is failing.
func TestCountsFrom_MapsMessageOutcomes(t *testing.T) {
	o := chstore.MessageOutcomes{
		Messages:              1000,
		FirstAttemptDelivered: 700,
		DeliveredFinal:        940,
		Bounced:               30,
		Rejected:              10,
		PermanentlyFailed:     40,
		StillRetrying:         20,
		EverDeferred:          260,
		DeferralEvents:        7800,
	}

	c := countsFrom(o)
	if c.Total != o.Messages {
		t.Errorf("Total = %d, want the message count %d", c.Total, o.Messages)
	}
	if c.Delivered != o.DeliveredFinal {
		t.Errorf("Delivered = %d, want ever-delivered %d", c.Delivered, o.DeliveredFinal)
	}
	if c.Deferred != o.StillRetrying {
		t.Errorf("Deferred = %d, want still-retrying %d (not ever-deferred %d)",
			c.Deferred, o.StillRetrying, o.EverDeferred)
	}
	if c.Bounced != o.Bounced || c.Rejected != o.Rejected {
		t.Errorf("permanent failures = %d bounced / %d rejected, want %d / %d",
			c.Bounced, c.Rejected, o.Bounced, o.Rejected)
	}
	if sum := c.Delivered + c.Deferred + c.Bounced + c.Rejected; sum != c.Total {
		t.Errorf("buckets sum to %d, want %d — every message must land in exactly one", sum, c.Total)
	}
	// 94% delivered, not the ~11% an attempt-level count of the same period would show.
	if got := c.DeliveredPct(); got < 93.9 || got > 94.1 {
		t.Errorf("DeliveredPct = %.2f, want 94", got)
	}

	r := retriesFrom(o)
	if r.FirstAttemptDelivered != o.FirstAttemptDelivered || r.EverDeferred != o.EverDeferred || r.DeferralEvents != o.DeferralEvents {
		t.Errorf("retriesFrom = %+v, want the outcome's retry fields", r)
	}
	if got := r.AttemptsPerDeferred(); got < 29.9 || got > 30.1 {
		t.Errorf("AttemptsPerDeferred = %.2f, want 30", got)
	}
	if got := r.FirstAttemptPct(c.Total); got < 69.9 || got > 70.1 {
		t.Errorf("FirstAttemptPct = %.2f, want 70", got)
	}
}
