"use client";

import { useCallback, useEffect, useState } from "react";
import LoadingError from "@/components/LoadingError";
import {
  listSuspensions,
  createSuspension,
  releaseSuspension,
  enforceSuspension,
  listSenderAllowlist,
  removeSenderAllow,
  type SenderSuspension,
  type SenderAllowEntry,
} from "@/lib/api-abuse";

function fmt(ts?: string | null): string {
  return ts ? new Date(ts).toLocaleString() : "—";
}

function status(s: SenderSuspension): { label: string; cls: string } {
  if (!s.active) return { label: s.released_by === "expired" ? "expired" : "released", cls: "badge-unknown" };
  return s.mode === "enforce" ? { label: "blocking", cls: "badge-critical" } : { label: "dry-run", cls: "badge-warning" };
}

export default function AbusePage() {
  const [activeOnly, setActiveOnly] = useState(true);
  const [rows, setRows] = useState<SenderSuspension[]>([]);
  const [allow, setAllow] = useState<SenderAllowEntry[]>([]);
  const [loading, setLoading] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const [notice, setNotice] = useState<string | null>(null);

  const [sasl, setSasl] = useState("");
  const [sender, setSender] = useState("");
  const [hours, setHours] = useState(24);

  const load = useCallback(() => {
    setLoading(true);
    setError(null);
    Promise.all([listSuspensions(activeOnly), listSenderAllowlist()])
      .then(([s, a]) => {
        setRows(s.suspensions);
        setAllow(a.entries);
      })
      .catch((e: unknown) => setError(e instanceof Error ? e.message : String(e)))
      .finally(() => setLoading(false));
  }, [activeOnly]);

  useEffect(() => {
    load();
  }, [load]);

  async function act(fn: () => Promise<unknown>, msg: string) {
    setNotice(null);
    try {
      await fn();
      setNotice(msg);
      load();
    } catch (e) {
      setError(e instanceof Error ? e.message : String(e));
    }
  }

  async function handleCreate(e: React.FormEvent) {
    e.preventDefault();
    if (!sender.trim()) return;
    await act(() => createSuspension({ sasl_user: sasl.trim(), sender: sender.trim(), hours }), "Sender suspended.");
    setSender("");
  }

  return (
    <>
      <h1>Abuse &amp; Suspensions</h1>
      <p style={{ marginBottom: "0.75rem", color: "#555", fontSize: "0.875rem" }}>
        Senders are scored per <strong>(SMTP login, envelope sender)</strong> pair on message-level outcomes over
        1h / 24h / 7d. A sender whose mail is rejected as spam, or that keeps mailing non-existent recipients, is
        suspended at the relay: the policy service rejects it at RCPT time so the mail never reaches a receiver.
        Suspensions last 24h, then 7d, then 30d for repeat offences. <em>Dry-run</em> rows are detections only —
        click <strong>Enforce</strong> to start blocking, or set <code>MXS_ABUSE_MODE=enforce</code>.
      </p>

      <div style={{ display: "flex", gap: "0.75rem", alignItems: "center", marginBottom: "1rem" }}>
        <label style={{ fontSize: "0.85rem" }}>
          <input type="checkbox" checked={activeOnly} onChange={(e) => setActiveOnly(e.target.checked)} /> Active only
        </label>
        <button type="button" className="badge badge-unknown" style={{ cursor: "pointer", border: "none" }} onClick={load}>
          Refresh
        </button>
      </div>

      {notice && <p className="badge badge-ok" style={{ display: "inline-block", marginBottom: "0.75rem" }}>{notice}</p>}
      <LoadingError loading={loading} error={error} />

      {rows.length === 0 ? (
        <p className="no-results">No {activeOnly ? "active " : ""}suspensions.</p>
      ) : (
        <div className="table-wrap">
          <table>
            <thead>
              <tr>
                <th>Status</th>
                <th>Sender</th>
                <th>Via login</th>
                <th>Why</th>
                <th>Since</th>
                <th>Until</th>
                <th></th>
              </tr>
            </thead>
            <tbody>
              {rows.map((s) => {
                const st = status(s);
                return (
                  <tr key={s.id}>
                    <td>
                      <span className={`badge ${st.cls}`}>{st.label}</span>
                      {s.whm_held && <span className="badge badge-critical" style={{ marginLeft: 4 }}>WHM hold</span>}
                    </td>
                    <td style={{ fontFamily: "monospace" }}>{s.sender}</td>
                    <td style={{ fontFamily: "monospace", fontSize: "0.8rem" }}>{s.sasl_user || "—"}</td>
                    <td style={{ maxWidth: 360 }}>{s.reason}</td>
                    <td style={{ whiteSpace: "nowrap" }}>{fmt(s.created_at)}</td>
                    <td style={{ whiteSpace: "nowrap" }}>{s.active ? fmt(s.expires_at) : fmt(s.released_at)}</td>
                    <td style={{ whiteSpace: "nowrap" }}>
                      {s.active && s.mode === "dryrun" && (
                        <button type="button" className="badge badge-critical" style={{ cursor: "pointer", border: "none", marginRight: 4 }}
                          onClick={() => act(() => enforceSuspension(s.id), `Now blocking ${s.sender}.`)}>
                          Enforce
                        </button>
                      )}
                      {s.active && (
                        <>
                          <button type="button" className="badge badge-ok" style={{ cursor: "pointer", border: "none", marginRight: 4 }}
                            onClick={() => act(() => releaseSuspension(s.id, false), `Released ${s.sender}.`)}>
                            Release
                          </button>
                          <button type="button" className="badge badge-unknown" style={{ cursor: "pointer", border: "none" }}
                            onClick={() => {
                              if (confirm(`Release ${s.sender} and never auto-suspend it again?`)) {
                                act(() => releaseSuspension(s.id, true, "false positive"), `Released and allowlisted ${s.sender}.`);
                              }
                            }}>
                            Release + allowlist
                          </button>
                        </>
                      )}
                    </td>
                  </tr>
                );
              })}
            </tbody>
          </table>
        </div>
      )}

      <h2 style={{ fontSize: "1rem", marginTop: "1.5rem" }}>Suspend a sender manually</h2>
      <form onSubmit={handleCreate} style={{ display: "flex", gap: "0.5rem", flexWrap: "wrap", alignItems: "center", marginBottom: "1rem" }}>
        <input type="email" placeholder="sender@example.com" value={sender} onChange={(e) => setSender(e.target.value)} style={{ padding: "0.4rem", minWidth: 240 }} />
        <input type="text" placeholder="via login, e.g. cpanel-relay@host" value={sasl} onChange={(e) => setSasl(e.target.value)} style={{ padding: "0.4rem", minWidth: 260 }} />
        <select value={hours} onChange={(e) => setHours(Number(e.target.value))} style={{ padding: "0.4rem" }}>
          <option value={24}>24 hours</option>
          <option value={168}>7 days</option>
          <option value={720}>30 days</option>
        </select>
        <button type="submit" className="badge badge-critical" style={{ cursor: "pointer", border: "none" }}>Suspend</button>
      </form>

      <h2 style={{ fontSize: "1rem", marginTop: "1.5rem" }}>Allowlist ({allow.length})</h2>
      {allow.length === 0 ? (
        <p className="no-results">No allowlisted senders.</p>
      ) : (
        <div className="table-wrap">
          <table>
            <thead>
              <tr><th>Sender</th><th>Via login</th><th>Note</th><th>Added</th><th></th></tr>
            </thead>
            <tbody>
              {allow.map((a) => (
                <tr key={`${a.sasl_user}|${a.sender}`}>
                  <td style={{ fontFamily: "monospace" }}>{a.sender}</td>
                  <td style={{ fontFamily: "monospace", fontSize: "0.8rem" }}>{a.sasl_user || "any"}</td>
                  <td>{a.note || "—"}</td>
                  <td style={{ whiteSpace: "nowrap" }}>{fmt(a.created_at)}</td>
                  <td>
                    <button type="button" className="badge badge-unknown" style={{ cursor: "pointer", border: "none" }}
                      onClick={() => act(() => removeSenderAllow(a.sasl_user, a.sender), `Removed ${a.sender} from allowlist.`)}>
                      Remove
                    </button>
                  </td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      )}
    </>
  );
}
