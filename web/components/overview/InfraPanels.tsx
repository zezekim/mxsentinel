"use client";

import Link from "next/link";
import {
  apiGet,
  getAnomalyRecent,
  getAuthSecurity,
  getRBLStatus,
  getSummary,
  listIncidents,
  type AnomalyRecentResponse,
  type AuthSecurityResponse,
  type DomainsResponse,
  type DomainSummary,
  type Incident,
  type OverallStatus,
  type RBLStatusResponse,
  type SummaryDomainRow,
} from "@/lib/api";
import { getHealthScoreSummary, type HealthScoreSummary } from "@/lib/api-healthscore";
import { getSMTPProbes, type ProbeStatusResponse } from "@/lib/api-smtpprobes";
import Badge from "@/components/Badge";
import { fmtInt, fmtPct } from "@/components/charts";
import { Panel, usePanel } from "./Panel";
import type { Period } from "./DeliveryPanels";

// ─── Domain board ─────────────────────────────────────────────────────────────

interface DomainRow {
  id: string;
  name: string;
  overall: OverallStatus;
  score: number | null;
  grade: string;
  messages: number;
  delivered: number;
  failed: number;
}

interface DomainBoardData {
  rows: DomainRow[];
}

// The centrepiece: one row per sending domain joining what DNS validation, the health
// scorer and the message rollup each know about it. Sorted by volume, because that is
// the order in which a problem matters.
export function DomainBoardPanel({ period, canOpen }: { period: Period; canOpen: boolean }) {
  const state = usePanel<DomainBoardData>(async () => {
    const [domains, scores, summary] = await Promise.allSettled([
      apiGet<DomainsResponse>("/v1/domains"),
      getHealthScoreSummary(),
      getSummary(period.since, period.until, 100),
    ]);

    const dList: DomainSummary[] = domains.status === "fulfilled" ? domains.value.domains : [];
    const sList: HealthScoreSummary | null = scores.status === "fulfilled" ? scores.value : null;
    const vList: SummaryDomainRow[] = summary.status === "fulfilled" ? (summary.value.summary.top_domains ?? []) : [];

    const byName = new Map<string, DomainRow>();
    for (const d of dList) {
      byName.set(d.name.toLowerCase(), {
        id: d.id,
        name: d.name,
        overall: d.overall,
        score: null,
        grade: "",
        messages: 0,
        delivered: 0,
        failed: 0,
      });
    }
    for (const s of sList?.domains ?? []) {
      const row = byName.get(s.domain.toLowerCase());
      if (row && s.has_data) {
        row.score = s.score;
        row.grade = s.grade;
      }
    }
    // Volume can name a domain that was never registered for monitoring — that is worth
    // seeing, not hiding, so it joins the board with an unknown DNS status.
    for (const v of vList) {
      const key = v.domain.toLowerCase();
      const row = byName.get(key) ?? {
        id: "",
        name: v.domain,
        overall: "unknown" as OverallStatus,
        score: null,
        grade: "",
        messages: 0,
        delivered: 0,
        failed: 0,
      };
      row.messages = v.total;
      row.delivered = v.delivered;
      row.failed = v.bounced + v.rejected;
      byName.set(key, row);
    }

    return {
      rows: [...byName.values()].sort((a, b) => b.messages - a.messages || a.name.localeCompare(b.name)),
    };
  }, [period.since, period.until]);

  return (
    <Panel
      title="Domain board"
      state={state}
      wide
      isEmpty={(d) => d.rows.length === 0}
      empty="No domains configured yet."
      href={canOpen ? "/domains" : undefined}
      hrefLabel="All domains"
      tools={<span className="unit-note">messages · this period</span>}
    >
      {(d) => (
        <div className="table-wrap">
          <table className="board-table">
            <thead>
              <tr>
                <th>Domain</th>
                <th>DNS</th>
                <th className="num">Health</th>
                <th className="num">Messages</th>
                <th className="num">Delivered</th>
                <th className="num">Failed</th>
                <th>Delivery</th>
              </tr>
            </thead>
            <tbody>
              {d.rows.slice(0, 20).map((r) => {
                const rate = r.messages > 0 ? r.delivered / r.messages : null;
                return (
                  <tr key={r.name}>
                    <td className="cell-name">
                      {canOpen && r.id ? <Link href={`/domains/${r.id}`}>{r.name}</Link> : r.name}
                    </td>
                    <td><Badge kind="status" value={r.overall} /></td>
                    <td className="num">
                      {r.score === null ? (
                        <span className="dim">—</span>
                      ) : (
                        <>
                          {Math.round(r.score)}
                          <span className="grade">{r.grade}</span>
                        </>
                      )}
                    </td>
                    <td className="num">{r.messages ? fmtInt(r.messages) : <span className="dim">0</span>}</td>
                    <td className="num">{rate === null ? <span className="dim">—</span> : fmtPct(rate, 1)}</td>
                    <td className="num">{r.failed ? fmtInt(r.failed) : <span className="dim">0</span>}</td>
                    <td className="cell-meter">
                      {/* An inline track rather than a number repeated as colour: the
                          figure is already in the Delivered column, so this only has to
                          make the row scannable at a glance. */}
                      {rate === null ? null : (
                        <span className="row-meter">
                          <span
                            className={`row-meter-fill tone-${rate >= 0.95 ? "good" : rate >= 0.85 ? "warn" : "bad"}`}
                            style={{ width: `${rate * 100}%` }}
                          />
                        </span>
                      )}
                    </td>
                  </tr>
                );
              })}
            </tbody>
          </table>
        </div>
      )}
    </Panel>
  );
}

// ─── Egress IP blocklist status ───────────────────────────────────────────────

export function BlocklistPanel({ canOpen }: { canOpen: boolean }) {
  const state = usePanel<RBLStatusResponse>(() => getRBLStatus(), []);

  return (
    <Panel
      title="Egress IP health"
      state={state}
      isEmpty={(d) => (d.ips ?? []).length === 0}
      empty="No egress IPs configured for monitoring."
      href={canOpen ? "/ip-health" : undefined}
      hrefLabel="IP health"
      tools={<span className="unit-note">{state.data?.checked_at ? new Date(state.data.checked_at).toLocaleString() : ""}</span>}
    >
      {(d) => (
        <>
          <table className="mini-table">
            <thead>
              <tr><th>IP</th><th>Status</th><th>Listings</th></tr>
            </thead>
            <tbody>
              {(d.ips ?? []).map((ip) => (
                <tr key={ip.ip}>
                  <td className="mono">{ip.ip}</td>
                  <td>
                    <Badge kind="status" value={!ip.checked ? "unknown" : ip.healthy ? "healthy" : "critical"} />
                  </td>
                  <td>
                    {ip.listings.filter((l) => l.listed).map((l) => l.zone).join(", ") || <span className="dim">clear</span>}
                  </td>
                </tr>
              ))}
            </tbody>
          </table>
          <p className="chart-note">
            {d.summary.healthy} of {d.summary.total_ips} egress IPs clear
            {d.summary.listed > 0 ? ` · ${d.summary.listed} listed` : ""}.
          </p>
        </>
      )}
    </Panel>
  );
}

// ─── Relay endpoint probes ────────────────────────────────────────────────────

export function ProbePanel({ canOpen }: { canOpen: boolean }) {
  const state = usePanel<ProbeStatusResponse>(() => getSMTPProbes(), []);

  return (
    <Panel
      title="Relay endpoints"
      state={state}
      isEmpty={(d) => (d.endpoints ?? []).length === 0}
      empty="No SMTP endpoints probed yet."
      href={canOpen ? "/smtp-probes" : undefined}
      hrefLabel="Probes"
    >
      {(d) => (
        <>
          <table className="mini-table">
            <thead>
              <tr><th>Endpoint</th><th>State</th><th className="num">Latency</th><th className="num">Cert</th></tr>
            </thead>
            <tbody>
              {(d.endpoints ?? []).map((e) => {
                const days = e.tls?.days_until_expiry ?? null;
                return (
                  <tr key={`${e.endpoint.host}:${e.endpoint.port}`}>
                    <td className="mono">{e.endpoint.host}:{e.endpoint.port}</td>
                    <td>
                      <Badge kind="status" value={!e.probed ? "unknown" : e.ok ? "healthy" : "critical"} />
                    </td>
                    <td className="num">{e.probed ? `${fmtInt(e.latency_ms)} ms` : <span className="dim">—</span>}</td>
                    <td className="num">
                      {days === null ? (
                        <span className="dim">—</span>
                      ) : (
                        <span className={days <= 14 ? "is-bad" : days <= 30 ? "is-warn" : undefined}>{days}d</span>
                      )}
                    </td>
                  </tr>
                );
              })}
            </tbody>
          </table>
          <p className="chart-note">
            {d.summary.healthy} healthy · {d.summary.failing} failing
            {d.summary.cert_warnings > 0 ? ` · ${d.summary.cert_warnings} certificate warning(s)` : ""}.
          </p>
        </>
      )}
    </Panel>
  );
}

// ─── Credential security ──────────────────────────────────────────────────────

export function CredentialPanel({ canOpen }: { canOpen: boolean }) {
  const state = usePanel<AuthSecurityResponse>(() => getAuthSecurity(), []);

  return (
    <Panel
      title="Credential security"
      state={state}
      isEmpty={(d) => (d.credentials ?? []).length === 0}
      empty="No credentials flagged."
      href={canOpen ? "/auth-security" : undefined}
      hrefLabel="Auth security"
    >
      {(d) => (
        <table className="mini-table">
          <thead>
            <tr><th>Credential</th><th>Signals</th><th>State</th></tr>
          </thead>
          <tbody>
            {(d.credentials ?? []).slice(0, 10).map((c) => (
              <tr key={c.sasl_username}>
                <td className="mono">{c.sasl_username}</td>
                <td>{c.recent_signals.map((s) => s.signal).join(", ") || <span className="dim">—</span>}</td>
                <td>
                  <Badge kind="status" value={c.locked ? "critical" : "warning"} />
                </td>
              </tr>
            ))}
          </tbody>
        </table>
      )}
    </Panel>
  );
}

// ─── Volume anomalies ─────────────────────────────────────────────────────────

export function VelocityPanel({ canOpen }: { canOpen: boolean }) {
  const state = usePanel<AnomalyRecentResponse>(() => getAnomalyRecent(), []);

  return (
    <Panel
      title="Volume movers"
      state={state}
      isEmpty={(d) => (d.anomalies ?? []).length === 0 && (d.top_movers ?? []).length === 0}
      empty="Volume is tracking its baseline."
      href={canOpen ? "/velocity" : undefined}
      hrefLabel="Velocity"
    >
      {(d) => (
        <table className="mini-table">
          <thead>
            <tr><th>Domain</th><th className="num">Now</th><th className="num">Baseline</th><th className="num">×</th></tr>
          </thead>
          <tbody>
            {(d.anomalies ?? []).slice(0, 5).map((a) => (
              <tr key={`a-${a.sender_domain}-${a.detected_at}`}>
                <td>{a.sender_domain} <span className="badge badge-critical">spike</span></td>
                <td className="num">{fmtInt(a.observed_hour_count)}</td>
                <td className="num">{a.baseline.toFixed(0)}</td>
                <td className="num">{a.factor.toFixed(1)}×</td>
              </tr>
            ))}
            {(d.top_movers ?? []).slice(0, 6).map((m) => (
              <tr key={`m-${m.sender_domain}`}>
                <td>{m.sender_domain}</td>
                <td className="num">{fmtInt(m.current)}</td>
                <td className="num">{m.baseline.toFixed(0)}</td>
                <td className="num">{m.ratio.toFixed(1)}×</td>
              </tr>
            ))}
          </tbody>
        </table>
      )}
    </Panel>
  );
}

// ─── Incidents ────────────────────────────────────────────────────────────────

export function IncidentsPanel() {
  const state = usePanel<{ incidents: Incident[] }>(() => listIncidents({ status: "open", limit: 10 }), []);

  return (
    <Panel
      title="Open incidents"
      state={state}
      isEmpty={(d) => (d.incidents ?? []).length === 0}
      empty="No open incidents."
      href="/incidents"
      hrefLabel="All incidents"
    >
      {(d) => (
        <ul className="incident-list">
          {d.incidents.map((i) => (
            <li key={i.id}>
              <span className={`sev-dot sev-${i.severity}`} aria-hidden="true" />
              <div>
                <Link href="/incidents">{i.title}</Link>
                <div className="incident-meta">
                  {i.domain || "—"} · {i.kind} · {new Date(i.created_at).toLocaleString()}
                </div>
              </div>
            </li>
          ))}
        </ul>
      )}
    </Panel>
  );
}
