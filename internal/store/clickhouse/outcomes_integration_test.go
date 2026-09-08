//go:build integration

// Integration coverage for the per-message rollups. These are the queries behind every
// customer-facing figure, and the failure they guard against is silent: an attempt-level
// count returns a plausible-looking number that is simply the wrong question's answer.
//
// Run against a throwaway ClickHouse with the smtp_events DDL applied:
//
//	docker run -d --name ch -p 127.0.0.1:19000:9000 -p 127.0.0.1:18123:8123 \
//	  -e CLICKHOUSE_DB=mxsentinel -e CLICKHOUSE_SKIP_USER_SETUP=1 clickhouse/clickhouse-server:24.8
//	MXS_TEST_CLICKHOUSE_ADDR=127.0.0.1:19000 go test -tags integration ./internal/store/clickhouse/
package clickhouse

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/zezekim/mxsentinel/internal/config"
)

func testStore(t *testing.T) (*Store, string) {
	t.Helper()
	addr := os.Getenv("MXS_TEST_CLICKHOUSE_ADDR")
	if addr == "" {
		t.Skip("set MXS_TEST_CLICKHOUSE_ADDR to run ClickHouse integration tests")
	}
	ctx := context.Background()
	s, err := New(ctx, config.ClickHouseConfig{Addr: addr, Database: "mxsentinel", Username: "default"})
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s, uuid.NewString() // fresh tenant per test, so runs don't collide
}

// seedRetryStorm writes the shape that broke attempt-level reporting: one message deferred
// 30 times before it delivered. Attempt-level, this domain reads 2 delivered out of 43
// events (5%); per message it is 2 of 5 (40%).
func seedRetryStorm(t *testing.T, s *Store, tenant string, base time.Time) {
	t.Helper()
	var rows []SMTPEventRow
	add := func(queueID, domain, provider, eventType string, at time.Time) {
		rows = append(rows, SMTPEventRow{
			EventID: uuid.NewString(), EventTime: at, IngestedAt: at,
			TenantID: tenant, Source: "test", EventType: eventType,
			BounceClass: "none", SPFResult: "none", DKIMResult: "none", DMARCResult: "none",
			QueueID: queueID, FromDomain: domain, Provider: provider,
		})
	}

	// q1: accepted, deferred 30 times, then delivered.
	add("q1", "a.example", "", "received", base)
	for i := 0; i < 30; i++ {
		add("q1", "a.example", "google", "deferred", base.Add(time.Duration(i+1)*time.Minute))
	}
	add("q1", "a.example", "google", "delivered", base.Add(40*time.Minute))

	// q2: straight through on the first attempt.
	add("q2", "a.example", "google", "delivered", base.Add(time.Minute))

	// q3: deferred 5 times, then a hard bounce.
	for i := 0; i < 5; i++ {
		add("q3", "a.example", "microsoft", "deferred", base.Add(time.Duration(i+1)*time.Minute))
	}
	add("q3", "a.example", "microsoft", "bounced", base.Add(10*time.Minute))

	// q4: rejected outright.
	add("q4", "a.example", "microsoft", "rejected", base.Add(time.Minute))

	// q5: deferred 3 times and still going — no verdict yet.
	for i := 0; i < 3; i++ {
		add("q5", "a.example", "google", "deferred", base.Add(time.Duration(i+1)*time.Minute))
	}

	// q6: a different sending domain, so domain scoping is exercised.
	add("q6", "b.example", "google", "delivered", base.Add(time.Minute))

	if err := s.InsertSMTPEvents(context.Background(), rows); err != nil {
		t.Fatalf("insert events: %v", err)
	}
}

func checkOutcome(t *testing.T, label string, got MessageOutcomes, want MessageOutcomes) {
	t.Helper()
	for _, c := range []struct {
		field     string
		got, want uint64
	}{
		{"Messages", got.Messages, want.Messages},
		{"FirstAttemptDelivered", got.FirstAttemptDelivered, want.FirstAttemptDelivered},
		{"DeliveredFinal", got.DeliveredFinal, want.DeliveredFinal},
		{"Bounced", got.Bounced, want.Bounced},
		{"Rejected", got.Rejected, want.Rejected},
		{"PermanentlyFailed", got.PermanentlyFailed, want.PermanentlyFailed},
		{"StillRetrying", got.StillRetrying, want.StillRetrying},
		{"EverDeferred", got.EverDeferred, want.EverDeferred},
		{"DeferralEvents", got.DeferralEvents, want.DeferralEvents},
	} {
		if c.got != c.want {
			t.Errorf("%s: %s = %d, want %d", label, c.field, c.got, c.want)
		}
	}
	if sum := got.DeliveredFinal + got.Bounced + got.Rejected + got.StillRetrying; sum != got.Messages {
		t.Errorf("%s: buckets sum to %d, want Messages %d", label, sum, got.Messages)
	}
}

func TestDeliveryOutcomes_PerMessageNotPerAttempt(t *testing.T) {
	s, tenant := testStore(t)
	base := time.Now().UTC().Add(-2 * time.Hour).Truncate(time.Second)
	seedRetryStorm(t, s, tenant, base)

	ctx := context.Background()
	since, until := base.Add(-time.Hour), time.Now().UTC().Add(time.Hour)

	// Tenant-wide: six messages, three delivered.
	all, err := s.DeliveryOutcomes(ctx, tenant, since, until)
	if err != nil {
		t.Fatalf("DeliveryOutcomes: %v", err)
	}
	checkOutcome(t, "tenant", all, MessageOutcomes{
		Messages: 6, FirstAttemptDelivered: 2, DeliveredFinal: 3,
		Bounced: 1, Rejected: 1, PermanentlyFailed: 2, StillRetrying: 1,
		EverDeferred: 3, DeferralEvents: 38,
	})

	// Scoped to one sending domain — what a customer report quotes.
	dom, err := s.DeliveryOutcomesForDomain(ctx, tenant, "a.example", since, until)
	if err != nil {
		t.Fatalf("DeliveryOutcomesForDomain: %v", err)
	}
	checkOutcome(t, "a.example", dom, MessageOutcomes{
		Messages: 5, FirstAttemptDelivered: 1, DeliveredFinal: 2,
		Bounced: 1, Rejected: 1, PermanentlyFailed: 2, StillRetrying: 1,
		EverDeferred: 3, DeferralEvents: 38,
	})

	// The whole point: 40% of messages delivered, where counting the 43 delivery
	// attempts behind them would have reported about 5%.
	if rate := float64(dom.DeliveredFinal) / float64(dom.Messages); rate < 0.399 || rate > 0.401 {
		t.Errorf("delivered share = %.3f, want 0.40 (per message, not per attempt)", rate)
	}
}

func TestMessageOutcomesByProvider(t *testing.T) {
	s, tenant := testStore(t)
	base := time.Now().UTC().Add(-2 * time.Hour).Truncate(time.Second)
	seedRetryStorm(t, s, tenant, base)

	ctx := context.Background()
	since, until := base.Add(-time.Hour), time.Now().UTC().Add(time.Hour)

	rows, err := s.MessageOutcomesByProvider(ctx, tenant, "a.example", since, until)
	if err != nil {
		t.Fatalf("MessageOutcomesByProvider: %v", err)
	}
	by := map[string]MessageOutcomes{}
	for _, r := range rows {
		by[r.Provider] = r.MessageOutcomes
	}
	if len(by) != 2 {
		t.Fatalf("got providers %v, want google + microsoft", keysOf(by))
	}
	checkOutcome(t, "google", by["google"], MessageOutcomes{
		Messages: 3, FirstAttemptDelivered: 1, DeliveredFinal: 2,
		StillRetrying: 1, EverDeferred: 2, DeferralEvents: 33,
	})
	// q3 and q4 both end badly at Microsoft — one bounce, one rejection.
	checkOutcome(t, "microsoft", by["microsoft"], MessageOutcomes{
		Messages: 2, Bounced: 1, Rejected: 1, PermanentlyFailed: 2,
		EverDeferred: 1, DeferralEvents: 5,
	})
	// Most-volume-first ordering is what the report and the bar chart rely on.
	if rows[0].Provider != "google" {
		t.Errorf("rows[0] = %q, want google (highest volume first)", rows[0].Provider)
	}
}

func TestMetricsByDomain_CountsMessages(t *testing.T) {
	s, tenant := testStore(t)
	base := time.Now().UTC().Add(-2 * time.Hour).Truncate(time.Second)
	seedRetryStorm(t, s, tenant, base)

	ctx := context.Background()
	since, until := base.Add(-time.Hour), time.Now().UTC().Add(time.Hour)

	rows, err := s.MetricsByDomain(ctx, tenant, nil, since, until)
	if err != nil {
		t.Fatalf("MetricsByDomain: %v", err)
	}
	by := map[string]DomainMetrics{}
	for _, r := range rows {
		by[r.FromDomain] = r
	}

	a := by["a.example"]
	want := DomainMetrics{FromDomain: "a.example", Delivered: 2, Deferred: 1, Bounced: 1, Rejected: 1, Total: 5}
	if a != want {
		t.Errorf("a.example = %+v, want %+v (messages, not the 43 delivery attempts)", a, want)
	}
	if b := by["b.example"]; b.Total != 1 || b.Delivered != 1 {
		t.Errorf("b.example = %+v, want 1 message, 1 delivered", b)
	}
	if rows[0].FromDomain != "a.example" {
		t.Errorf("rows[0] = %q, want a.example (highest volume first)", rows[0].FromDomain)
	}

	// The domain filter is applied inside the per-message rollup, not after it.
	only, err := s.MetricsByDomain(ctx, tenant, []string{"b.example"}, since, until)
	if err != nil {
		t.Fatalf("MetricsByDomain filtered: %v", err)
	}
	if len(only) != 1 || only[0].FromDomain != "b.example" {
		t.Errorf("filtered result = %+v, want just b.example", only)
	}
}

func keysOf(m map[string]MessageOutcomes) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	return out
}
