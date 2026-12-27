import Link from "next/link";
import { Panel } from "@/components/ui";
import { formatTime } from "@/lib/format";
import type { AlertRecord } from "@/lib/types";

export function Alerts({
  alerts,
  label,
  none,
  link = true,
}: {
  alerts: AlertRecord[];
  label: string;
  none: string;
  /** Whether to name and link the server of each alert. */
  link?: boolean;
}) {
  if (alerts.length === 0) return <Panel>{none}</Panel>;
  return (
    <Panel>
      <ul aria-label={label} className="space-y-3">
        {alerts.map((alert) => (
          <li key={alert.id}>
            <p>
              {alert.resolved_at ? (
                <span className="text-good">✓ Resolved</span>
              ) : alert.severity === "critical" ? (
                <span className="text-bad">✕ Critical</span>
              ) : (
                <span className="text-warn">! Warning</span>
              )}
              {link && (
                <>
                  {" "}
                  <Link
                    href={`/replication/${alert.connection_id}`}
                    className="underline"
                  >
                    {alert.connection_name}
                  </Link>
                </>
              )}
            </p>
            <p className="mt-1 break-words">{alert.message}</p>
            <p className="text-secondary mt-1 text-xs">
              Since {formatTime(alert.opened_at)}
              {alert.resolved_at && `, until ${formatTime(alert.resolved_at)}`}
            </p>
          </li>
        ))}
      </ul>
    </Panel>
  );
}
