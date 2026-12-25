import type { Metadata } from "next";
import { redirect } from "next/navigation";
import { ErrorMessage, primaryButtonStyle } from "@/components/ui";
import { currentUser } from "@/lib/api";

export const metadata: Metadata = { title: "Sign in" };

const messages: Record<string, string> = {
  expired: "That sign-in took too long or was already used. Try again.",
  refused: "The identity provider did not confirm who you are. Try again.",
  provider_unavailable: "The identity provider is not responding.",
  busy: "Too many sign-in attempts. Wait a few seconds and try again.",
  unavailable: "DBShift could not save your session. Try again shortly.",
};

export default async function SignInPage({
  searchParams,
}: {
  searchParams: Promise<{ error?: string | string[] }>;
}) {
  const [{ error }, user] = await Promise.all([searchParams, currentUser()]);
  if (user.state === "ok") redirect("/");
  const message = typeof error === "string" ? messages[error] : undefined;
  // Absolute, because sign-in only works on the address the provider knows.
  const publicUrl = process.env.DBSHIFT_PUBLIC_URL ?? "http://127.0.0.1:3000";
  return (
    <main className="flex min-h-screen items-center justify-center p-6">
      <div className="border-line bg-panel w-full max-w-sm space-y-4 rounded-lg border p-6">
        <h1 className="text-xl font-semibold">DBShift</h1>
        <ErrorMessage>
          {message ??
            (user.state === "unavailable" &&
              "The control plane is not responding.")}
        </ErrorMessage>
        <a
          href={new URL("/auth/login", publicUrl).href}
          className={primaryButtonStyle}
        >
          Sign in
        </a>
      </div>
    </main>
  );
}
