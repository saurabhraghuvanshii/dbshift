import { cache } from "react";
import { checkComponents } from "./health";

/** Checks the services once per request, however many components ask. */
export const currentHealth = cache(async () => ({
  components: await checkComponents(
    process.env.DBSHIFT_CONTROL_PLANE_URL ?? "http://127.0.0.1:8080",
    process.env.DBSHIFT_GATEWAY_ADMIN_URL ?? "http://127.0.0.1:8081",
  ),
  checkedAt: new Date(),
}));
