"use client";

import { useRouter } from "next/navigation";
import { useEffect, useRef } from "react";

/**
 * Reloads the page's data when something happens to the migration. `after` is
 * the last event the page already shows; the browser then keeps track itself
 * and continues there when it has to reconnect.
 */
export function LiveUpdates({ id, after }: { id: string; after: number }) {
  const router = useRouter();
  const last = useRef(after);
  useEffect(() => {
    let source: EventSource | undefined;
    let timer: ReturnType<typeof setTimeout> | undefined;
    const onEvent = (event: MessageEvent) => {
      if (event.lastEventId) last.current = Number(event.lastEventId);
      // Several events often arrive together.
      clearTimeout(timer);
      timer = setTimeout(() => router.refresh(), 100);
    };
    // Browsers allow few connections per server, so hidden tabs give theirs up.
    const connect = () => {
      source?.close();
      source = undefined;
      if (document.visibilityState !== "visible") return;
      source = new EventSource(
        `/v1/migrations/${id}/events?after=${last.current}`,
      );
      source.addEventListener("run", onEvent);
      source.addEventListener("reset", onEvent);
    };
    connect();
    document.addEventListener("visibilitychange", connect);
    return () => {
      document.removeEventListener("visibilitychange", connect);
      source?.close();
      clearTimeout(timer);
    };
  }, [id, router]);
  return null;
}
