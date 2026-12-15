package abuse

import (
	"strings"
	"testing"
	"time"
)

// Cases are lifted from the 7-day production replay used to calibrate DefaultRules.
func TestEvaluateProductionReplay(t *testing.T) {
	rules := DefaultRules()
	cases := []struct {
		name string
		s    Stats
		trip string // rule name expected, "" for no trip
	}{
		{"all-spam account: 0% delivered, all spam, slow", Stats{Week: Counts{Messages: 168, Reputation: 168}, Day: Counts{Messages: 24, Reputation: 24}}, "daily"},
		{"slow drip account A: slow drip", Stats{Week: Counts{Messages: 122, Delivered: 35, Reputation: 87}, Day: Counts{Messages: 18, Reputation: 12}}, "slow-drip"},
		{"slow drip account B: slow drip", Stats{Week: Counts{Messages: 40, Delivered: 3, Reputation: 37}}, "slow-drip"},
		{"mostly-good sender with bad list: bad list", Stats{Week: Counts{Messages: 304, Delivered: 197, Hard: 107}, Day: Counts{Messages: 53, Hard: 52}}, ""},
		{"all-hard sender: all hard", Stats{Week: Counts{Messages: 48, Hard: 48}}, "bad-list"},
		{"burst", Stats{Hour: Counts{Messages: 12, Reputation: 11}}, "burst"},
		{"near-miss sender", Stats{Week: Counts{Messages: 71, Delivered: 52, Reputation: 19}}, ""},
		{"busy legit sender with some spam-folder rejects", Stats{Week: Counts{Messages: 2000, Delivered: 1950, Reputation: 40}, Day: Counts{Messages: 300, Reputation: 8}}, ""},
		{"empty", Stats{}, ""},
	}
	for _, c := range cases {
		v := Evaluate(c.s, rules)
		got := ""
		if v.Trip {
			got = v.Rule.Name
		}
		if got != c.trip {
			t.Errorf("%s: tripped %q, want %q (%+v)", c.name, got, c.trip, v)
		}
	}
}

func TestReason(t *testing.T) {
	v := Evaluate(Stats{Week: Counts{Messages: 40, Reputation: 37}}, DefaultRules())
	if !strings.Contains(v.Reason(), "37 of 40") || !strings.Contains(v.Reason(), "slow-drip") {
		t.Fatalf("reason = %q", v.Reason())
	}
	v = Evaluate(Stats{Week: Counts{Messages: 48, Hard: 48}}, DefaultRules())
	if !strings.Contains(v.Reason(), "non-existent") {
		t.Fatalf("reason = %q", v.Reason())
	}
}

func TestSuspensionEscalates(t *testing.T) {
	if SuspensionFor(0) != 24*time.Hour || SuspensionFor(1) != 7*24*time.Hour || SuspensionFor(5) != 30*24*time.Hour {
		t.Fatal("unexpected escalation ladder")
	}
}

func TestKey(t *testing.T) {
	u, s := Key(" CPanel-Relay@Ocean.Squidix.net ", "Spammer1@OCEAN.squidix.net")
	if u != "cpanel-relay@ocean.squidix.net" || s != "spammer1@ocean.squidix.net" {
		t.Fatalf("got %q %q", u, s)
	}
}
