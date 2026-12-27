package postgres

import (
	"context"
	"net"
	"net/netip"
	"time"

	"github.com/jackc/pgx/v5"
)

// Client is one session on a server, as pg_stat_activity shows it.
type Client struct {
	Role        string
	Database    string
	Application string
	// Address is not valid for a client that uses the server's Unix socket.
	Address netip.AddrPort
	// Hidden means that this role may not see where the client comes from.
	Hidden      bool
	Replication bool
	Started     time.Time
	// Own marks sessions of DBShift itself.
	Own bool
}

// Clients is who was connected at one moment.
type Clients struct {
	List []Client
	// Address is where the server sees this program. Translated means that
	// something in between changed that, so other sessions from this machine
	// cannot be recognized by their address and port either.
	Address    netip.Addr
	Translated bool
	// Opened is how many sessions the server has counted.
	Opened int64
}

const maxClients = 10_000

func readClients(ctx context.Context, tx pgx.Tx) (*Clients, error) {
	c := &Clients{}
	var address *string
	var port *int32
	err := tx.QueryRow(ctx, `
		SELECT host(client_addr), client_port, (SELECT coalesce(sum(sessions), 0)::bigint FROM pg_stat_database)
		FROM pg_stat_activity WHERE pid = pg_backend_pid()`).Scan(&address, &port, &c.Opened)
	if err != nil {
		return nil, err
	}
	own := addrPort(address, port)
	c.Address = own.Addr()
	local, _ := tx.Conn().PgConn().Conn().LocalAddr().(*net.TCPAddr)
	c.Translated = local == nil || netip.AddrPortFrom(local.AddrPort().Addr().Unmap(), uint16(local.Port)) != own

	// Without pg_monitor, sessions of other roles have no type and no address.
	rows, err := tx.Query(ctx, `
		SELECT usename::text, coalesce(datname::text, ''), coalesce(application_name, ''), host(client_addr), client_port,
		       coalesce(backend_type = 'walsender', false), backend_start,
		       usename = current_user AND (application_name = 'dbshift' OR starts_with(application_name, 'dbshift_'))
		FROM pg_stat_activity
		WHERE usename IS NOT NULL AND (backend_type IN ('client backend', 'walsender') OR backend_type IS NULL AND datname IS NOT NULL)
		LIMIT $1`, maxClients)
	if err != nil {
		return nil, err
	}
	c.List, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (Client, error) {
		var one Client
		var address *string
		var port *int32
		var started *time.Time
		var own *bool
		err := row.Scan(&one.Role, &one.Database, &one.Application, &address, &port, &one.Replication, &started, &own)
		one.Address, one.Hidden = addrPort(address, port), port == nil
		one.Own = own != nil && *own
		if started != nil {
			one.Started = *started
		}
		return one, err
	})
	return c, err
}

func addrPort(address *string, port *int32) netip.AddrPort {
	if address == nil || port == nil {
		return netip.AddrPort{}
	}
	parsed, err := netip.ParseAddr(*address)
	if err != nil {
		return netip.AddrPort{}
	}
	return netip.AddrPortFrom(parsed.Unmap().WithZone(""), uint16(*port))
}
