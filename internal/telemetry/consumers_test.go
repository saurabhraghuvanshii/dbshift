package telemetry

import (
	"cmp"
	"net/netip"
	"slices"
	"testing"
	"time"

	"github.com/saurabhraghuvanshii/dbshift/internal/gateway"
	"github.com/saurabhraghuvanshii/dbshift/internal/postgres"
)

func TestConsumersAreToldApart(t *testing.T) {
	now := time.Now()
	at := netip.MustParseAddrPort
	ago := func(d time.Duration) *time.Time { t := now.Add(-d); return &t }
	server := func(translated bool, list ...postgres.Client) *postgres.Clients {
		return &postgres.Clients{Address: netip.MustParseAddr("10.0.0.1"), Translated: translated, List: list}
	}
	app := func(address string) postgres.Client {
		c := postgres.Client{Role: "app", Database: "shop", Application: "web"}
		if address != "" {
			c.Address = at(address)
		}
		return c
	}
	with := func(sessions ...gateway.Session) *proxy {
		return &proxy{Endpoints: map[string]bool{"here": true}, Sessions: gateway.Sessions{Sessions: sessions, LookupRoles: []string{"lookup"}}}
	}
	session := gateway.Session{Endpoint: "here", Client: at("10.9.9.9:1"), Server: at("10.0.0.1:5000")}
	elsewhere, ended, longAgo, pooled := session, session, session, session
	elsewhere.Endpoint, ended.Ended, longAgo.Ended, pooled.Pool = "elsewhere", ago(time.Second), ago(40*time.Second), true
	own, hidden, lookup := app("10.0.0.1:5000"), app(""), app("10.0.0.1:7000")
	own.Own, hidden.Hidden, lookup.Role = true, true, "lookup"
	truncated, silent := with(), with()
	truncated.Sessions.Truncated, silent.Problem = true, "no answer"
	apps := with()
	apps.Sessions.PoolClients = []gateway.PoolClient{
		{Endpoint: "here", Address: netip.MustParseAddr("10.9.9.9"), Role: "app", Database: "shop", Connections: 7, Connected: true},
		{Endpoint: "elsewhere", Address: netip.MustParseAddr("10.9.9.9"), Role: "other", Connections: 1, Connected: true},
	}

	for name, test := range map[string]struct {
		clients *postgres.Clients
		proxy   *proxy
		want    []string // via address role connections
	}{
		"no gateway":                        {server(true, app("10.0.0.1:5000")), nil, []string{"direct 10.0.0.1 app 1"}},
		"another machine":                   {server(true, app("10.0.0.2:5000")), with(), []string{"direct 10.0.0.2 app 1"}},
		"the server itself":                 {server(false, app("")), with(), []string{"direct invalid IP app 1"}},
		"through the gateway":               {server(false, app("10.0.0.1:5000")), with(session), []string{"gateway 10.9.9.9 app 1"}},
		"through another endpoint":          {server(false, app("10.0.0.1:5000")), with(elsewhere), []string{"gateway 10.9.9.9 app 1"}},
		"next to the gateway":               {server(false, app("10.0.0.1:6000"), app("10.0.0.1:5000")), with(session), []string{"direct 10.0.0.1 app 1", "gateway 10.9.9.9 app 1"}},
		"ended since":                       {server(false, app("10.0.0.1:5000")), with(ended), []string{"gateway 10.9.9.9 app 1"}},
		"someone else has the port now":     {server(false, app("10.0.0.1:5000")), with(longAgo), []string{"direct 10.0.0.1 app 1", "gateway 10.9.9.9  0"}},
		"the port was used twice":           {server(false, app("10.0.0.1:5000")), with(longAgo, func() gateway.Session { s := session; s.Started = now; s.Client = at("10.8.8.8:1"); return s }()), []string{"gateway 10.8.8.8 app 1"}},
		"addresses are translated":          {server(true, app("10.0.0.1:5000"), app("10.0.0.2:1")), with(func() gateway.Session { s := session; s.Server = at("127.0.0.1:9"); return s }()), []string{"direct 10.0.0.2 app 1", "gateway 10.9.9.9  1", "unclear 10.0.0.1 app 1"}},
		"translated, looking up passwords":  {server(true, lookup), with(elsewhere), nil},
		"translated, but gateway is unused": {server(true, app("10.0.0.1:5000")), with(), []string{"direct 10.0.0.1 app 1"}},
		"translated, unused for a while":    {server(true, app("10.0.0.1:5000")), with(func() gateway.Session { s := longAgo; s.Server = at("127.0.0.1:9"); return s }()), []string{"direct 10.0.0.1 app 1", "gateway 10.9.9.9  0"}},
		"the gateway forgot some":           {server(false, app("10.0.0.1:5000")), truncated, []string{"unclear 10.0.0.1 app 1"}},
		"the gateway does not answer":       {server(false, app("10.0.0.1:5000"), app("10.0.0.2:1")), silent, []string{"direct 10.0.0.2 app 1"}},
		"no right to see where":             {server(false, hidden), with(), []string{"unclear invalid IP app 1"}},
		"DBShift":                           {server(false, own), with(), nil},
		"only the gateway saw it":           {server(false), with(ended), []string{"gateway 10.9.9.9  0"}},
		"only the gateway, other server":    {server(false), with(elsewhere), nil},
		"a pool and its applications":       {server(false, app("10.0.0.1:5000")), func() *proxy { p := *apps; p.Sessions.Sessions = []gateway.Session{pooled}; return &p }(), []string{"pool 10.9.9.9 app 7"}},
		"maybe a pool's":                    {server(false, app("10.0.0.1:5000")), with(func() gateway.Session { s := session; s.Unsure = true; return s }()), nil},
		"several connections of one client": {server(false, app("10.0.0.2:1"), app("10.0.0.2:2")), with(), []string{"direct 10.0.0.2 app 2"}},
	} {
		t.Run(name, func(t *testing.T) {
			var got []string
			for _, c := range consumers(test.clients, test.proxy, now) {
				got = append(got, c.Via+" "+c.Address.String()+" "+c.Role+" "+string(rune('0'+c.Connections)))
			}
			slices.SortFunc(got, cmp.Compare[string])
			if !slices.Equal(got, test.want) {
				t.Errorf("got %q, want %q", got, test.want)
			}
		})
	}
}
