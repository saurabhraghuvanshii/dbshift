"use client";

import { useState } from "react";
import { send } from "@/lib/send";

export function SignOut() {
  const [failed, setFailed] = useState(false);
  return (
    <button
      type="button"
      className="hover:text-primary underline"
      onClick={async () => {
        const sent = await send("POST", "/auth/logout");
        // A full reload drops cached pages, then redirects to sign-in.
        if (sent.ok) window.location.reload();
        else setFailed(true);
      }}
    >
      {failed ? "Sign-out failed, try again" : "Sign out"}
    </button>
  );
}
