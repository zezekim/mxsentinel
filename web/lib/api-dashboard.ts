// Typed clients for the endpoints the operations board reads that had no client of
// their own. Everything auth/fetch related comes from @/lib/api; this module only adds
// shapes and URLs.
//
// The DMARC shapes here mirror the local interfaces in web/app/dmarc/* — those pages
// declare them inline. Kept in sync by hand; if one moves, move both.
import { apiGet } from "@/lib/api";

function periodQuery(since?: string, until?: string, extra?: Record<string, string>): string {
  const q = new URLSearchParams();
  if (since) q.set("since", since);
  if (until) q.set("until", until);
  for (const [k, v] of Object.entries(extra ?? {})) q.set(k, v);
  const s = q.toString();
  return s ? `?${s}` : "";
}

// ─── DMARC ────────────────────────────────────────────────────────────────────

export interface DmarcTrendPoint {
  date: string;
  total: number;
  pass: number;
  fail: number;
  pass_rate: number;
}

export function getDmarcTrend(since?: string, until?: string): Promise<{ points: DmarcTrendPoint[] }> {
  return apiGet<{ points: DmarcTrendPoint[] }>(`/v1/dmarc/trend${periodQuery(since, until)}`);
}

export interface DmarcSource {
  source_ip: string;
  ptr: string;
  total: number;
  pass: number;
  fail: number;
  pass_rate: number;
}

export function getDmarcSources(since?: string, until?: string): Promise<{ sources: DmarcSource[] }> {
  return apiGet<{ sources: DmarcSource[] }>(`/v1/dmarc/sources${periodQuery(since, until)}`);
}

// ─── Rejections ───────────────────────────────────────────────────────────────

// Reasons come from the correlation engine's provider-aware classifier, not the raw
// SMTP code — "auth", "reputation", "policy" and so on.
export interface RejectionReason {
  reason: string;
  count: number;
}

export interface RejectionGroup {
  smtp_code: number;
  enhanced_status: string;
  bounce_class: string;
  provider: string;
  reason: string;
  sample: string;
  count: number;
}

export interface RejectionsResponse {
  reasons: RejectionReason[];
  groups: RejectionGroup[];
}

export function getRejections(since?: string, until?: string, limit = 50): Promise<RejectionsResponse> {
  return apiGet<RejectionsResponse>(
    `/v1/analytics/rejections${periodQuery(since, until, { limit: String(limit) })}`,
  );
}
