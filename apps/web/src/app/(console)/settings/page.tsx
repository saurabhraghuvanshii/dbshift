import type { Metadata } from "next";
import {
  Cell,
  NotLoaded,
  PageHeader,
  Panel,
  RowHeader,
  Section,
  Table,
} from "@/components/ui";
import { load } from "@/lib/api";
import { formatTime } from "@/lib/format";
import type { Token, User } from "@/lib/types";
import { ChangeRole, CreateToken, RevokeToken } from "./access";

export const metadata: Metadata = { title: "Settings" };

function tokenState(token: Token, now: Date): string {
  if (token.revoked_at) return `Revoked ${formatTime(token.revoked_at)}`;
  const expired = new Date(token.expires_at) <= now;
  return `${expired ? "Expired" : "Expires"} ${formatTime(token.expires_at)}`;
}

export default async function SettingsPage() {
  const [users, tokens] = await Promise.all([
    load<{ users: User[] }>("/v1/users"),
    load<{ tokens: Token[] }>("/v1/tokens"),
  ]);
  if (users.state !== "ok" || tokens.state !== "ok") {
    return (
      <>
        <PageHeader title="Settings" />
        <NotLoaded
          state={
            users.state === "forbidden" || tokens.state === "forbidden"
              ? "forbidden"
              : "unavailable"
          }
        />
      </>
    );
  }
  const now = new Date();
  return (
    <>
      <PageHeader title="Settings" />
      <Section title="People">
        <p className="text-secondary mt-1 text-sm">
          People appear here after they first sign in. They have no access until
          you give them a role.
        </p>
        <Table label="People" columns={["Person", "Role", "Last sign-in", ""]}>
          {users.data.users.map((user) => {
            const label = user.email || user.name || user.subject;
            return (
              <tr key={user.id}>
                <RowHeader>
                  {label}
                  <code className="text-secondary mt-1 block text-xs break-all">
                    {user.subject}
                  </code>
                </RowHeader>
                <Cell>{user.role || "No access"}</Cell>
                <Cell>{formatTime(user.last_login_at)}</Cell>
                <Cell>
                  <ChangeRole id={user.id} label={label} role={user.role} />
                </Cell>
              </tr>
            );
          })}
        </Table>
      </Section>
      <Section title="API tokens">
        <p className="text-secondary mt-1 text-sm">
          For scripts. Tokens can never approve anything or manage access.
        </p>
        <CreateToken />
        {tokens.data.tokens.length === 0 ? (
          <Panel>No tokens yet.</Panel>
        ) : (
          <Table
            label="API tokens"
            columns={["Name", "Role", "Created by", "Status", ""]}
          >
            {tokens.data.tokens.map((token) => (
              <tr key={token.id}>
                <RowHeader>{token.name}</RowHeader>
                <Cell>{token.role}</Cell>
                <Cell>{token.created_by}</Cell>
                <Cell>{tokenState(token, now)}</Cell>
                <Cell>
                  {!token.revoked_at && new Date(token.expires_at) > now && (
                    <RevokeToken id={token.id} name={token.name} />
                  )}
                </Cell>
              </tr>
            ))}
          </Table>
        )}
      </Section>
    </>
  );
}
