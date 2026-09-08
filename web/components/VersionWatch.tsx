"use client";

import { useCallback, useEffect, useRef, useState } from "react";

// The build this tab loaded. Inlined at build time (see next.config.mjs), so it is fixed
// for the life of the page — that is the point: it is the "before" side of the comparison.
export const BUILD_ID = process.env.NEXT_PUBLIC_BUILD_ID ?? "dev";

// How often to ask the server what it is running. A deploy is not urgent enough to poll
// hard, and the check that actually matters fires when the tab is brought back to the
// front — that is when someone is about to act on what they see.
const POLL_MS = 5 * 60 * 1000;

export interface VersionState {
  /** The build this tab is running. */
  current: string;
  /** The build the server reports. Equal to `current` until a deploy lands. */
  deployed: string;
  /** True once the two diverge — this tab is running superseded code. */
  stale: boolean;
}

export function useVersionWatch(): VersionState {
  const [deployed, setDeployed] = useState(BUILD_ID);
  const stale = deployed !== BUILD_ID;

  const check = useCallback(async () => {
    try {
      // Same-origin and relative on purpose: this must hit whatever server handed us
      // the page, never NEXT_PUBLIC_API_BASE (apid is a different tier, and in dev it
      // is a different origin entirely).
      const res = await fetch("/version", { cache: "no-store" });
      if (!res.ok) return;
      const body: unknown = await res.json();
      const v = (body as { version?: unknown })?.version;
      if (typeof v === "string" && v) setDeployed(v);
    } catch {
      // Offline, or the container is mid-restart during the very deploy we are watching
      // for. Either way there is nothing to report; the next tick asks again.
    }
  }, []);

  useEffect(() => {
    // Once the answer is known there is nothing left to learn — stop asking.
    if (stale) return;

    let cancelled = false;
    const run = () => {
      if (!cancelled) void check();
    };

    run();
    const timer = setInterval(run, POLL_MS);

    // Two wake-ups, because neither alone covers coming back to the page:
    // visibilitychange fires for a backgrounded tab, but not when you alt-tab to a
    // window whose tab was visible all along — that one only fires window focus.
    const onReveal = () => {
      if (!document.hidden) run();
    };
    document.addEventListener("visibilitychange", onReveal);
    window.addEventListener("focus", run);

    return () => {
      cancelled = true;
      clearInterval(timer);
      document.removeEventListener("visibilitychange", onReveal);
      window.removeEventListener("focus", run);
    };
  }, [check, stale]);

  return { current: BUILD_ID, deployed, stale };
}

// The masthead build chip. Marked when superseded so the state stays discoverable after
// someone dismisses the banner.
export function VersionChip({ state }: { state: VersionState }) {
  return (
    <div className={`version-chip${state.stale ? " is-stale" : ""}`}>
      <dt>Version</dt>
      <dd
        className="mono"
        title={
          state.stale
            ? `This tab is running ${state.current}; the server is now on ${state.deployed}.`
            : `Build ${state.current}`
        }
      >
        {state.current}
        {/* Named, not just tinted — the stale state must not be carried by colour alone. */}
        {state.stale && <span className="version-flag">update ready</span>}
      </dd>
    </div>
  );
}

// The reload prompt. Dismissible — an operator mid-investigation should not be forced to
// throw away what is on screen — but a dismissal only covers the version it was made
// against, so a later deploy asks again.
export function UpdateBanner({ state }: { state: VersionState }) {
  const dismissedFor = useRef<string | null>(null);
  const [, force] = useState(0);

  if (!state.stale || dismissedFor.current === state.deployed) return null;

  return (
    <div className="update-banner" role="status">
      <div className="update-banner-inner">
        <p>
          <strong>A new version of MX Sentinel is available.</strong> Reload to update —
          this tab is still running build <span className="mono">{state.current}</span>.
        </p>
        <div className="update-banner-actions">
          <button type="button" className="btn btn-primary btn-sm" onClick={() => window.location.reload()}>
            Reload
          </button>
          <button
            type="button"
            className="btn btn-ghost btn-sm"
            onClick={() => {
              dismissedFor.current = state.deployed;
              force((n) => n + 1);
            }}
          >
            Not now
          </button>
        </div>
      </div>
    </div>
  );
}
