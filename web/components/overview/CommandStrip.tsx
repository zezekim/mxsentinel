"use client";

import {
  apiGet,
  getDeliveryOutcomes,
  getRBLStatus,
  getTimeseries,
  listIncidents,
  type DeliveryOutcomes,
  type DomainsResponse,
} from "@/lib/api";
import { getHealthScoreSummary } from "@/lib/api-healthscore";
import { StatTile, fmtInt, fmtPct } from "@/components/charts";
import { usePanel } from "./Panel";
import type { Period } from "./DeliveryPanels";

interface StripData {
  outcomes: DeliveryOutcomes | null;
  volume: number[];
  score: { score: number; grade: string; rated: number; total: number } | null;
  incidents: { critical: number; total: number };
  ips: { listed: number; total: number } | null;
  domains: number;
}

// The strip answers "is anything wrong right now" in one glance, before any chart.
// Delivery is per message; the sparkline under volume is per attempt-bucket and is
// context for the shape of the period, not a figure to read off.
export function CommandStrip({ period }: { period: Period }) {
  const { data, loading, error } = usePanel<StripData>(async () => {
    const [oc, ts, hs, inc, rbl, dom] = await Promise.allSettled([
      getDeliveryOutcomes(period.since, period.until),
      getTimeseries(period.since, period.until),
      getHealthScoreSummary(),
      listIncidents({ status: "open", limit: 100 }),
      getRBLStatus(),
      apiGet<DomainsResponse>("/v1/domains"),
    ]);

    const incidents = inc.status === "fulfilled" ? inc.value.incidents : [];
    return {
      outcomes: oc.status === "fulfilled" ? oc.value : null,
      volume: ts.status === "fulfilled" ? ts.value.points.map((p) => p.total) : [],
      score:
        hs.status === "fulfilled"
          ? {
              score: hs.value.tenant.score,
              grade: hs.value.tenant.grade,
              rated: hs.value.tenant.domains_rated,
              total: hs.value.tenant.domains_total,
            }
          : null,
      incidents: {
        critical: incidents.filter((i) => i.severity === "critical").length,
        total: incidents.length,
      },
      ips: rbl.status === "fulfilled" ? { listed: rbl.value.summary.listed, total: rbl.value.summary.total_ips } : null,
      domains: dom.status === "fulfilled" ? dom.value.domains.length : 0,
    };
  }, [period.since, period.until]);

  if (error && !data) return <p className="panel-msg is-error">{error}</p>;
  if (!data) return <p className="panel-msg">Loading…</p>;

  const o = data.outcomes;
  const health = data.score;

  return (
    <div className={`stat-cards${loading ? " panel-stale" : ""}`}>
      <StatTile
        label="Messages sent"
        value={fmtInt(o?.messages ?? 0)}
        spark={data.volume.length > 1 ? data.volume.slice(-24) : undefined}
        sub={`across ${fmtInt(data.domains)} monitored domain${data.domains === 1 ? "" : "s"}`}
      />
      <StatTile
        primary
        label="Final delivery"
        value={fmtPct(o?.final_delivery_rate ?? 0)}
        sub={`${fmtInt(o?.delivered_final ?? 0)} messages reached the recipient`}
      />
      <StatTile
        label="First attempt"
        value={fmtPct(o?.first_attempt_rate ?? 0)}
        sub={`${fmtInt(o?.first_attempt_delivered ?? 0)} delivered without a retry`}
      />
      <StatTile
        label="Permanently failed"
        value={fmtInt(o?.permanently_failed ?? 0)}
        tone={(o?.permanent_failure_rate ?? 0) > 0.05 ? "bad" : (o?.permanent_failure_rate ?? 0) > 0.02 ? "warn" : "good"}
        sub={`${fmtPct(o?.permanent_failure_rate ?? 0)} of messages · bounced or rejected`}
      />
      <StatTile
        label="Still retrying"
        value={fmtInt(o?.still_retrying ?? 0)}
        sub={`${fmtInt(o?.deferral_events ?? 0)} deferral events so far`}
      />
      <StatTile
        label="Health score"
        value={health && health.rated > 0 ? `${Math.round(health.score)} ${health.grade}` : "—"}
        tone={!health || health.rated === 0 ? undefined : health.score >= 80 ? "good" : health.score >= 60 ? "warn" : "bad"}
        sub={health ? `${health.rated} of ${health.total} domains rated` : "no score yet"}
      />
      <StatTile
        label="Open incidents"
        value={fmtInt(data.incidents.total)}
        tone={data.incidents.critical > 0 ? "bad" : data.incidents.total > 0 ? "warn" : "good"}
        sub={data.incidents.critical > 0 ? `${data.incidents.critical} critical` : "none critical"}
      />
      <StatTile
        label="Egress IPs listed"
        value={data.ips ? fmtInt(data.ips.listed) : "—"}
        tone={!data.ips ? undefined : data.ips.listed > 0 ? "bad" : "good"}
        sub={data.ips ? `of ${fmtInt(data.ips.total)} monitored` : "not monitored"}
      />
    </div>
  );
}
