# Deliverability hardening (Dec 2026)

Goal: take the relay from **76 % message-level delivery** (7 days to 2026-12-15: 19,377 of
25,441 messages delivered, 5,461 bounced, 603 stuck retrying) to **≥ 95 %**, and suspend bad
actors automatically.

The point of most of this work is to **stop mail that cannot or must not be delivered before
the relay accepts it**, rather than sending it and collecting the rejection. That is how a
relay's deliverability is meant to be measured, and it is what protects the shared IP pool.

## Where the failures came from (7 days)

| Cause | Bounces | Fix | Where |
|---|---|---|---|
| Re-sending to recipients already known not to exist (29.7k suppression entries, never enforced) | 1,904 | `policyd` suppression check | code |
| Individual spamming accounts (13 accounts, mostly script mail from `<cpaneluser>@ocean.squidix.net`), incl. ~700 "rSPAM" rejections at the mail.baby fallback relay | ~1,500 | `abused` per-sender rules + `policyd` | code |
| Null-sender bounces relayed back to `<user>@ocean.squidix.net` / `@cloud1.srvon.com`, which those servers always refuse ("insufficient privileges") | 1,156 | `policyd` DSN-loop check | code |
| Gmail 5.7.26/5.7.27 "unauthenticated": server hostnames have **no SPF**; `squidix.net` has **two** SPF records (= permerror) | ~800 | DNS records below | **DNS** |
| Recipient domains that do not exist / null MX (`example.com`, `example.invalid`, `1008Colonnade.Way`) | ~320 | `reject_unknown_recipient_domain` | host |
| Spam-sink domain resolving to `0.0.0.0` (`deals.health-carereform.com`) | 64 | `policyd` unroutable check | code |
| WHM contact `vps@squidix.org` doesn't exist (loops), its bounces go to `cpanel@serverfukken.squidix.net` (no DNS) | ~200 | relay rejects `@squidix.org` except `dmarc@`; **change the contact address** | host + **WHM** |

## Components

- **`cmd/policyd` / `internal/policy`** — Postfix policy service on `127.0.0.1:10040`, consulted
  at RCPT TO. Each check has its own mode (`MXS_POLICY_*` = `off|dryrun|enforce`). Postfix is
  configured fail-open (`default_action=DUNNO`). Metrics: `mxs_policy_decisions_total{check,outcome}`.
  Suppression enforcement defaults to `invalid_recipient` only (`MXS_POLICY_SUPPRESSION_CATEGORIES`);
  the `hard` category is a catch-all for unclassified 5xx and is too broad to enforce.
- **`cmd/abused` / `internal/abuse`** — per-(SASL login, sender) rules; see
  [`deploy-relay.md` §9.9](deploy-relay.md). `MXS_ABUSE_MODE=dryrun` by default.
- **`sender_suspensions`, `sender_allowlist`** — migration `00031`.
- **Dashboard** — Security → *Abuse & Suspensions*.
- **`deploy/scripts/postfix-deliverability.sh apply|revert|status`** — host Postfix settings.

## Rollout

1. Merge → CI deploys the stack (migration 00031, `policyd`, new `abused` in **dry-run**).
2. On the relay: `deploy/scripts/postfix-deliverability.sh apply`. Watch
   `docker logs -f mxsentinel-policyd-1` and `mail.log` for `NOQUEUE: reject` lines.
   Roll back with `… revert`.
3. Publish the DNS records below.
4. Change the WHM contact email on `serverfukken` and `server4390` from `vps@squidix.org` to
   a real mailbox; fix or retire `serverfukken.squidix.net` (no A record).
5. After 24–48 h of dry-run, review *Abuse & Suspensions*. When the detections look right, set
   `MXS_ABUSE_MODE=enforce` in `deploy/.env` (optionally `MXS_ABUSE_WHM_HOLD=true`) and redeploy.
6. Remove the orphaned NATS consumer left by the old abused:
   `docker exec mxsentinel-nats-1 nats consumer rm SMTP abused -f` (or via `mxctl bus`).

## DNS records to publish

Server hostnames (each sends as `<cpaneluser>@<hostname>` through the relay **and** directly):

```
ocean.squidix.net.        TXT "v=spf1 +a include:sentinel-spf.squidix.net ~all"
server4736.squidix.net.   TXT "v=spf1 +a include:sentinel-spf.squidix.net ~all"
server4227.squidix.net.   TXT "v=spf1 +a include:sentinel-spf.squidix.net ~all"
server3264.squidix.net.   TXT "v=spf1 +a include:sentinel-spf.squidix.net ~all"
server4755.squidix.net.   TXT "v=spf1 +a include:sentinel-spf.squidix.net ~all"
server4563.squidix.net.   TXT "v=spf1 +a include:sentinel-spf.squidix.net ~all"
server4585.squidix.net.   TXT "v=spf1 +a include:sentinel-spf.squidix.net ~all"
server4390.squidix.net.   TXT "v=spf1 +a include:sentinel-spf.squidix.net ~all"
vpsda4615.squidix.net.    TXT "v=spf1 +a include:sentinel-spf.squidix.net ~all"
general.squidix.com.      TXT "v=spf1 +a include:sentinel-spf.squidix.net ~all"
cloud1.srvon.com.         TXT "v=spf1 +a include:sentinel-spf.squidix.net ~all"
```

`squidix.net` currently publishes **two** `v=spf1` records, which makes SPF permerror for every
`@squidix.net` sender. Replace both with one:

```
squidix.net.  TXT "v=spf1 a mx ip4:104.161.38.254 include:relay.mailchannels.net include:sentinel-spf.squidix.net ~all"
```

(Review that `+mx:mailer.squidix.org` from the old second record is still needed; add it back
if so. Stay under SPF's 10-lookup limit.)

## Not fixable at the relay

- **Forwarded mail** (e.g. sbcglobal.net and gmail.com senders via cPanel
  forwarders) fails DMARC at Gmail because the original sender's domain is kept. Enable
  **SRS** in WHM → Exim Configuration Manager on each server.
- **Mailbox full / inactive** (~180/week at Gmail) is the recipient's problem; those are
  correctly retried, then suppressed only for their TTL.

## Port 587 (submission) — required

The cPanel servers relay over port 587. `master.cf` overrides `smtpd_recipient_restrictions`
for the `submission` service, so checks set only in `main.cf` never see that traffic (on
2026-12-16 policyd had made 229 decisions in 19h against ~3,000 relayed messages).
`postfix-deliverability.sh apply` now defines `mxs_submission_recipient_restrictions` and points
`submission/inet/smtpd_recipient_restrictions` at it. Verify with
`postconf -P submission/inet/smtpd_recipient_restrictions`.

## Dead recipient domains (policyd `dead_domain`)

policyd refreshes, every 10 minutes from ClickHouse, the recipient domains whose mail servers
refused or timed out every connection over the last 7 days: at least
`MXS_POLICY_DEAD_MIN_MESSAGES` (3) messages, over at least `MXS_POLICY_DEAD_MIN_SPAN` (12h),
and not one delivery or SMTP reply. Mail to them is rejected at RCPT with `550 5.4.1` instead of
sitting in the queue for 5 days and then bouncing. ClickHouse is optional: without it the check
abstains. `MXS_POLICY_DEADDOMAIN=off|dryrun|enforce`.

## DKIM for server-hostname senders

Script and system mail from the cPanel servers is `From: <user>@<server hostname>` with no SPF
or DKIM, so Gmail refuses it as unauthenticated (5.7.26 — 86 of ~110 DMARC/auth bounces on
2026-12-16). `postfix-deliverability.sh apply` makes OpenDKIM sign it with the relay's published
key `mxs._domainkey.sentinel.squidix.net` (relaxed-aligned for any `*.squidix.net` From), and
tags port-587 sessions `milter_macro_daemon_name=ORIGINATING` with `MTA ORIGINATING` in
opendkim.conf. Publishing SPF for the hostnames is still recommended.

## What the headline rate counts

The message-level outcome queries (overview headline, reports, cPanel metrics) exclude mail that
is not customer mail: bounce notices the relay generated itself (null sender, no SASL login —
each restates a failure already counted) and mail delivered to a local service (inbound DMARC
reports to `dmarcrelay`).
