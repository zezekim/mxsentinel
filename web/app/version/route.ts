import { NextResponse } from "next/server";

// GET /version — the build the server is currently running.
//
// Deliberately served by the dashboard itself rather than by apid: this answers "is the
// bundle in your browser the one I am serving now", which is a property of the web tier.
// It is also unauthenticated and same-origin, so the check works on the sign-in screen
// and needs no token.
//
// Never cached: a stale answer here defeats the whole mechanism.
export const dynamic = "force-dynamic";
export const revalidate = 0;

export function GET() {
  return NextResponse.json(
    { version: process.env.NEXT_PUBLIC_BUILD_ID ?? "" },
    {
      headers: {
        "Cache-Control": "no-store, no-cache, must-revalidate, max-age=0",
        Pragma: "no-cache",
      },
    },
  );
}
