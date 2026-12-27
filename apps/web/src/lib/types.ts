export type Role = "viewer" | "operator" | "approver" | "admin";

export const roles: readonly { value: Role; title: string; can: string }[] = [
  {
    value: "viewer",
    title: "Viewer",
    can: "See connections, migrations and the gateway",
  },
  {
    value: "operator",
    title: "Operator",
    can: "See and change connections, migrations and the gateway",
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
  | "gateway:read"
  | "gateway:write"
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

type RunSlot = {
  active: boolean;
  wal_status: string;
  retained_bytes: number | null;
};

/** How far a reader of WAL is behind, in bytes, at each stage. */
export type Sender = {
  state: string;
  sent_behind: number | null;
  write_behind: number | null;
  flush_behind: number | null;
  replay_behind: number | null;
  replay_delay_ms: number | null;
};

/** One database of a live logical run. What could not be read is null. */
export type LogicalDatabase = {
  name: string;
  source: {
    position: string;
    slot: RunSlot | null;
    sender: Sender | null;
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
    slot: RunSlot | null;
    sender: Sender | null;
  } | null;
  source_problem: string;
  target: { timeline: number; replayed: string | null } | null;
  target_problem: string;
  /** Why the two servers do not belong together, or "". */
  problem: string;
};

export type Slot = {
  name: string;
  type: "physical" | "logical";
  database: string;
  active: boolean;
  synced: boolean;
  wal_status: string;
  retained_bytes: number | null;
  /** WAL that may still be written before the slot can be lost. */
  safe_bytes: number | null;
  inactive_since: string | null;
};

export type Reader = Sender & {
  pid: number;
  application: string;
  slot: string;
  type: "physical" | "logical" | "";
  sent: string | null;
  written: string | null;
  flushed: string | null;
  replayed: string | null;
};

/** One measurement of a server. What is not known is null. */
export type Measured = {
  server: {
    in_recovery: boolean;
    timeline: number;
    position: string | null;
    full_view: boolean;
    wal_dir_bytes: number | null;
    slot_limit_bytes: number | null;
    archive: {
      mode: "off" | "on" | "always";
      configured: boolean;
      archived: number;
      last_archived: string | null;
      failed: number;
      last_failed: string | null;
      waiting: number | null;
    };
    slots: Slot[];
    senders: Reader[];
  };
  wal_per_second: number | null;
  /** By process ID. */
  replayed_per_second: Record<string, number>;
  disk_free_bytes: number | null;
  disk_total_bytes: number | null;
  agent_problem: string;
};

export type ServerStatus = {
  id: string;
  name: string;
  purpose: "source" | "target";
  measured_at: string | null;
  /** Why the latest attempt failed, or "". */
  problem: string;
  measured: Measured | null;
  limits: { wal_bytes: number; lag_bytes: number };
};

export type AlertRecord = {
  id: number;
  connection_id: string;
  connection_name: string;
  kind: string;
  subject: string;
  severity: "warning" | "critical";
  message: string;
  opened_at: string;
  resolved_at: string | null;
};

export type Sample = {
  at: string;
  kept_bytes: number | null;
  behind_bytes: number | null;
  wal_dir_bytes: number | null;
  wal_per_second: number | null;
};

export type ServerDetail = ServerStatus & {
  /** The migration that made a slot, by slot name. */
  slot_owners: Record<
    string,
    { migration_id: string; migration_name: string; active: boolean }
  >;
  interval_seconds: number;
  samples: Sample[];
  alerts: AlertRecord[];
  resolved: AlertRecord[];
};

export type RouteState = "open" | "closed" | "removed";

export type PoolStatus = {
  epoch: number;
  paused: boolean;
  problem: string;
  clients: number;
  waiting: number;
  /** In seconds. */
  longest_wait: number;
  servers_in_use: number;
  servers_idle: number;
  transactions: number;
};

export type PoolSettings = {
  listen: number;
  mode: "session" | "transaction";
  size: number;
  max_clients: number;
  wait: number;
  user: string;
};

export type RouteSettings = {
  drain_seconds: number;
  max_connections: number;
  pool?: PoolSettings;
};

/** What the gateway says about one of its endpoints. */
export type EndpointStatus = {
  route: {
    id: string;
    name: string;
    listen: number;
    state: RouteState;
    host: string;
    port: number;
    epoch: number;
  };
  listening: boolean;
  /** Set while connections are turned away because the server kept failing. */
  broken: boolean;
  /** When the remaining connections of a closed endpoint end. */
  drain_until: string | null;
  pool: PoolStatus | null;
  /** Null until the gateway has tried the server. */
  reachable: boolean | null;
  checked_at: string | null;
  problem: string;
  active: number;
  total: number;
  refused: number;
  failed: number;
  bytes_in: number;
  bytes_out: number;
};

export type GatewayView = {
  configured: boolean;
  /** Why status is null, or "". */
  problem: string;
  status: {
    started_at: string;
    listen_host: string;
    pooler: { version: string; problem: string };
    endpoints: EndpointStatus[];
  } | null;
  ports: string;
  /** The name applications use, or "" if none was set. */
  host: string;
};

export type Endpoint = {
  id: string;
  name: string;
  /** A reader leads to a standby, which can be behind. */
  role: "writer" | "reader";
  port: number;
  connection_id: string;
  connection_name: string;
  database: string;
  /** Why the gateway does not follow the current route, or "". */
  problem: string;
  epoch: number;
  state: RouteState;
  backend_host: string;
  backend_port: number;
  settings: RouteSettings;
  changed_at: string;
  /** Null until the gateway has confirmed the current route. */
  acked_at: string | null;
};

export type EndpointDetail = Endpoint & {
  epochs: {
    epoch: number;
    state: RouteState;
    host: string;
    port: number;
    actor: string;
    reason: string;
    created_at: string;
    acked_at: string | null;
  }[];
  gateway: GatewayView;
};

/** When something was last seen. Stale is more than seven days ago. */
export type Seen = "connected" | "recent" | "stale" | "never";

/** A kind of client that was seen on a server. */
export type Consumer = {
  id: number;
  via: "direct" | "gateway" | "pool" | "unclear";
  endpoint_id: string;
  endpoint_name: string;
  /** Empty if hidden, or if a direct client is on the server itself. */
  address: string;
  /** Empty if only the gateway saw it. */
  role: string;
  database: string;
  application: string;
  replication: boolean;
  connections: number;
  first_seen: string;
  last_seen: string;
  state: Exclude<Seen, "never">;
  /** IDs of the declared applications that it fits. */
  declared: string[];
};

/** An application that someone says uses a server. */
export type Dependency = {
  id: string;
  connection_id: string;
  name: string;
  owner: string;
  note: string;
  database: string;
  role: string;
  application: string;
  address: string;
  created_at: string;
  state: Seen;
  last_seen: string | null;
};

/** What the samples of a server can and cannot show. */
export type Coverage = {
  since: string;
  sampled_at: string;
  unwatched_seconds: number;
  opened: number;
  seen: number;
  full_view: boolean;
  gateway_problem: string;
  overflow_at: string | null;
};

export type ServerUse = {
  connection_id: string;
  name: string;
  purpose: "source" | "target";
  /** Why the latest sample failed, or "". */
  problem: string;
  /** Null until the first sample. */
  coverage: Coverage | null;
  consumers: Consumer[];
  dependencies: Dependency[];
};
