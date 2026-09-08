"use client";

import {
  apiGet,
  getReputation,
  type DmarcAnalyticsResponse,
  type ReputationResponse,
} from "@/lib/api";
import { getDmarcSources, getDmarcTrend } from "@/lib/api-dashboard";
import { BarList, Meter, RateLine, fmtInt, fmtPct, toneForRate } from "@/components/charts";
import { Panel, usePanel } from "./Panel";
import type { Period } from "./DeliveryPanels";

interface DmarcAlignment {
  total: number;
  dkim_aligned: number;
  spf_aligned: number;
  dkim_pass_rate: number;
  spf_pass_rate: number;
}

interface DmarcReportsResponse {
  alignment: DmarcAlignment;
}

function periodQS(p: Period): string {
  return `?since=${encodeURIComponent(p.since)}&until=${encodeURIComponent(p.until)}`;
}

// ─── Authentication ───────────────────────────────────────────────────────────

interface AuthData {
  alignment: DmarcAlignment | null;
  analytics: DmarcAnalyticsResponse | null;
}

// Three meters rather than a pie: these are three independent ratios against the same
// limit, not parts of one whole. SPF and DKIM alignment can both be 100% or both 0
// without either constraining the other.
export function AuthenticationPanel({ period, canOpen }: { period: Period; canOpen: boolean }) {
  const state = usePanel<AuthData>(async () => {
    const qs = periodQS(period);
    const [reports, analytics] = await Promise.allSettled([
      apiGet<DmarcReportsResponse>(`/v1/dmarc/reports${qs}&limit=1`),
      apiGet<DmarcAnalyticsResponse>(`/v1/dmarc/analytics${qs}`),
    ]);
    return {
      alignment: reports.status === "fulfilled" ? reports.value.alignment : null,
      analytics: analytics.status === "fulfilled" ? analytics.value : null,
    };
  }, [period.since, period.until]);

  return (
    <Panel
      title="Alignment"
      state={state}
      isEmpty={(d) => !d.analytics?.stats.messages && !d.alignment?.total}
      empty="No DMARC aggregate reports ingested for this period."
      href={canOpen ? "/dmarc" : undefined}
      hrefLabel="DMARC"
    >
      {(d) => {
        const dmarc = d.analytics?.stats.pass_rate ?? 0;
        return (
          <>
            <Meter
              label="DMARC pass"
              value={dmarc}
              tone={toneForRate(dmarc, 0.98, 0.9)}
              caption={
                d.analytics
                  ? `${fmtInt(d.analytics.stats.pass_messages)} of ${fmtInt(d.analytics.stats.messages)} reported messages · ${fmtInt(d.analytics.stats.reports)} reports`
                  : undefined
              }
            />
            {d.alignment && d.alignment.total > 0 && (
              <>
                <Meter
                  label="DKIM aligned"
                  value={d.alignment.dkim_pass_rate}
                  tone={toneForRate(d.alignment.dkim_pass_rate, 0.98, 0.9)}
                  caption={`${fmtInt(d.alignment.dkim_aligned)} of ${fmtInt(d.alignment.total)}`}
                />
                <Meter
                  label="SPF aligned"
                  value={d.alignment.spf_pass_rate}
                  tone={toneForRate(d.alignment.spf_pass_rate, 0.98, 0.9)}
                  caption={`${fmtInt(d.alignment.spf_aligned)} of ${fmtInt(d.alignment.total)}`}
                />
              </>
            )}
            {!!d.analytics?.top_failing_domains?.length && (
              <p className="chart-note">
                Worst domain: <strong>{d.analytics.top_failing_domains[0].domain}</strong> at{" "}
                {fmtPct(d.analytics.top_failing_domains[0].fail_rate, 1)} failing.
              </p>
            )}
          </>
        );
      }}
    </Panel>
  );
}

// ─── DMARC pass-rate trend ────────────────────────────────────────────────────

export function DmarcTrendPanel({ period, canOpen }: { period: Period; canOpen: boolean }) {
  const state = usePanel(() => getDmarcTrend(period.since, period.until), [period.since, period.until]);

  return (
    <Panel
      title="DMARC pass rate"
      state={state}
      isEmpty={(d) => (d.points ?? []).length === 0}
      empty="No DMARC aggregate reports in this period."
      href={canOpen ? "/dmarc" : undefined}
      hrefLabel="DMARC"
      table={(d) => (
        <table className="mini-table">
          <thead>
            <tr><th>Day</th><th>Reported</th><th>Pass</th><th>Fail</th><th>Rate</th></tr>
          </thead>
          <tbody>
            {(d.points ?? []).map((p) => (
              <tr key={p.date}>
                <td>{p.date}</td>
                <td className="num">{fmtInt(p.total)}</td>
                <td className="num">{fmtInt(p.pass)}</td>
                <td className="num">{fmtInt(p.fail)}</td>
                <td className="num">{fmtPct(p.pass_rate, 1)}</td>
              </tr>
            ))}
          </tbody>
        </table>
      )}
    >
      {(d) => (
        <RateLine
          points={(d.points ?? []).map((p) => ({
            label: new Date(`${p.date}T00:00:00Z`).toLocaleDateString(undefined, { month: "short", day: "numeric" }),
            value: p.pass_rate,
          }))}
        />
      )}
    </Panel>
  );
}

// ─── Who is sending as you ────────────────────────────────────────────────────

// Sources are ranked by volume, so the bar carries magnitude and the pass rate rides
// alongside as a figure — an unfamiliar IP high on this list with a low pass rate is
// the shape of someone else sending as your domain.
export function DmarcSourcesPanel({ period, canOpen }: { period: Period; canOpen: boolean }) {
  const state = usePanel(() => getDmarcSources(period.since, period.until), [period.since, period.until]);

  return (
    <Panel
      title="Sending sources"
      state={state}
      isEmpty={(d) => (d.sources ?? []).length === 0}
      empty="No DMARC aggregate reports in this period."
      href={canOpen ? "/dmarc" : undefined}
      hrefLabel="DMARC"
      table={(d) => (
        <table className="mini-table">
          <thead>
            <tr><th>Source IP</th><th>PTR</th><th>Messages</th><th>Pass rate</th></tr>
          </thead>
          <tbody>
            {(d.sources ?? []).slice(0, 15).map((s) => (
              <tr key={s.source_ip}>
                <td className="mono">{s.source_ip}</td>
                <td>{s.ptr || "—"}</td>
                <td className="num">{fmtInt(s.total)}</td>
                <td className="num">{fmtPct(s.pass_rate, 1)}</td>
              </tr>
            ))}
          </tbody>
        </table>
      )}
    >
      {(d) => (
        <BarList
          rows={(d.sources ?? []).slice(0, 8).map((s) => ({
            label: s.ptr || s.source_ip,
            value: s.total,
            sub: fmtPct(s.pass_rate, 0),
          }))}
        />
      )}
    </Panel>
  );
}

// ─── Reputation ───────────────────────────────────────────────────────────────

// A table, not a chart: these are four unrelated measures per domain (two counts, a
// categorical grade, a rate). Past about seven classes carrying meaning, a table beats
// more colour.
export function ReputationPanel({ canOpen }: { canOpen: boolean }) {
  const state = usePanel<ReputationResponse>(() => getReputation(), []);

  return (
    <Panel
      title="Reputation"
      state={state}
      isEmpty={(d) => (d.domains ?? []).length === 0}
      empty="No feedback-loop or Postmaster data yet."
      href={canOpen ? "/reputation" : undefined}
    >
      {(d) => (
        <table className="mini-table">
          <thead>
            <tr><th>Domain</th><th>Complaints 24h</th><th>Total</th><th>Google</th><th>Spam rate</th></tr>
          </thead>
          <tbody>
            {(d.domains ?? []).slice(0, 10).map((r) => (
              <tr key={r.domain}>
                <td>{r.domain}</td>
                <td className="num">{fmtInt(r.complaints_24h)}</td>
                <td className="num">{fmtInt(r.complaints_total)}</td>
                <td>
                  {r.postmaster_reputation ? (
                    <span className={`badge ${repTag(r.postmaster_reputation)}`}>{r.postmaster_reputation}</span>
                  ) : (
                    "—"
                  )}
                </td>
                <td className="num">{r.spam_rate === null ? "—" : fmtPct(r.spam_rate, 2)}</td>
              </tr>
            ))}
          </tbody>
        </table>
      )}
    </Panel>
  );
}

function repTag(v: string): string {
  switch (v.toUpperCase()) {
    case "HIGH":
    case "GOOD":
      return "badge-healthy";
    case "MEDIUM":
      return "badge-warning";
    case "LOW":
    case "BAD":
      return "badge-critical";
    default:
      return "badge-unknown";
  }
}
