"use client";

import { useCallback, useEffect, useRef, useState } from "react";
import type { ReactNode } from "react";
import Link from "next/link";

// ─── Per-panel data loading ───────────────────────────────────────────────────

export interface PanelState<T> {
  data: T | null;
  error: string | null;
  loading: boolean;
}

// Each panel owns its own request. The board reads seventeen endpoints and several of
// them are features a given deployment may never have turned on (seed tests, SNDS,
// DMARC ingest) — a single Promise.all would let one empty feature blank the whole
// page. Panels resolve independently and fill in as they land.
//
// On a refetch the previous data is held and re-rendered at reduced opacity rather than
// replaced by a skeleton, so changing the time range doesn't make the board jump.
export function usePanel<T>(load: () => Promise<T>, deps: unknown[]): PanelState<T> & { reload: () => void } {
  const [state, setState] = useState<PanelState<T>>({ data: null, error: null, loading: true });
  const [nonce, setNonce] = useState(0);
  // Keeping the loader in a ref lets callers pass an inline arrow without the effect
  // re-firing on every render; `deps` is the real dependency list.
  const loadRef = useRef(load);
  loadRef.current = load;

  useEffect(() => {
    let live = true;
    setState((s) => ({ ...s, loading: true, error: null }));
    loadRef
      .current()
      .then((d) => {
        if (live) setState({ data: d, error: null, loading: false });
      })
      .catch((e: unknown) => {
        if (live) setState((s) => ({ data: s.data, error: e instanceof Error ? e.message : String(e), loading: false }));
      });
    return () => {
      live = false;
    };
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [...deps, nonce]);

  const reload = useCallback(() => setNonce((n) => n + 1), []);
  return { ...state, reload };
}

// ─── Panel chrome ─────────────────────────────────────────────────────────────

export interface PanelProps<T> {
  title: string;
  state: PanelState<T>;
  /** Right-hand slot in the header: a legend, a link, a unit note. */
  tools?: ReactNode;
  /** Where "open the full view" goes. Hidden when the viewer's role can't reach it. */
  href?: string;
  hrefLabel?: string;
  /** Rendered when the request succeeded but the feature has no data yet. */
  empty?: string;
  isEmpty?: (data: T) => boolean;
  /** The WCAG-clean twin. When given, the panel grows a chart/table toggle. */
  table?: (data: T) => ReactNode;
  children: (data: T) => ReactNode;
  wide?: boolean;
}

export function Panel<T>({
  title,
  state,
  tools,
  href,
  hrefLabel = "Open",
  empty = "No data in this period.",
  isEmpty,
  table,
  children,
  wide,
}: PanelProps<T>) {
  const [showTable, setShowTable] = useState(false);
  const { data, error, loading } = state;
  // A legend and a chart/table toggle describe data. With none, they are chrome for
  // something that isn't there, so an empty panel shows only its title and its link.
  const blank = !data || (isEmpty?.(data) ?? false);

  return (
    <section className={`card panel${wide ? " panel-wide" : ""}`} aria-busy={loading}>
      <div className="card-header">
        <h2>{title}</h2>
        <div className="chart-header-tools">
          {!showTable && !blank && tools}
          {table && !blank && (
            <button type="button" className="btn btn-ghost btn-sm" onClick={() => setShowTable((v) => !v)}>
              {showTable ? "Chart" : "Table"}
            </button>
          )}
          {href && (
            <Link href={href} className="linklike">
              {hrefLabel} →
            </Link>
          )}
        </div>
      </div>
      <div className="card-body">
        {error && !data && <p className="panel-msg is-error">{error}</p>}
        {!error && !data && loading && <p className="panel-msg">Loading…</p>}
        {data && (
          <div className={loading ? "panel-stale" : undefined}>
            {isEmpty?.(data) ? (
              <p className="no-results">{empty}</p>
            ) : showTable && table ? (
              table(data)
            ) : (
              children(data)
            )}
            {error && <p className="panel-msg is-error">{error}</p>}
          </div>
        )}
      </div>
    </section>
  );
}

// A band of panels under one heading. The board is read top-to-bottom by urgency, so
// the bands are named rather than left as an undifferentiated grid.
export function Band({ title, note, children }: { title: string; note?: string; children: ReactNode }) {
  return (
    <>
      <div className="band-head">
        <h2 className="band-title">{title}</h2>
        {note && <p className="band-note">{note}</p>}
      </div>
      <div className="board-grid">{children}</div>
    </>
  );
}
