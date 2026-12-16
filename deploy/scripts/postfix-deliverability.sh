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
#
# PORT 587: the cPanel servers relay over the `submission` service, and master.cf overrides
# smtpd_recipient_restrictions there (it was `permit_sasl_authenticated,reject`), so main.cf
# alone never reaches that traffic. `apply` therefore also defines
#   mxs_submission_recipient_restrictions = <the checks above>, permit_sasl_authenticated, reject
# and points submission/inet/smtpd_recipient_restrictions at it (master.cf backed up too).
#
# DKIM FOR SERVER-HOSTNAME SENDERS: script/system mail from the cPanel servers carries
# From: <user>@<server hostname> (ocean.squidix.net, …) with no SPF and no DKIM, and Gmail
# refuses it as unauthenticated (5.7.26). `apply` makes OpenDKIM sign it with the relay's own
# published key (d=sentinel.squidix.net, which is DMARC-aligned under relaxed alignment for
# any *.squidix.net From). Port-587 sessions are tagged ORIGINATING so OpenDKIM signs them.
#   MXS_DKIM_HOSTNAME_FROMS  space-separated SigningTable patterns (default below)
set -euo pipefail

MAIN=/etc/postfix/main.cf
BACKUP=/etc/postfix/main.cf.pre-deliverability
MASTER=/etc/postfix/master.cf
MASTER_BACKUP=/etc/postfix/master.cf.pre-deliverability
RCPT_MAP=/etc/postfix/mxs_local_rcpt.pcre
POLICY='check_policy_service { inet:127.0.0.1:10040, timeout=3s, default_action=DUNNO, try_limit=1 }'
RESTRICTIONS="check_recipient_access pcre:$RCPT_MAP, reject_unknown_recipient_domain, $POLICY"

DKIM_CONF=/etc/opendkim.conf
DKIM_SIGNING=/etc/opendkim/signing.table
DKIM_KEY_ID=mxs._domainkey.sentinel.squidix.net
DKIM_FROMS=${MXS_DKIM_HOSTNAME_FROMS:-"*@*.squidix.net *@cloud1.srvon.com *@general.squidix.com"}
DKIM_MARK="# mxs-deliverability: server-hostname senders"

apply_dkim() {
	[[ -f $DKIM_CONF && -f $DKIM_SIGNING ]] || { log "OpenDKIM not configured; skipping DKIM step"; return 0; }
	[[ -f $DKIM_CONF.pre-deliverability ]] || cp -p "$DKIM_CONF" "$DKIM_CONF.pre-deliverability"
	[[ -f $DKIM_SIGNING.pre-deliverability ]] || cp -p "$DKIM_SIGNING" "$DKIM_SIGNING.pre-deliverability"
	# Rewrite our managed block (idempotent), keeping every other line as it was.
	sed -i "/^$DKIM_MARK\$/,/^# end mxs-deliverability\$/d" "$DKIM_SIGNING"
	{
		echo "$DKIM_MARK"
		set -f; for f in $DKIM_FROMS; do printf '%s %s\n' "$f" "$DKIM_KEY_ID"; done; set +f
		echo "# end mxs-deliverability"
	} >>"$DKIM_SIGNING"
	grep -qE '^MTA[[:space:]]+ORIGINATING' "$DKIM_CONF" || echo "MTA ORIGINATING" >>"$DKIM_CONF"
	# Log each signature added, so signing can be verified from the mail log.
	grep -qE '^SyslogSuccess' "$DKIM_CONF" || echo "SyslogSuccess yes" >>"$DKIM_CONF"
	if [[ -n $(postconf -M submission/inet 2>/dev/null) ]]; then
		postconf -P 'submission/inet/milter_macro_daemon_name=ORIGINATING'
	fi
	systemctl restart opendkim
	log "OpenDKIM signs server-hostname senders with $DKIM_KEY_ID"
}

revert_dkim() {
	[[ -f $DKIM_CONF.pre-deliverability ]] && cp -p "$DKIM_CONF.pre-deliverability" "$DKIM_CONF"
	[[ -f $DKIM_SIGNING.pre-deliverability ]] && cp -p "$DKIM_SIGNING.pre-deliverability" "$DKIM_SIGNING"
	systemctl restart opendkim 2>/dev/null || true
}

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
	[[ -f $MASTER_BACKUP ]] || { cp -p "$MASTER" "$MASTER_BACKUP"; log "backed up master.cf -> $MASTER_BACKUP"; }
	write_rcpt_map
	# Probe policyd first; Postfix fails open regardless, but say so loudly.
	if ! timeout 3 bash -c 'printf "request=smtpd_access_policy\nprotocol_state=RCPT\nsender=probe@example.com\nrecipient=probe@example.com\n\n" >/dev/tcp/127.0.0.1/10040' 2>/dev/null; then
		log "WARNING: policyd is not answering on 127.0.0.1:10040 — mail will flow (fail-open) but policy checks are inactive"
	fi
	postconf -e "smtpd_recipient_restrictions = $RESTRICTIONS" \
		"unknown_address_reject_code = 550" \
		"smtpd_policy_service_default_action = DUNNO" \
		"mxs_submission_recipient_restrictions = $RESTRICTIONS, permit_sasl_authenticated, reject"
	if postconf -M submission/inet >/dev/null 2>&1 && [[ -n $(postconf -M submission/inet) ]]; then
		postconf -P 'submission/inet/smtpd_recipient_restrictions=$mxs_submission_recipient_restrictions'
	fi
	apply_dkim
	postfix check
	postfix reload
	log "applied"
	;;
revert)
	[[ -f $BACKUP ]] || { log "no backup at $BACKUP — nothing to revert"; exit 1; }
	cp -p "$BACKUP" "$MAIN"
	[[ -f $MASTER_BACKUP ]] && cp -p "$MASTER_BACKUP" "$MASTER"
	revert_dkim
	postfix check
	postfix reload
	log "reverted main.cf (and master.cf if backed up)"
	;;
status)
	postconf smtpd_recipient_restrictions unknown_address_reject_code smtpd_policy_service_default_action \
		mxs_submission_recipient_restrictions
	postconf -P submission/inet/smtpd_recipient_restrictions submission/inet/milter_macro_daemon_name 2>/dev/null || true
	grep -E '^MTA' "$DKIM_CONF" 2>/dev/null || true
	sed -n "/^$DKIM_MARK\$/,/^# end mxs-deliverability\$/p" "$DKIM_SIGNING" 2>/dev/null || true
	;;
*)
	echo "usage: $0 apply|revert|status" >&2
	exit 2
	;;
esac
