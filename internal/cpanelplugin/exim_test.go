package cpanelplugin

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// fixtureLocalopts is a trimmed but representative /etc/exim.conf.localopts: flat
// "key=value" lines, one per line, including the smarthost_* keys cPanel's Basic Editor
// maintains, interleaved with unrelated tunables that must survive untouched.
const fixtureLocalopts = `acl_dkim_disable=1
smarthost_auth_required=0
smarthost_routelist=
require_secure_auth=1
`

// fixtureShadow is a trimmed but representative /etc/exim.conf.localopts.shadow: the
// credential fields cPanel keeps out of the world-readable opts file.
const fixtureShadow = `smarthost_password=
smarthost_username=
`

func TestSetGetOptRoundTrip(t *testing.T) {
	got := setOpt(fixtureLocalopts, keyRoutelist, "* relay.example.com::587")
	got = setOpt(got, keyAuthRequired, "1")

	if v, ok := getOpt(got, keyRoutelist); !ok || v != "* relay.example.com::587" {
		t.Fatalf("smarthost_routelist = %q, %v", v, ok)
	}
	if v, ok := getOpt(got, keyAuthRequired); !ok || v != "1" {
		t.Fatalf("smarthost_auth_required = %q, %v", v, ok)
	}
	// Unrelated tunables must be untouched.
	if v, ok := getOpt(got, "acl_dkim_disable"); !ok || v != "1" {
		t.Fatalf("unrelated key acl_dkim_disable was disturbed: %q, %v", v, ok)
	}
	if v, ok := getOpt(got, "require_secure_auth"); !ok || v != "1" {
		t.Fatalf("unrelated key require_secure_auth was disturbed: %q, %v", v, ok)
	}
}

func TestSetOptAppendsMissingKey(t *testing.T) {
	got := setOpt("a=1\n", "b", "2")
	if v, ok := getOpt(got, "b"); !ok || v != "2" {
		t.Fatalf("expected appended key b=2, got %q, %v", v, ok)
	}
	if v, ok := getOpt(got, "a"); !ok || v != "1" {
		t.Fatalf("existing key a was disturbed: %q, %v", v, ok)
	}
}

func TestRoutelistFormat(t *testing.T) {
	// cPanel's Basic Editor requires a leading "*" — without it the smarthost silently
	// does not function.
	if got, want := routelist("relay.example.com", 587), "* relay.example.com::587"; got != want {
		t.Fatalf("routelist() = %q, want %q", got, want)
	}
}

func TestMutateRollbackOnBadConfig(t *testing.T) {
	dir := t.TempDir()
	optsPath := filepath.Join(dir, "exim.conf.localopts")
	shadowPath := filepath.Join(dir, "exim.conf.localopts.shadow")
	if err := os.WriteFile(optsPath, []byte(fixtureLocalopts), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(shadowPath, []byte(fixtureShadow), 0o600); err != nil {
		t.Fatal(err)
	}

	// Runner that fails `exim -bV` whenever the opts file currently has a smarthost route
	// configured — i.e. the new (managed) config is rejected, but the original validates
	// fine.
	runner := func(_ context.Context, name string, _ ...string) ([]byte, error) {
		if strings.Contains(name, "exim") {
			cur, _ := os.ReadFile(optsPath)
			if v, _ := getOpt(string(cur), keyRoutelist); strings.TrimSpace(v) != "" {
				return []byte("bad config"), errFakeValidation
			}
		}
		return []byte("ok"), nil
	}
	m := &eximManager{localoptsPath: optsPath, shadowPath: shadowPath, run: runner}

	err := m.apply(context.Background(), "relay.example.com", 587, "u", "passw0rd")
	if err == nil {
		t.Fatal("expected apply to fail when validation rejects the new config")
	}
	gotOpts, _ := os.ReadFile(optsPath)
	if string(gotOpts) != fixtureLocalopts {
		t.Fatalf("opts file was not rolled back to original:\n%q", string(gotOpts))
	}
	gotShadow, _ := os.ReadFile(shadowPath)
	if string(gotShadow) != fixtureShadow {
		t.Fatalf("shadow file was not rolled back to original:\n%q", string(gotShadow))
	}
}

func TestMutateAppliesAndRestarts(t *testing.T) {
	dir := t.TempDir()
	optsPath := filepath.Join(dir, "exim.conf.localopts")
	shadowPath := filepath.Join(dir, "exim.conf.localopts.shadow")
	if err := os.WriteFile(optsPath, []byte(fixtureLocalopts), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(shadowPath, []byte(fixtureShadow), 0o600); err != nil {
		t.Fatal(err)
	}
	sr := &stubRunner{}
	m := &eximManager{localoptsPath: optsPath, shadowPath: shadowPath, run: sr.run}

	if err := m.apply(context.Background(), "relay.example.com", 587, "u", "passw0rd"); err != nil {
		t.Fatalf("apply: %v", err)
	}
	if en, _ := m.enabled(); !en {
		t.Fatal("expected enabled() true after apply")
	}
	gotOpts, _ := os.ReadFile(optsPath)
	if v, _ := getOpt(string(gotOpts), keyRoutelist); v != "* relay.example.com::587" {
		t.Fatalf("smarthost_routelist = %q", v)
	}
	gotShadow, _ := os.ReadFile(shadowPath)
	if v, _ := getOpt(string(gotShadow), keyUsername); v != "u" {
		t.Fatalf("smarthost_username = %q", v)
	}
	if v, _ := getOpt(string(gotShadow), keyPassword); v != "passw0rd" {
		t.Fatalf("smarthost_password = %q", v)
	}

	joined := strings.Join(sr.calls, "|")
	for _, want := range []string{buildEximConf, "-bV", restartExim} {
		if !strings.Contains(joined, want) {
			t.Fatalf("expected %q to be run; calls=%v", want, sr.calls)
		}
	}

	if err := m.remove(context.Background()); err != nil {
		t.Fatalf("remove: %v", err)
	}
	if en, _ := m.enabled(); en {
		t.Fatal("expected enabled() false after remove")
	}
	gotShadow, _ = os.ReadFile(shadowPath)
	if v, _ := getOpt(string(gotShadow), keyUsername); v != "" {
		t.Fatalf("expected credential cleared after remove, got username %q", v)
	}
}

var errFakeValidation = &stubErr{"validation failed"}

type stubErr struct{ s string }

func (e *stubErr) Error() string { return e.s }

// stubRunner records invoked commands and returns canned results.
type stubRunner struct {
	calls []string
}

func (s *stubRunner) run(_ context.Context, name string, args ...string) ([]byte, error) {
	s.calls = append(s.calls, strings.TrimSpace(name+" "+strings.Join(args, " ")))
	return []byte("ok"), nil
}
