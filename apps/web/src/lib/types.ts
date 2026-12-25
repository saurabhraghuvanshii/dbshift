export type Role = "viewer" | "operator" | "approver" | "admin";

export const roles: readonly { value: Role; title: string; can: string }[] = [
  { value: "viewer", title: "Viewer", can: "See connections" },
  { value: "operator", title: "Operator", can: "See and change connections" },
  {
    value: "approver",
    title: "Approver",
    can: "See connections and the audit log",
  },
  { value: "admin", title: "Admin", can: "Everything, including access" },
];

export type Permission =
  "connections:read" | "connections:write" | "audit:read" | "access:manage";

export type Me = {
  id: string;
  label: string;
  role: Role | "";
  subject?: string;
  permissions: Permission[];
};

export type Discovery = {
  system_identifier: string;
  version: string;
  in_recovery: boolean;
  tls: boolean;
  wal_level: string;
  max_wal_senders: number;
  max_replication_slots: number;
  role_superuser: boolean;
  role_replication: boolean;
  databases: { name: string; size_bytes: number | null }[];
  databases_truncated: boolean;
  findings: { code: string; message: string }[];
};

export type Connection = {
  id: string;
  name: string;
  purpose: "source" | "target";
  adapter: string;
  host: string;
  port: number;
  database: string;
  username: string;
  tls_mode: "verify-full" | "disable";
  ca_cert: string;
  discovery: Discovery;
  discovered_at: string;
};

export type Adapter = {
  name: string;
  title: string;
  capabilities: {
    operation: string;
    support: "available" | "planned";
    phase: number;
  }[];
};

export type AuditRecord = {
  id: number;
  occurred_at: string;
  actor_type: string;
  actor_label: string;
  action: string;
  target: string;
  outcome: "success" | "denied" | "failed";
  reason: string;
  detail: Record<string, unknown>;
};

export type User = {
  id: string;
  issuer: string;
  subject: string;
  email: string;
  name: string;
  role: Role | "";
  last_login_at: string;
};

export type Token = {
  id: string;
  name: string;
  role: Role;
  created_by: string;
  expires_at: string;
  revoked_at: string | null;
};
