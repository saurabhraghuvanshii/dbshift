export type Sent<T> = { ok: true; data: T } | { ok: false; message: string };

const fallback = "Could not reach the control plane. Nothing was confirmed.";

/** Sends a change from the browser. */
export async function send<T = undefined>(
  method: "POST" | "PUT" | "DELETE",
  path: string,
  body?: unknown,
  headers?: Record<string, string>,
): Promise<Sent<T>> {
  try {
    const response = await fetch(path, {
      method,
      headers: body
        ? { "Content-Type": "application/json", ...headers }
        : headers,
      body: body ? JSON.stringify(body) : undefined,
    });
    if (response.status === 204) return { ok: true, data: undefined as T };
    const decoded = (await response.json()) as T & {
      error?: { message?: string };
    };
    return response.ok
      ? { ok: true, data: decoded }
      : { ok: false, message: decoded.error?.message ?? fallback };
  } catch {
    return { ok: false, message: fallback };
  }
}
