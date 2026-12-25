"use client";

import { useRouter } from "next/navigation";
import { type ReactNode, useId, useRef, useState } from "react";
import type { Sent } from "@/lib/send";
import {
  buttonStyle,
  ErrorMessage,
  Field,
  Input,
  primaryButtonStyle,
} from "./ui";

/** A button that asks for confirmation and a reason for the audit log. */
export function ReasonDialog({
  trigger,
  title,
  confirm,
  children,
  onConfirm,
}: {
  trigger: string;
  title: string;
  confirm: string;
  children?: ReactNode;
  onConfirm: (form: FormData) => Promise<Sent<unknown>>;
}) {
  const dialog = useRef<HTMLDialogElement>(null);
  const heading = useId();
  const router = useRouter();
  const [error, setError] = useState("");
  const [busy, setBusy] = useState(false);

  return (
    <>
      <button
        type="button"
        className={buttonStyle}
        onClick={() => {
          setError("");
          dialog.current?.showModal();
        }}
      >
        {trigger}
      </button>
      <dialog
        ref={dialog}
        aria-labelledby={heading}
        className="border-line bg-panel text-primary m-auto w-full max-w-md rounded-lg border p-6 backdrop:bg-black/70"
      >
        <form
          className="space-y-4 text-left"
          onSubmit={async (event) => {
            event.preventDefault();
            const form = event.currentTarget;
            setBusy(true);
            const sent = await onConfirm(new FormData(form));
            setBusy(false);
            if (!sent.ok) {
              setError(sent.message);
              return;
            }
            form.reset();
            dialog.current?.close();
            router.refresh();
          }}
        >
          <h2 id={heading} className="font-semibold">
            {title}
          </h2>
          {children}
          <Field label="Reason" hint="Recorded in the audit log">
            <Input name="reason" required maxLength={500} autoComplete="off" />
          </Field>
          <ErrorMessage>{error}</ErrorMessage>
          <div className="flex justify-end gap-2">
            <button
              type="button"
              className={buttonStyle}
              onClick={() => dialog.current?.close()}
            >
              Cancel
            </button>
            <button
              type="submit"
              disabled={busy}
              className={primaryButtonStyle}
            >
              {confirm}
            </button>
          </div>
        </form>
      </dialog>
    </>
  );
}
