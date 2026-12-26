export type Role = "viewer" | "operator" | "approver" | "admin";

export const roles: readonly { value: Role; title: string; can: string }[] = [
  { value: "viewer", title: "Viewer", can: "See connections and migrations" },
  {
    value: "operator",
    title: "Operator",
    can: "See and change connections and migrations",
  },
  {
    value: "approver",
    title: "Approver",
    can: "See and approve migrations, and see the audit log",
  },
  { value: "admin", title: "Admin", can: "Everything, including access" },
];

export type Permission =
  | "connections:read"
  | "connections:write"
  | "migrations:read"
  | "migrations:write"
  | "migrations:approve"
  | "audit:read"
  | "access:manage";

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
  /** Where a target's agent listens, as host:port, or "". */
  agent_address: string;
  /** How a target reaches a source, if not at host and port, or "". */
  replication_address: string;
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

export type Check = {
  id: string;
  status: "pass" | "warning" | "blocker";
  title: string;
  detail: string;
  fix: string;
  evidence: string[];
};

export type Report = {
  verdict: "compatible" | "blocked";
  source_version: string;
  target_version: string;
  databases: string[];
  capacity: {
    data_bytes: number | null;
    databases: number;
    tables: number;
    largest_table: string;
    largest_bytes: number;
  };
  checks: Check[];
};

export type Plan = {
  id: string;
  name: string;
  strategy: "physical" | "logical";
  source_id: string;
  source_name: string;
  target_id: string;
  target_name: string;
  databases: string[];
  created_at: string;
  report: Report | null;
  reported_at: string | null;
  report_stale: boolean;
  /** Where the latest run is, or "" if the plan was never started. */
  run_state: RunStateName | "";
  /** Whether a live run is in progress. */
  replicating: boolean;
};

/** One plan, with details that lists leave out. */
export type Migration = Plan & { run: Run | null };

export type RunStateName =
  | "PREFLIGHT"
  | "BOOTSTRAP"
  | "SYNCING"
  | "READY"
  | "FENCING"
  | "FINAL_VALIDATION"
  | "PROMOTING"
  | "ROUTING"
  | "VERIFYING"
  | "COMPLETED"
  | "FAILED"
  | "ABORTED"
  | "NEEDS_INTERVENTION";

export type Gate = "" | "bootstrap" | "cutover";

export type PlannedServer = {
  name: string;
  host: string;
  port: number;
  version: string;
  system_identifier: string;
};

export type Run = {
  id: string;
  mode: "dry_run" | "live";
  state: RunStateName;
  resume_state: RunStateName | "";
  subject: {
    source: PlannedServer;
    target: PlannedServer;
    databases: string[];
  } | null;
  plan_hash: string;
  needs_approval: Gate;
  abort_requested: boolean;
  abort_forced: boolean;
  last_error: string;
  next_attempt_at: string;
  created_at: string;
  finished_at: string | null;
  can_abort: boolean;
  steps: {
    state: RunStateName;
    attempts: number;
    detail: string;
    started_at: string;
    done_at: string | null;
  }[];
  events: {
    id: number;
    kind: string;
    state: RunStateName;
    message: string;
    created_at: string;
  }[];
};

type Slot = {
  active: boolean;
  wal_status: string;
  retained_bytes: number | null;
};

/** One database of a live logical run. What could not be read is null. */
export type LogicalDatabase = {
  name: string;
  source: {
    position: string;
    slot: Slot | null;
    sender: { state: string } | null;
    /** WAL that the target has not confirmed yet, in bytes. */
    confirmed_behind: number | null;
  } | null;
  source_problem: string;
  target: {
    working: boolean;
    tables: number;
    ready_tables: number;
    apply_errors: number;
    copy_errors: number;
  } | null;
  target_problem: string;
  /** Why replication cannot go on by itself, or "". */
  problem: string;
};

export type LogicalReplication = {
  measured_at: string;
  databases: LogicalDatabase[];
};

/** A live physical run's replication. What could not be read is null. */
export type Replication = {
  measured_at: string;
  agent: {
    phase:
      "idle" | "copying" | "swapping" | "standby" | "failed" | "discarding";
    error: string;
    copied_bytes: number;
    total_bytes: number;
  } | null;
  agent_problem: string;
  source: {
    timeline: number;
    position: string;
    slot: Slot | null;
    sender: {
      state: string;
      replay_behind: number | null;
      replay_delay_ms: number | null;
    } | null;
  } | null;
  source_problem: string;
  target: { timeline: number; replayed: string | null } | null;
  target_problem: string;
  /** Why the two servers do not belong together, or "". */
  problem: string;
};
