import { cookies } from "next/headers";
import { notFound, redirect } from "next/navigation";
import { cache } from "react";
import type { Me } from "./types";

export type Result<T> =
  | { state: "ok"; data: T }
  | { state: "signed-out" | "forbidden" | "missing" | "unavailable" };

/** Calls the control plane as the person viewing the page. */
async function get<T>(path: string): Promise<Result<T>> {
  const cookie = (await cookies()).toString();
  try {
    const response = await fetch(
      new URL(
        path,
        process.env.DBSHIFT_CONTROL_PLANE_URL ?? "http://127.0.0.1:8080",
      ),
      {
        cache: "no-store",
        headers: { cookie },
        signal: AbortSignal.timeout(5000),
      },
    );
    if (response.status === 401) return { state: "signed-out" };
    if (response.status === 403) return { state: "forbidden" };
    if (response.status === 404) return { state: "missing" };
    if (!response.ok) return { state: "unavailable" };
    return { state: "ok", data: (await response.json()) as T };
  } catch {
    return { state: "unavailable" };
  }
}

export const currentUser = cache(() => get<Me>("/v1/me"));

export type Loaded<T> =
  { state: "ok"; data: T } | { state: "forbidden" | "unavailable" };

/** Loads page data. Signed-out visitors and missing records never return. */
export async function load<T>(path: string): Promise<Loaded<T>> {
  const result = await get<T>(path);
  if (result.state === "ok") return result;
  if (result.state === "signed-out") redirect("/sign-in");
  if (result.state === "missing") notFound();
  return { state: result.state };
}
