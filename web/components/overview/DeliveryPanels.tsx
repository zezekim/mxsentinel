"use client";

import {
  getBounces,
  type BounceWindow,
} from "@/lib/api-suppression";
import { getSeedRun, listSeedRuns } from "@/lib/api-inboxplacement";
import { getRejections } from "@/lib/api-dashboard";
import {
  getDeliveryOutcomes,
  getSummary,
  type DeliveryOutcomes,
  type ReportProviderRow,
  type TenantSummary,
} from "@/lib/api";
import {
  BarList,
  Donut,
  Legend,
  MESSAGE_OUTCOME_LABEL,
  Meter,
  OUTCOME,
  OUTCOME_KEYS,
  PLACEMENT,
  PLACEMENT_KEYS,
  PLACEMENT_LABEL,
  ProviderBars,
  StackedRows,
  fmtInt,
  fmtPct,
  toneForRate,
} from "@/components/charts";
import { Panel, usePanel } from "./Panel";

export interface Period {
  since: string;
  until: string;
  days: number;
}

// ─── Message fate ─────────────────────────────────────────────────────────────

// The four buckets partition every message exactly, which is what makes a ring the
// right form here — the parts really do make the whole. The centre carries the final
// delivery rate so the headline never depends on reading arc lengths.
export function MessageFatePanel({ period }: { period: Period }) {
  const state = usePanel<DeliveryOutcomes>(
    () => getDeliveryOutcomes(period.since, period.until),
    [period.since, period.until],
  );

  return (
    <Panel
      title="Message fate"
      state={state}
      isEmpty={(d) => d.messages === 0}
      empty="No messages in this period."
      tools={<span className="unit-note">messages</span>}
      table={(d) => (
        <table className="mini-table">
          <thead>
            <tr><th>Outcome</th><th>Messages</th><th>Share</th></tr>
          </thead>
          <tbody>
            {fateRows(d).map((r) => (
              <tr key={r.key}>
                <td>{r.label}</td>
                <td className="num">{fmtInt(r.value)}</td>
                <td className="num">{fmtPct(r.value / Math.max(1, d.messages), 1)}</td>
              </tr>
            ))}
            <tr className="is-total">
              <td>Total</td>
              <td className="num">{fmtInt(d.messages)}</td>
              <td className="num">100.0%</td>
            </tr>
          </tbody>
        </table>
      )}
    >
      {(d) => (
        <Donut
          slices={fateRows(d)}
          centerValue={fmtPct(d.final_delivery_rate, 1)}
          centerLabel="delivered"
        />
      )}
    </Panel>
  );
}

// Four slices, in severity order, which is also the order they stack everywhere else on
// the board. They partition the total exactly, so the ring is honest part-to-whole.
function fateRows(d: DeliveryOutcomes) {
  return [
    { key: "delivered", label: "Delivered", value: d.delivered_final, color: OUTCOME.delivered },
    { key: "deferred", label: "Still retrying", value: d.still_retrying, color: OUTCOME.deferred },
    { key: "bounced", label: "Bounced", value: d.bounced, color: OUTCOME.bounced },
    { key: "rejected", label: "Rejected", value: d.rejected, color: OUTCOME.rejected },
  ];
}

// ─── Retry pressure ───────────────────────────────────────────────────────────

// Mail can be 99% delivered and still arriving hours late. These three meters are the
// difference between "did it arrive" and "did it arrive promptly".
export function RetryPressurePanel({ period }: { period: Period }) {
  const state = usePanel<DeliveryOutcomes>(
    () => getDeliveryOutcomes(period.since, period.until),
    [period.since, period.until],
  );

  return (
    <Panel
      title="Retry pressure"
      state={state}
      isEmpty={(d) => d.messages === 0}
      empty="No messages in this period."
    >
      {(d) => {
        const retried = d.messages > 0 ? d.ever_deferred / d.messages : 0;
        const perDeferred = d.ever_deferred > 0 ? d.deferral_events / d.ever_deferred : 0;
        return (
          <>
            <Meter
              label="Delivered on the first attempt"
              value={d.first_attempt_rate}
              tone={toneForRate(d.first_attempt_rate, 0.85, 0.6)}
              caption={`${fmtInt(d.first_attempt_delivered)} of ${fmtInt(d.messages)} messages`}
            />
            <Meter
              label="Needed at least one retry"
              value={retried}
              tone={retried <= 0.1 ? "good" : retried <= 0.3 ? "warn" : "bad"}
              caption={`${fmtInt(d.ever_deferred)} messages · ${fmtInt(d.deferral_events)} deferral events`}
            />
            <Meter
              label="Eventually delivered"
              value={d.final_delivery_rate}
              tone={toneForRate(d.final_delivery_rate, 0.95, 0.85)}
              caption={`${fmtInt(d.still_retrying)} still retrying · ${fmtInt(d.permanently_failed)} gave up`}
            />
            {d.ever_deferred > 0 && (
              <p className="chart-note">
                Retried messages averaged <strong>{perDeferred.toFixed(0)}</strong> deferral events each.
                Those retries are what make the attempt-level charts read far worse than this.
              </p>
            )}
          </>
        );
      }}
    </Panel>
  );
}

// ─── Providers ────────────────────────────────────────────────────────────────

export function ProviderMixPanel({ period }: { period: Period }) {
  const state = usePanel<TenantSummary>(
    () => getSummary(period.since, period.until, 8).then((r) => r.summary),
    [period.since, period.until],
  );

  return (
    <Panel
      title="By receiving provider"
      state={state}
      isEmpty={(d) => mergeProviders(d).length === 0}
      empty="No provider data in this period."
      tools={<Legend keys={OUTCOME_KEYS} labels={MESSAGE_OUTCOME_LABEL} />}
      table={(d) => (
        <table className="mini-table">
          <thead>
            <tr><th>Provider</th><th>Messages</th><th>Delivered</th><th>Retrying</th><th>Bounced</th><th>Rejected</th></tr>
          </thead>
          <tbody>
            {mergeProviders(d).map((p) => (
              <tr key={p.provider}>
                <td>{p.provider}</td>
                <td className="num">{fmtInt(p.total)}</td>
                <td className="num">{fmtPct(p.delivered / Math.max(1, p.total), 1)}</td>
                <td className="num">{fmtInt(p.deferred)}</td>
                <td className="num">{fmtInt(p.bounced)}</td>
                <td className="num">{fmtInt(p.rejected)}</td>
              </tr>
            ))}
          </tbody>
        </table>
      )}
    >
      {(d) => (
        <>
          <ProviderBars rows={mergeProviders(d)} labels={MESSAGE_OUTCOME_LABEL} />
          <p className="chart-note">
            Delivered share and message count per provider. A message sent to two
            providers counts once against each.
          </p>
        </>
      )}
    </Panel>
  );
}

// The summary can return the same provider name twice: the report builder relabels a
// blank provider as "other", colliding with the literal "other" the classifier emits.
export function mergeProviders(s: TenantSummary): ReportProviderRow[] {
  const merged = new Map<string, ReportProviderRow>();
  for (const p of s.providers ?? []) {
    const prev = merged.get(p.provider);
    if (prev) {
      prev.delivered += p.delivered;
      prev.deferred += p.deferred;
      prev.bounced += p.bounced;
      prev.rejected += p.rejected;
      prev.total += p.total;
    } else {
      merged.set(p.provider, { ...p });
    }
  }
  return [...merged.values()].filter((p) => p.total > 0).sort((a, b) => b.total - a.total).slice(0, 8);
}

// ─── Inbox placement ──────────────────────────────────────────────────────────

interface PlacementData {
  runName: string;
  runAt: string | null;
  rows: { provider: string; inbox: number; spam: number; missing: number; total: number }[];
}

// Seed tests are relay-wide, not per-customer-domain: they say where mail from this
// relay lands, which is the signal a delivery rate cannot give you. A message counted
// "delivered" can still have landed in spam.
export function PlacementPanel({ canOpen }: { canOpen: boolean }) {
  const state = usePanel<PlacementData>(async () => {
    const { runs } = await listSeedRuns();
    const done = runs.find((r) => r.status === "completed");
    if (!done) return { runName: "", runAt: null, rows: [] };
    const detail = await getSeedRun(done.id);
    return {
      runName: done.name || done.run_tag,
      runAt: done.completed_at,
      rows: (detail.summary?.providers ?? [])
        .filter((p) => p.total > 0)
        .map((p) => ({ provider: p.provider, inbox: p.inbox, spam: p.spam, missing: p.missing, total: p.total })),
    };
  }, []);

  return (
    <Panel
      title="Inbox placement"
      state={state}
      isEmpty={(d) => d.rows.length === 0}
      empty="No completed seed test yet."
      href={canOpen ? "/inbox-placement" : undefined}
      tools={
        <ul className="chart-legend">
          {PLACEMENT_KEYS.map((k) => (
            <li key={k}>
              <span className="chart-swatch" style={{ background: PLACEMENT[k] }} aria-hidden="true" />
              {PLACEMENT_LABEL[k]}
            </li>
          ))}
        </ul>
      }
      table={(d) => (
        <table className="mini-table">
          <thead>
            <tr><th>Provider</th><th>Inbox</th><th>Spam</th><th>Missing</th><th>Seeds</th></tr>
          </thead>
          <tbody>
            {d.rows.map((r) => (
              <tr key={r.provider}>
                <td>{r.provider}</td>
                <td className="num">{fmtPct(r.inbox / Math.max(1, r.total), 0)}</td>
                <td className="num">{fmtInt(r.spam)}</td>
                <td className="num">{fmtInt(r.missing)}</td>
                <td className="num">{fmtInt(r.total)}</td>
              </tr>
            ))}
          </tbody>
        </table>
      )}
    >
      {(d) => (
        <>
          <StackedRows
            rows={d.rows.map((r) => ({
              label: r.provider,
              total: r.total,
              figure: fmtPct(r.inbox / Math.max(1, r.total), 0),
              parts: PLACEMENT_KEYS.map((k) => ({
                key: k,
                value: r[k],
                color: PLACEMENT[k],
                label: PLACEMENT_LABEL[k],
              })),
            }))}
          />
          <p className="chart-note">
            Inbox share per provider from the last completed seed test
            {d.runAt ? ` (${new Date(d.runAt).toLocaleDateString()})` : ""}. Relay-wide, not per domain.
          </p>
        </>
      )}
    </Panel>
  );
}

// ─── Why mail failed ──────────────────────────────────────────────────────────

// Nominal categories: every bar takes the same hue. Colouring them by size would spend
// the identity channel re-encoding what bar length already shows.
export function RejectionReasonsPanel({ period, canOpen }: { period: Period; canOpen: boolean }) {
  const state = usePanel(
    () => getRejections(period.since, period.until, 50),
    [period.since, period.until],
  );

  return (
    <Panel
      title="Rejection reasons"
      state={state}
      isEmpty={(d) => (d.reasons ?? []).length === 0}
      empty="Nothing was rejected in this period."
      href={canOpen ? "/messages?event_type=rejected" : undefined}
      hrefLabel="Messages"
      tools={<span className="unit-note">events</span>}
      table={(d) => (
        <table className="mini-table">
          <thead>
            <tr><th>Code</th><th>Provider</th><th>Reason</th><th>Events</th></tr>
          </thead>
          <tbody>
            {(d.groups ?? []).slice(0, 15).map((g, i) => (
              <tr key={`${g.smtp_code}-${g.enhanced_status}-${i}`}>
                <td className="mono">{g.smtp_code} {g.enhanced_status}</td>
                <td>{g.provider || "—"}</td>
                <td>{g.reason}</td>
                <td className="num">{fmtInt(g.count)}</td>
              </tr>
            ))}
          </tbody>
        </table>
      )}
    >
      {(d) => (
        <BarList
          rows={(d.reasons ?? []).slice(0, 8).map((r) => ({ label: r.reason, value: r.count }))}
        />
      )}
    </Panel>
  );
}

export function BounceCategoryPanel({ period, canOpen }: { period: Period; canOpen: boolean }) {
  // The bounce endpoint takes a fixed window rather than a range, so a 90-day board
  // view still shows 30 days here — said out loud in the note rather than silently.
  const win: BounceWindow = period.days <= 1 ? "24h" : period.days <= 7 ? "7d" : "30d";
  const state = usePanel(() => getBounces(win), [win]);

  return (
    <Panel
      title="Bounce classes"
      state={state}
      isEmpty={(d) => (d.categories ?? []).length === 0}
      empty="No bounces in this window."
      href={canOpen ? "/suppression" : undefined}
      hrefLabel="Suppression"
      tools={<span className="unit-note">last {win}</span>}
      table={(d) => (
        <table className="mini-table">
          <thead>
            <tr><th>Domain</th><th>Sent</th><th>Bounced</th><th>Rate</th></tr>
          </thead>
          <tbody>
            {(d.domain_rates ?? []).slice(0, 12).map((r) => (
              <tr key={r.domain}>
                <td>{r.domain}</td>
                <td className="num">{fmtInt(r.total)}</td>
                <td className="num">{fmtInt(r.bounced)}</td>
                <td className="num">{fmtPct(r.rate, 2)}</td>
              </tr>
            ))}
          </tbody>
        </table>
      )}
    >
      {(d) => (
        <>
          <BarList
            rows={(d.categories ?? [])
              .slice(0, 8)
              .map((c) => ({ label: c.category.replace(/_/g, " "), value: c.count }))}
          />
          <p className="chart-note">
            RFC 3463 classification over the last {win}. Hard bounces and spam blocks feed
            the suppression list automatically.
          </p>
        </>
      )}
    </Panel>
  );
}
