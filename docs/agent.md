# The target agent

A physical migration replaces the target's whole data directory, which cannot be done over SQL. `dbshift-agent` is a small program that runs beside the target PostgreSQL and does it. Only a target needs one, and dry runs work without it.

## What it does

It accepts three commands: report status, copy the source, and put the original back. It never runs text it was sent.

1. It copies the source with `pg_basebackup` into `<data directory>.dbshift-new`, checks the copy with `pg_verifybackup`, and confirms that it came from the approved server.
2. It keeps the target's own `postgresql.conf`, `postgresql.auto.conf`, `pg_hba.conf` and `pg_ident.conf`, and makes the copy a standby.
3. It stops PostgreSQL, renames the original to `<data directory>.dbshift-original`, moves the copy into place and starts it.

Aborting the run stops the standby, puts the original back, and deletes the copy and the stored source password.

## Before you install it

- **The agent starts and stops PostgreSQL.** Disable the server's own service, such as systemd's `postgresql.service`. When the agent stops, so does PostgreSQL.
- Run it as the user that owns the data directory, not as root.
- That user must be able to write to the directory above the data directory. The data directory must not be a mount point or a link.
- The disk needs room for the original and the copy together. The checks require the size of the data plus a fifth, plus 1 GiB.
- Settings in other files inside the data directory, such as an `include_dir`, are not carried over. Keep them outside it.

## Settings

| Variable                                           | Meaning                                                              |
| -------------------------------------------------- | -------------------------------------------------------------------- |
| `DBSHIFT_AGENT_DATA_DIR`                           | The target's data directory                                          |
| `DBSHIFT_AGENT_STATE_DIR`                          | A private directory for the agent, outside the data directory        |
| `DBSHIFT_AGENT_CA_FILE`                            | CA that signed the control plane's certificate                       |
| `DBSHIFT_AGENT_CERT_FILE`, `DBSHIFT_AGENT_KEY_FILE` | The agent's own certificate, for the name or address DBShift uses    |
| `DBSHIFT_AGENT_ADDR`                               | Listen address, default `127.0.0.1:7443`                             |
| `DBSHIFT_AGENT_BIN_DIR`                            | Where PostgreSQL's programs are, if not on the `PATH`                |
| `DBSHIFT_AGENT_POSTGRES_OPTIONS`                   | Options for every start of the server, such as `-c config_file=...`  |

The control plane needs `DBSHIFT_AGENT_CA_FILE`, `DBSHIFT_AGENT_CLIENT_CERT_FILE` and `DBSHIFT_AGENT_CLIENT_KEY_FILE`.

Use a CA only for DBShift. The agent obeys every client certificate it signed. Give agents certificates with `serverAuth` only, so that one agent cannot command another. `scripts/lab-certs.sh` shows how. Certificates are read again for each connection by the control plane; restart the agent to change its own.

## Connect it

- Add the agent's port to `DBSHIFT_ALLOWED_DESTINATIONS`.
- In the target connection, enter the **Agent address**. DBShift saves it only if the agent looks after that very server.
- The target connects to the source by itself. If it needs another address than DBShift does, enter it as **Replication address** in the source connection. The source's certificate must cover that name.
- The source's `pg_hba.conf` must let the target in, for example:

  ```
  hostssl replication dbshift 10.0.0.5/32 scram-sha-256
  ```

## After a crash

The agent records each phase before it acts, and continues from what is on disk. A copy that was interrupted starts again from the beginning. If the agent cannot finish a swap, it keeps trying and logs why.
