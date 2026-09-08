package report

import (
	"strings"
	"testing"
	"time"
)

func TestCommas(t *testing.T) {
	cases := map[uint64]string{0: "0", 5: "5", 42: "42", 999: "999", 1000: "1,000", 1234567: "1,234,567", 12345: "12,345"}
	for in, want := range cases {
		if got := commas(in); got != want {
			t.Errorf("commas(%d) = %q, want %q", in, got, want)
		}
	}
}

func TestText_FullReport(t *testing.T) {
	r := DomainReport{
		Domain:      "pchslive.com",
		PeriodStart: time.Date(2026, 7, 1, 0, 0, 0, 0, time.UTC),
		PeriodEnd:   time.Date(2026, 7, 31, 0, 0, 0, 0, time.UTC),
		Core:        Counts{Delivered: 1234, Bounced: 56, Deferred: 5, Rejected: 2, Total: 1297},
		Retries:     Retries{FirstAttemptDelivered: 1100, EverDeferred: 140, DeferralEvents: 700},
		Providers: []ProviderRow{
			{Provider: "microsoft", Counts: Counts{Delivered: 780, Bounced: 60, Total: 842}},
			{Provider: "google", Counts: Counts{Delivered: 398, Bounced: 2, Total: 401}},
		},
		Score:     &ScoreInfo{Score: 82, Grade: "B", Coverage: 0.76},
		Placement: []PlacementRow{{Provider: "google", Inbox: 18, Total: 20}},
	}
	out := r.Text()

	for _, want := range []string{
		"pchslive.com · 2026-07-01 to 2026-07-31",
		"Health score: 82 (B) · coverage 76%",
		"Messages 1,297",
		"Delivered 1,234 (95.1%)",
		"Still retrying 5 (0.4%)",
		"Delivered on the first attempt: 1,100 (84.8%)",
		"140 messages (10.8%) were retried before resolving — 700 deferral events, about 5 retries each.",
		"By provider (messages)",
		"Microsoft", "Google",
		"Inbox placement (seed tests, relay-wide)",
		"inbox 90%  (18/20)",
		"Counts are messages, not delivery attempts",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("report text missing %q\n---\n%s", want, out)
		}
	}
}

func TestText_NoVolume(t *testing.T) {
	r := DomainReport{Domain: "quiet.example", PeriodStart: time.Now().Add(-24 * time.Hour), PeriodEnd: time.Now()}
	out := r.Text()
	if !strings.Contains(out, "No mail sent from this domain") {
		t.Fatalf("expected no-volume note, got:\n%s", out)
	}
	if strings.Contains(out, "By provider") {
		t.Fatalf("should not render provider section with no volume")
	}
}

// The report is quoted to customers next to the dashboard's headline figures, so the four
// outcome buckets must partition the message total exactly — no message counted twice, none
// dropped. Percentages therefore sum to 100.
func TestCounts_BucketsPartitionTotal(t *testing.T) {
	c := Counts{Delivered: 1234, Bounced: 56, Deferred: 5, Rejected: 2, Total: 1297}
	if sum := c.Delivered + c.Bounced + c.Deferred + c.Rejected; sum != c.Total {
		t.Fatalf("buckets sum to %d, want Total %d", sum, c.Total)
	}
	shares := c.DeliveredPct() + c.BouncedPct() + c.DeferredPct() + c.RejectedPct()
	if shares < 99.999 || shares > 100.001 {
		t.Fatalf("outcome shares sum to %.4f%%, want 100%%", shares)
	}
}

func TestCounts_ZeroVolume(t *testing.T) {
	var c Counts
	if c.DeliveredPct() != 0 || c.BouncedPct() != 0 || c.DeferredPct() != 0 || c.RejectedPct() != 0 {
		t.Fatal("percentages of an empty period must be 0, not NaN")
	}
	var r Retries
	if r.FirstAttemptPct(0) != 0 || r.AttemptsPerDeferred() != 0 {
		t.Fatal("retry rates of an empty period must be 0, not NaN")
	}
}

// A period with no deferrals must not print the retry sentence at all — "about 0 retries
// each" would read as a fault rather than a clean run.
func TestText_NoDeferralsOmitsRetryLine(t *testing.T) {
	r := DomainReport{
		Domain:      "clean.example",
		PeriodStart: time.Date(2026, 7, 1, 0, 0, 0, 0, time.UTC),
		PeriodEnd:   time.Date(2026, 7, 31, 0, 0, 0, 0, time.UTC),
		Core:        Counts{Delivered: 100, Total: 100},
		Retries:     Retries{FirstAttemptDelivered: 100},
	}
	out := r.Text()
	if strings.Contains(out, "were retried before resolving") {
		t.Fatalf("retry line should be omitted when nothing was deferred:\n%s", out)
	}
	if !strings.Contains(out, "Delivered on the first attempt: 100 (100.0%)") {
		t.Fatalf("expected first-attempt line, got:\n%s", out)
	}
}
