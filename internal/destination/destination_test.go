package destination

import (
	"errors"
	"net"
	"net/netip"
	"testing"
)

func TestAllows(t *testing.T) {
	p, err := Parse("10.0.0.0/8:5432, 127.0.0.1/32:5000-5010,[fd00::]/8:5432,169.254.0.0/16:80,0.0.0.0/0:9999")
	if err != nil {
		t.Fatal(err)
	}
	for address, want := range map[string]bool{
		"10.1.2.3:5432":          true,
		"10.1.2.3:5433":          false,
		"11.1.2.3:5432":          false,
		"127.0.0.1:5000":         true,
		"127.0.0.1:5010":         true,
		"127.0.0.1:5011":         false,
		"127.0.0.2:5000":         false,
		"[fd00::1]:5432":         true,
		"[fe80::1]:5432":         false,
		"[::ffff:10.1.2.3]:5432": true,  // IPv4 written as IPv6
		"169.254.169.254:80":     false, // allowlisted, still refused
		"0.0.0.0:9999":           false,
		"224.0.0.1:9999":         false,
	} {
		if got := p.Allows(netip.MustParseAddrPort(address)); got != want {
			t.Errorf("%s = %v", address, got)
		}
	}
	if (Policy{}).Allows(netip.MustParseAddrPort("127.0.0.1:5432")) {
		t.Error("empty policy allows a destination")
	}
}

func TestParseRejects(t *testing.T) {
	for _, list := range []string{"10.0.0.0/8", "10.0.0.1:5432", "db.example.com:5432", "10.0.0.0/8:0", "10.0.0.0/8:9-1", "10.0.0.0/8:70000"} {
		if _, err := Parse(list); err == nil {
			t.Errorf("accepted %q", list)
		}
	}
}

func TestDialChecksResolvedAddress(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = listener.Close() }()
	_, port, _ := net.SplitHostPort(listener.Addr().String())

	blocked, _ := Parse("10.0.0.0/8:1-65535")
	if _, err := blocked.DialContext(t.Context(), "tcp", "localhost:"+port); !errors.Is(err, ErrBlocked) {
		t.Errorf("hostname resolving to a blocked address: %v", err)
	}
	allowed, _ := Parse("127.0.0.0/8:1-65535")
	conn, err := allowed.DialContext(t.Context(), "tcp", "127.0.0.1:"+port)
	if err != nil {
		t.Fatal(err)
	}
	_ = conn.Close()
	if _, err := blocked.DialLoopback(t.Context(), "tcp", "10.0.0.1:5432"); !errors.Is(err, ErrBlocked) {
		t.Errorf("non-loopback without TLS: %v", err)
	}
}

func TestResolveOnlyGivesAllowedAddresses(t *testing.T) {
	policy, err := Parse("127.0.0.1/32:5432,192.0.2.0/24:5432")
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		host         string
		port         int
		loopbackOnly bool
		allowed      bool
	}{
		{"127.0.0.1", 5432, true, true}, {"127.0.0.1", 5433, false, false}, {"192.0.2.7", 5432, false, true},
		{"192.0.2.7", 5432, true, false}, {"::ffff:127.0.0.1", 5432, false, true}, {"203.0.113.1", 5432, false, false},
	} {
		address, err := policy.Resolve(t.Context(), c.host, c.port, c.loopbackOnly)
		if (err == nil) != c.allowed || c.allowed && !address.Is4() {
			t.Errorf("%s:%d gave %v, %v", c.host, c.port, address, err)
		}
	}
}
