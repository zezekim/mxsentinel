// API client for per-sender abuse suspensions (cmd/abused → cmd/policyd).

import { apiGet, apiPost, apiDelete } from "@/lib/api";

export interface SenderSuspension {
  id: string;
  sasl_user: string;
  sender: string;
  mode: "dryrun" | "enforce";
  source: "auto" | "manual";
  rule: string;
  reason: string;
  detail: Record<string, unknown>;
  created_at: string;
  expires_at: string;
  released_at?: string | null;
  released_by?: string;
  whm_held: boolean;
  active: boolean;
}

export interface SenderAllowEntry {
  sasl_user: string;
  sender: string;
  note: string;
  created_by: string;
  created_at: string;
}

export function listSuspensions(activeOnly: boolean): Promise<{ suspensions: SenderSuspension[]; count: number }> {
  return apiGet(`/v1/abuse/suspensions${activeOnly ? "?active=true" : ""}`);
}

export function createSuspension(body: { sasl_user: string; sender: string; hours: number; reason?: string }): Promise<SenderSuspension> {
  return apiPost(`/v1/abuse/suspensions`, body);
}

export function releaseSuspension(id: string, allowlist: boolean, note?: string): Promise<SenderSuspension> {
  return apiPost(`/v1/abuse/suspensions/${encodeURIComponent(id)}/release`, { allowlist, note });
}

export function enforceSuspension(id: string): Promise<{ enforced: boolean }> {
  return apiPost(`/v1/abuse/suspensions/${encodeURIComponent(id)}/enforce`, {});
}

export function listSenderAllowlist(): Promise<{ entries: SenderAllowEntry[]; count: number }> {
  return apiGet(`/v1/abuse/allowlist`);
}

export function removeSenderAllow(sasl_user: string, sender: string): Promise<{ deleted: boolean }> {
  return apiDelete(
    `/v1/abuse/allowlist?sasl_user=${encodeURIComponent(sasl_user)}&sender=${encodeURIComponent(sender)}`,
  );
}
