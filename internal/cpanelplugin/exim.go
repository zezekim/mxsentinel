package cpanelplugin

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"time"
)

// This file drives cPanel's native Smart Host feature (WHM's Exim Configuration Manager,
// Basic Editor) to route outbound mail through the MX Sentinel relay. Correctness here is
// load-bearing: a bad edit can break outbound mail for every account on the server, so
// every mutation backs up both files, rebuilds, validates with `exim -bV`, and rolls back
// on any failure.
//
// Older cPanel builds exposed a free-form "Advanced Editor" overlay (/etc/exim.conf.local)
// that a plugin could inject router/transport/authenticator blocks into directly. Current
// cPanel (verified against 11.136) no longer generates or includes that file at all — it
// was replaced by a handful of first-class smarthost_* keys cPanel's own Basic Editor
// writes into /etc/exim.conf.localopts (plain tunables) and, for the credential fields
// specifically, /etc/exim.conf.localopts.shadow (root-only, 0600). buildeximconf reads
// both and generates /etc/exim.conf itself.
//
// One consequence worth flagging: because cPanel now owns the router/transport wiring for
// the smarthost path, it (not us) is responsible for DKIM signing, TLS enforcement, and
// long-line handling on relayed mail — we no longer hand-roll a custom transport to control
// those. This should read as a simplification, but verify DKIM still passes end-to-end
// after rollout (mxsentinel already has the tooling to check: internal/dns/dkim.go,
// healthscore).
const (
	defaultLocaloptsPath = "/etc/exim.conf.localopts"
	defaultShadowPath    = "/etc/exim.conf.localopts.shadow"

	keyRoutelist    = "smarthost_routelist"
	keyAuthRequired = "smarthost_auth_required"
	keyUsername     = "smarthost_username"
	keyPassword     = "smarthost_password"

	buildEximConf = "/usr/local/cpanel/scripts/buildeximconf"
	restartExim   = "/usr/local/cpanel/scripts/restartsrv_exim"
	eximBinary    = "/usr/sbin/exim"
)

// cmdRunner runs an external command; abstracted so tests can stub cPanel scripts.
type cmdRunner func(ctx context.Context, name string, args ...string) ([]byte, error)

func execRunner(ctx context.Context, name string, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, name, args...)
	return cmd.CombinedOutput()
}

// eximManager edits cPanel's smarthost_* opts and drives the rebuild/validate/restart
// cycle.
type eximManager struct {
	localoptsPath string
	shadowPath    string
	run           cmdRunner
}

func newEximManager() *eximManager {
	return &eximManager{
		localoptsPath: defaultLocaloptsPath,
		shadowPath:    defaultShadowPath,
		run:           execRunner,
	}
}

// routelist builds cPanel's smarthost_routelist value. Per cPanel's Basic Editor docs, a
// leading "*" is required — without it the smarthost silently does not function.
func routelist(host string, port int) string {
	return fmt.Sprintf("* %s::%d", host, port)
}

// getOpt reads a "key=value" line's value (key up to the first "="). Returns ok=false if
// the key is absent.
func getOpt(content, key string) (string, bool) {
	prefix := key + "="
	for _, ln := range strings.Split(content, "\n") {
		if strings.HasPrefix(ln, prefix) {
			return strings.TrimPrefix(ln, prefix), true
		}
	}
	return "", false
}

// setOpt sets a "key=value" line's value in place, or appends the line if the key isn't
// already present. Every other line is left untouched, byte-for-byte — both opts files
// carry ~150 unrelated cPanel tunables we must never disturb.
func setOpt(content, key, value string) string {
	prefix := key + "="
	lines := strings.Split(content, "\n")
	for i, ln := range lines {
		if strings.HasPrefix(ln, prefix) {
			lines[i] = prefix + value
			return strings.Join(lines, "\n")
		}
	}
	if len(lines) > 0 && lines[len(lines)-1] == "" {
		lines = append(lines[:len(lines)-1], prefix+value, "")
	} else {
		lines = append(lines, prefix+value)
	}
	return strings.Join(lines, "\n")
}

// enabled reports whether the smarthost route is currently installed.
func (m *eximManager) enabled() (bool, error) {
	content, err := os.ReadFile(m.localoptsPath)
	if err != nil {
		if os.IsNotExist(err) {
			return false, nil
		}
		return false, err
	}
	v, _ := getOpt(string(content), keyRoutelist)
	return strings.TrimSpace(v) != "", nil
}

// apply installs (or refreshes) the smarthost route and credential, then rebuilds Exim. On
// any failure after the files are written, it restores the backups and rebuilds so mail
// keeps flowing.
func (m *eximManager) apply(ctx context.Context, host string, port int, username, password string) error {
	return m.mutate(ctx, func(opts, shadow string) (string, string, error) {
		opts = setOpt(opts, keyRoutelist, routelist(host, port))
		opts = setOpt(opts, keyAuthRequired, "1")
		shadow = setOpt(shadow, keyUsername, username)
		shadow = setOpt(shadow, keyPassword, password)
		return opts, shadow, nil
	})
}

// remove clears the smarthost route and credential and rebuilds Exim (returns to direct
// delivery).
func (m *eximManager) remove(ctx context.Context) error {
	return m.mutate(ctx, func(opts, shadow string) (string, string, error) {
		opts = setOpt(opts, keyRoutelist, "")
		opts = setOpt(opts, keyAuthRequired, "0")
		shadow = setOpt(shadow, keyUsername, "")
		shadow = setOpt(shadow, keyPassword, "")
		return opts, shadow, nil
	})
}

// mutate is the safe edit cycle: backup both files → write both → buildeximconf →
// validate → restart, rolling back both to their backups if the rebuild or validation
// fails.
func (m *eximManager) mutate(ctx context.Context, transform func(opts, shadow string) (string, string, error)) error {
	origOpts, err := os.ReadFile(m.localoptsPath)
	if err != nil {
		return fmt.Errorf("read %s: %w (is this a cPanel server?)", m.localoptsPath, err)
	}
	origShadow, err := os.ReadFile(m.shadowPath)
	if err != nil {
		return fmt.Errorf("read %s: %w (is this a cPanel server?)", m.shadowPath, err)
	}

	nextOpts, nextShadow, err := transform(string(origOpts), string(origShadow))
	if err != nil {
		return err
	}
	if nextOpts == string(origOpts) && nextShadow == string(origShadow) {
		return nil // nothing to do
	}

	ts := time.Now().Unix()
	optsBackup := fmt.Sprintf("%s.mxsentinel.bak.%d", m.localoptsPath, ts)
	shadowBackup := fmt.Sprintf("%s.mxsentinel.bak.%d", m.shadowPath, ts)
	if err := os.WriteFile(optsBackup, origOpts, 0o644); err != nil {
		return fmt.Errorf("write backup %s: %w", optsBackup, err)
	}
	if err := os.WriteFile(shadowBackup, origShadow, 0o600); err != nil {
		return fmt.Errorf("write backup %s: %w", shadowBackup, err)
	}
	if err := os.WriteFile(m.localoptsPath, []byte(nextOpts), 0o644); err != nil {
		return fmt.Errorf("write %s: %w", m.localoptsPath, err)
	}
	if err := os.WriteFile(m.shadowPath, []byte(nextShadow), 0o600); err != nil {
		return fmt.Errorf("write %s: %w", m.shadowPath, err)
	}

	restore := func() {
		_ = os.WriteFile(m.localoptsPath, origOpts, 0o644)
		_ = os.WriteFile(m.shadowPath, origShadow, 0o600)
	}

	if err := m.rebuildAndValidate(ctx); err != nil {
		restore()
		if rbErr := m.rebuildAndValidate(ctx); rbErr != nil {
			return fmt.Errorf("CONFIG REBUILD FAILED AND ROLLBACK ALSO FAILED: %v (rollback: %v) — backups at %s, %s; inspect Exim immediately", err, rbErr, optsBackup, shadowBackup)
		}
		return fmt.Errorf("config rebuild/validation failed, rolled back to working config (backups %s, %s): %w", optsBackup, shadowBackup, err)
	}

	if out, err := m.run(ctx, restartExim); err != nil {
		return fmt.Errorf("restart exim: %w: %s", err, strings.TrimSpace(string(out)))
	}
	return nil
}

// rebuildAndValidate runs buildeximconf then parses the built config with `exim -bV`.
func (m *eximManager) rebuildAndValidate(ctx context.Context) error {
	if out, err := m.run(ctx, buildEximConf); err != nil {
		return fmt.Errorf("buildeximconf: %w: %s", err, strings.TrimSpace(string(out)))
	}
	if out, err := m.run(ctx, eximBinary, "-bV"); err != nil {
		return fmt.Errorf("exim -bV rejected the built config: %w: %s", err, strings.TrimSpace(string(out)))
	}
	return nil
}
