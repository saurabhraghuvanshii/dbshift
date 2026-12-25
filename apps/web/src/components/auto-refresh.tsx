"use client";

import { useRouter } from "next/navigation";
import { useEffect } from "react";

const intervalMs = 10_000;

/** Re-renders the server components while the tab is visible. */
export function AutoRefresh() {
  const router = useRouter();
  useEffect(() => {
    const timer = setInterval(() => {
      if (document.visibilityState === "visible") router.refresh();
    }, intervalMs);
    return () => clearInterval(timer);
  }, [router]);
  return null;
}
