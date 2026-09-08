"use client";

import { useEffect, useMemo, useState } from "react";
import {
  getDeliveryOutcomes,
  getSummary,
  getTimeseries,
  getRole,
  type DeliveryOutcomes,
  type Granularity,
  type SeriesPoint,
  type TenantSummary,
} from "@/lib/api";
import { routeHiddenFor } from "@/components/nav-config";
import {
  BarList,
  Legend,
  OUTCOME_KEYS,
  OUTCOME_LABEL,
  RateChart,
  TrendChart,
  fmtInt,
  fmtPct,
} from "@/components/charts";
import { Band, Panel, usePanel } from "@/components/overview/Panel";
import { CommandStrip } from "@/components/overview/CommandStrip";
import {
  BounceCategoryPanel,
  MessageFatePanel,
  PlacementPanel,
  ProviderMixPanel,
  RejectionReasonsPanel,
  RetryPressurePanel,
  type Period,
} from "@/components/overview/DeliveryPanels";
import {
  AuthenticationPanel,
  DmarcSourcesPanel,
  DmarcTrendPanel,
  ReputationPanel,
} from "@/components/overview/AuthPanels";
import {
  BlocklistPanel,
  CredentialPanel,
  DomainBoardPanel,
  IncidentsPanel,
  ProbePanel,
  VelocityPanel,
} from "@/components/overview/InfraPanels";

const RANGES = [
  { key: "24h", label: "24 hours", days: 1 },
  { key: "7d", label: "7 days", days: 7 },
  { key: "30d", label: "30 days", days: 30 },
  { key: "90d", label: "90 days", days: 90 },
] as const;

type RangeKey = (typeof RANGES)[number]["key"];

// Routes the board links out to. A viewer session cannot open several of them, so the
// links are resolved once against the role rather than per panel.
const LINKED_ROUTES = [
  "/domains",
  "/dmarc",
  "/reputation",
  "/ip-health",
  "/smtp-probes",
  "/auth-security",
  "/velocity",
  "/inbox-placement",
  "/suppression",
  "/messages",
] as const;

export default function OverviewPage() {
  const [range, setRange] = useState<RangeKey>("30d");
  const [visible, setVisible] = useState<Record<string, boolean>>({});

  useEffect(() => {
    const role = getRole();
    const next: Record<string, boolean> = {};
    for (const r of LINKED_ROUTES) next[r] = !routeHiddenFor(role, r);
    setVisible(next);
  }, []);

  // One filter row scopes the whole board. Panels whose endpoint takes a fixed window
  // rather than a range say so in their own note.
  const period: Period = useMemo(() => {
    const days = RANGES.find((r) => r.key === range)?.days ?? 30;
    const until = new Date();
    const since = new Date(until.getTime() - days * 86400000);
    return { since: since.toISOString(), until: until.toISOString(), days };
  }, [range]);

  const can = (route: string) => visible[route] ?? false;

  return (
    <>
      <div className="page-header">
        <div>
          <h1 className="page-title">Operations board</h1>
          <p className="page-sub">
            Every signal MX Sentinel collects for this tenant, on one screen. Headline
            figures count messages; the trend charts count delivery attempts, and say so.
          </p>
        </div>
        <div className="range-tabs" role="group" aria-label="Time range">
          {RANGES.map((r) => (
            <button
              key={r.key}
              type="button"
              className={`range-tab${range === r.key ? " is-active" : ""}`}
              aria-pressed={range === r.key}
              onClick={() => setRange(r.key)}
            >
              {r.label}
            </button>
          ))}
        </div>
      </div>

      <CommandStrip period={period} />

      <Band
        title="Delivery"
        note="How much mail got through, and what it cost in retries."
      >
        <MessageFatePanel period={period} />
        <RetryPressurePanel period={period} />
        <ProviderMixPanel period={period} />
        <PlacementPanel canOpen={can("/inbox-placement")} />
      </Band>

      <TrafficPanel period={period} range={range} />

      <Band title="Domains" note="DNS posture, health score and volume, joined per sending domain.">
        <DomainBoardPanel period={period} canOpen={can("/domains")} />
        <TopDomainsPanel period={period} />
      </Band>

      <Band
        title="Authentication"
        note="What receivers report back about mail claiming to be from your domains. Counts are the messages named in DMARC aggregate reports."
      >
        <AuthenticationPanel period={period} canOpen={can("/dmarc")} />
        <DmarcTrendPanel period={period} canOpen={can("/dmarc")} />
        <DmarcSourcesPanel period={period} canOpen={can("/dmarc")} />
        <ReputationPanel canOpen={can("/reputation")} />
      </Band>

      <Band title="Failures" note="Why mail was refused, and what it did to the suppression list.">
        <RejectionReasonsPanel period={period} canOpen={can("/messages")} />
        <BounceCategoryPanel period={period} canOpen={can("/suppression")} />
      </Band>

      <Band title="Infrastructure & security" note="The relay itself, and who is using it.">
        <BlocklistPanel canOpen={can("/ip-health")} />
        <ProbePanel canOpen={can("/smtp-probes")} />
        <CredentialPanel canOpen={can("/auth-security")} />
        <VelocityPanel canOpen={can("/velocity")} />
        <IncidentsPanel />
      </Band>
    </>
  );
}

// ─── Traffic (attempt-level) ──────────────────────────────────────────────────

interface TrafficData {
  points: SeriesPoint[];
  granularity: Granularity;
  outcomes: DeliveryOutcomes | null;
}

// The one attempt-level view on the board, kept full width and labelled loudly. Every
// other panel counts messages; mixing the two silently is the mistake this page exists
// to avoid.
function TrafficPanel({ period, range }: { period: Period; range: RangeKey }) {
  const [showTable, setShowTable] = useState(false);
  const state = usePanel<TrafficData>(async () => {
    const [ts, oc] = await Promise.allSettled([
      getTimeseries(period.since, period.until),
      getDeliveryOutcomes(period.since, period.until),
    ]);
    if (ts.status === "rejected") throw ts.reason;
    return {
      points: ts.value.points,
      granularity: ts.value.granularity,
      outcomes: oc.status === "fulfilled" ? oc.value : null,
    };
  }, [period.since, period.until]);

  const { data } = state;
  const attemptRate = useMemo(() => {
    if (!data) return 0;
    let delivered = 0;
    let total = 0;
    for (const p of data.points) {
      delivered += p.delivered;
      total += p.total;
    }
    return total > 0 ? delivered / total : 0;
  }, [data]);

  const label = RANGES.find((r) => r.key === range)?.label ?? "";

  return (
    <>
      <div className="band-head">
        <h2 className="band-title">Traffic</h2>
        <p className="band-note">
          Delivery <em>attempts</em> over the last {label} — a retried message appears once
          per attempt. This is the only attempt-level view on the board.
        </p>
      </div>

      <section className="card panel panel-wide" aria-busy={state.loading}>
        <div className="card-header">
          <h2>Delivery attempts by outcome</h2>
          <div className="chart-header-tools">
            <Legend keys={OUTCOME_KEYS} />
            {data && (
              <button type="button" className="btn btn-ghost btn-sm" onClick={() => setShowTable((v) => !v)}>
                {showTable ? "Chart" : "Table"}
              </button>
            )}
          </div>
        </div>
        <div className="card-body">
          {state.error && !data && <p className="panel-msg is-error">{state.error}</p>}
          {!data && state.loading && <p className="panel-msg">Loading…</p>}
          {data && (
            <div className={state.loading ? "panel-stale" : undefined}>
              {data.points.length === 0 ? (
                <p className="no-results">No delivery attempts in this period.</p>
              ) : showTable ? (
                <div className="table-wrap">
                  <table>
                    <thead>
                      <tr>
                        <th>Bucket</th>
                        {OUTCOME_KEYS.map((k) => (
                          <th key={k}>{OUTCOME_LABEL[k]}</th>
                        ))}
                        <th>Total</th>
                        <th>Rate</th>
                      </tr>
                    </thead>
                    <tbody>
                      {data.points.map((p) => (
                        <tr key={p.bucket}>
                          <td style={{ whiteSpace: "nowrap" }}>{new Date(p.bucket).toLocaleString()}</td>
                          {OUTCOME_KEYS.map((k) => (
                            <td key={k}>{fmtInt(p[k])}</td>
                          ))}
                          <td>{fmtInt(p.total)}</td>
                          <td>{fmtPct(p.delivered_rate)}</td>
                        </tr>
                      ))}
                    </tbody>
                  </table>
                </div>
              ) : (
                <>
                  <TrendChart points={data.points} granularity={data.granularity} />
                  <RateChart points={data.points} granularity={data.granularity} />
                  <p className="chart-note">
                    One bar per {data.granularity === "day" ? "day" : data.granularity === "hour" ? "hour" : "5 minutes"}.
                    Periods with no traffic are omitted rather than drawn as zero.
                  </p>
                </>
              )}

              {data.outcomes && data.outcomes.ever_deferred > 0 && !showTable && (
                <div className="metric-note">
                  <strong>Why this reads worse than the headline.</strong>{" "}
                  <strong>{fmtInt(data.outcomes.ever_deferred)}</strong> messages
                  {" "}({fmtPct(data.outcomes.ever_deferred / Math.max(1, data.outcomes.messages), 1)} of
                  the total) generated <strong>{fmtInt(data.outcomes.deferral_events)}</strong>{" "}
                  deferral events — about{" "}
                  {Math.round(data.outcomes.deferral_events / Math.max(1, data.outcomes.ever_deferred))}{" "}
                  retries each. That is why the attempt-level delivered share
                  ({fmtPct(attemptRate)}) sits below the {fmtPct(data.outcomes.final_delivery_rate)} of
                  messages that actually got through.
                </div>
              )}
            </div>
          )}
        </div>
      </section>
    </>
  );
}

// ─── Top sending domains ──────────────────────────────────────────────────────

function TopDomainsPanel({ period }: { period: Period }) {
  const state = usePanel<TenantSummary>(
    () => getSummary(period.since, period.until, 10).then((r) => r.summary),
    [period.since, period.until],
  );

  return (
    <Panel
      title="Top sending domains"
      state={state}
      isEmpty={(d) => (d.top_domains ?? []).length === 0}
      empty="No sending domains in this period."
      tools={<span className="unit-note">messages</span>}
      table={(d) => (
        <table className="mini-table">
          <thead>
            <tr><th>Domain</th><th>Messages</th><th>Delivered</th><th>Failed</th></tr>
          </thead>
          <tbody>
            {(d.top_domains ?? []).map((r) => (
              <tr key={r.domain}>
                <td>{r.domain}</td>
                <td className="num">{fmtInt(r.total)}</td>
                <td className="num">{fmtPct(r.delivered / Math.max(1, r.total), 1)}</td>
                <td className="num">{fmtInt(r.bounced + r.rejected)}</td>
              </tr>
            ))}
          </tbody>
        </table>
      )}
    >
      {(d) => (
        <BarList
          rows={(d.top_domains ?? []).map((r) => ({
            label: r.domain,
            value: r.total,
            sub: r.total > 0 ? fmtPct(r.delivered / r.total, 0) : undefined,
          }))}
        />
      )}
    </Panel>
  );
}
