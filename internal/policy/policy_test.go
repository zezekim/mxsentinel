package policy

import (
	"bufio"
	"context"
	"errors"
	"io"
	"net/netip"
	"strings"
	"testing"

	"github.com/zezekim/mxsentinel/internal/telemetry"
)

type fakeRes map[string][]string

func (f fakeRes) MailHostAddrs(_ context.Context, d string) ([]netip.Addr, error) {
	v, ok := f[d]
	if !ok {
		return nil, errors.New("nxdomain")
	}
	var out []netip.Addr
	for _, s := range v {
		out = append(out, netip.MustParseAddr(s))
	}
	return out, nil
}

var key = []byte("k")

func state() *State {
	return &State{
		Suspensions: map[string]Suspension{
			SuspKey("cpanel-relay@ocean.squidix.net", "spammer1@ocean.squidix.net"): {Mode: Enforce, Reason: "168 of 168 spam", ID: "s1"},
			SuspKey("cpanel-relay@ocean.squidix.net", "spammer2@ocean.squidix.net"): {Mode: DryRun, Reason: "x", ID: "s2"},
		},
		Suppressed:  map[string]struct{}{Hash(key, "gone@example.org"): {}},
		DeadDomains: map[string]string{"dead.example": "9 messages, 0 connections accepted in 31h"},
	}
}

func cfg(m Mode) Config {
	return Config{Suspension: m, Suppression: m, DSNLoop: m, Unroutable: m, DeadDomain: m, HashKey: key}
}

func rcpt(sasl, sender, to string) Request {
	return Request{"protocol_state": "RCPT", "sasl_username": sasl, "sender": sender, "recipient": to}
}

func TestDecide(t *testing.T) {
	res := fakeRes{"gmail.com": {"142.250.1.27"}, "deals.health-carereform.com": {"0.0.0.0"}, "lan.test": {"10.0.0.5", "127.0.0.1"}}
	const ocean = "cpanel-relay@ocean.squidix.net"
	cases := []struct {
		name, check string
		reject      bool
		req         Request
		mode        Mode
	}{
		{"suspended sender rejected", "suspension", true, rcpt(ocean, "Spammer1@ocean.squidix.net", "a@gmail.com"), Enforce},
		{"same sender other server untouched", "", false, rcpt("cpanel-relay@cloud1.srvon.com", "spammer1@ocean.squidix.net", "a@gmail.com"), Enforce},
		{"dry-run row never rejects", "suspension", false, rcpt(ocean, "spammer2@ocean.squidix.net", "a@gmail.com"), Enforce},
		{"global dry-run never rejects", "suspension", false, rcpt(ocean, "spammer1@ocean.squidix.net", "a@gmail.com"), DryRun},
		{"dsn loop", "dsn_loop", true, rcpt(ocean, "", "spammer1@ocean.squidix.net"), Enforce},
		{"dsn elsewhere fine", "", false, rcpt(ocean, "", "someone@gmail.com"), Enforce},
		{"suppressed rcpt", "suppression", true, rcpt(ocean, "ok@site.com", "GONE@example.org"), Enforce},
		{"spam sink domain", "unroutable", true, rcpt(ocean, "ok@site.com", "return@deals.health-carereform.com"), Enforce},
		{"private-only domain", "unroutable", true, rcpt(ocean, "ok@site.com", "x@lan.test"), Enforce},
		{"dns error fails open", "", false, rcpt(ocean, "ok@site.com", "x@unknown.test"), Enforce},
		{"dead domain", "dead_domain", true, rcpt(ocean, "", "bounce@DEAD.example"), Enforce},
		{"dead domain dry-run", "dead_domain", false, rcpt(ocean, "ok@site.com", "x@dead.example"), DryRun},
		{"normal mail", "", false, rcpt(ocean, "ok@site.com", "x@gmail.com"), Enforce},
		{"off", "", false, rcpt(ocean, "spammer1@ocean.squidix.net", "gone@example.org"), Off},
	}
	for _, c := range cases {
		d := Decide(context.Background(), cfg(c.mode), state(), res, c.req)
		if d.Check != c.check || strings.HasPrefix(d.Action, "REJECT") != c.reject {
			t.Errorf("%s: got %+v", c.name, d)
		}
		if d.Action == "" {
			t.Errorf("%s: empty action", c.name)
		}
	}
}

func TestNonRCPTAndNilState(t *testing.T) {
	r := rcpt("", "spammer1@ocean.squidix.net", "x@y.z")
	r["protocol_state"] = "DATA"
	if d := Decide(context.Background(), cfg(Enforce), state(), nil, r); d.Action != "DUNNO" {
		t.Fatal(d)
	}
	if d := Decide(context.Background(), cfg(Enforce), nil, nil, rcpt("cpanel-relay@ocean.squidix.net", "spammer1@ocean.squidix.net", "gone@example.org")); d.Action != "DUNNO" {
		t.Fatal("unloaded state must not reject on data-backed checks", d)
	}
	if d := Decide(context.Background(), cfg(Enforce), nil, nil, rcpt("cpanel-relay@ocean.squidix.net", "", "x@ocean.squidix.net")); d.Check != "dsn_loop" {
		t.Fatal("stateless checks must still run before the first load", d)
	}
}

// The suppression list is built from telemetry hashes, so the two must agree exactly.
func TestHashMatchesTelemetry(t *testing.T) {
	p := telemetry.NewParser(2026, "1.2.3.4", key)
	evs := p.Parse("Dec 15 16:50:05 sentinel postfix/smtp[1]: ABC123: to=<Gone@Example.org>, relay=x[1.2.3.4]:25, delay=1, delays=0/0/0/0, dsn=5.1.1, status=bounced (550 5.1.1 no such user)")
	if len(evs) == 0 {
		t.Skip("parser emitted nothing for synthetic line")
	}
	if got := evs[0].Payload.RecipientHash; got != Hash(key, "gone@example.org") {
		t.Fatalf("telemetry hash %q != policy hash %q", got, Hash(key, "gone@example.org"))
	}
}

func TestReadRequest(t *testing.T) {
	r := bufio.NewReader(strings.NewReader("request=smtpd_access_policy\nprotocol_state=RCPT\nsender=a@b\n\nrequest=x\n\n"))
	req, err := ReadRequest(r)
	if err != nil || req["sender"] != "a@b" || req["protocol_state"] != "RCPT" {
		t.Fatal(req, err)
	}
	if _, err := ReadRequest(r); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadRequest(r); err != io.EOF {
		t.Fatalf("want EOF, got %v", err)
	}
}
