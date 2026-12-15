#!/usr/bin/env bash
# MX Sentinel — relay-host Postfix hardening for deliverability (run as root ON THE RELAY).
#
#   deploy/scripts/postfix-deliverability.sh apply    # idempotent; backs up main.cf first
#   deploy/scripts/postfix-deliverability.sh revert   # restore the pre-apply main.cf
#   deploy/scripts/postfix-deliverability.sh status   # show the managed settings
#
# What `apply` sets (and why — see docs/deliverability-hardening.md):
#
#   smtpd_recipient_restrictions =
#       check_recipient_access pcre:/etc/postfix/mxs_local_rcpt.pcre   dead local addresses (vps@squidix.org loop)
#       reject_unknown_recipient_domain                                 NXDOMAIN / null-MX recipient domains
#       check_policy_service { inet:127.0.0.1:10040, ... }              policyd: suspended senders, suppression,
#                                                                       DSN loops, spam-sink domains
#   unknown_address_reject_code = 550        a domain that does not exist is a permanent failure, not 450
#
# FAIL OPEN: the policy service is called with default_action=DUNNO, so if policyd is down
# or slow, mail flows exactly as before. (Postfix's built-in default is "451 4.3.5", which
# would DEFER ALL MAIL on a policyd outage — never leave that in place.)
#
# smtpd_relay_restrictions (permit_sasl_authenticated …) is untouched: both lists must pass,
# and authenticated senders are still subject to these recipient checks, which is the point.
set -euo pipefail

MAIN=/etc/postfix/main.cf
BACKUP=/etc/postfix/main.cf.pre-deliverability
RCPT_MAP=/etc/postfix/mxs_local_rcpt.pcre
POLICY='check_policy_service { inet:127.0.0.1:10040, timeout=3s, default_action=DUNNO, try_limit=1 }'
RESTRICTIONS="check_recipient_access pcre:$RCPT_MAP, reject_unknown_recipient_domain, $POLICY"

log() { echo "[postfix-deliverability] $*"; }

write_rcpt_map() {
	cat >"$RCPT_MAP.tmp" <<'EOF'
# Managed by deploy/scripts/postfix-deliverability.sh — recipients this relay is the MX for
# but that do not exist. Rejecting at RCPT stops "loops back to myself" bounces.
# squidix.org: only the DMARC report mailbox exists (delivered via the dmarcrelay transport).
/^dmarc@squidix\.org$/      DUNNO
/@squidix\.org$/            REJECT 5.1.1 Mailbox does not exist on this relay (fix the WHM contact address)
EOF
	mv "$RCPT_MAP.tmp" "$RCPT_MAP"
}

case "${1:-}" in
apply)
	[[ -f $BACKUP ]] || { cp -p "$MAIN" "$BACKUP"; log "backed up main.cf -> $BACKUP"; }
	write_rcpt_map
	# Probe policyd first; Postfix fails open regardless, but say so loudly.
	if ! timeout 3 bash -c 'printf "request=smtpd_access_policy\nprotocol_state=RCPT\nsender=probe@example.com\nrecipient=probe@example.com\n\n" >/dev/tcp/127.0.0.1/10040' 2>/dev/null; then
		log "WARNING: policyd is not answering on 127.0.0.1:10040 — mail will flow (fail-open) but policy checks are inactive"
	fi
	postconf -e "smtpd_recipient_restrictions = $RESTRICTIONS" \
		"unknown_address_reject_code = 550" \
		"smtpd_policy_service_default_action = DUNNO"
	postfix check
	postfix reload
	log "applied"
	;;
revert)
	[[ -f $BACKUP ]] || { log "no backup at $BACKUP — nothing to revert"; exit 1; }
	cp -p "$BACKUP" "$MAIN"
	postfix check
	postfix reload
	log "reverted main.cf from $BACKUP"
	;;
status)
	postconf smtpd_recipient_restrictions unknown_address_reject_code smtpd_policy_service_default_action
	;;
*)
	echo "usage: $0 apply|revert|status" >&2
	exit 2
	;;
esac
