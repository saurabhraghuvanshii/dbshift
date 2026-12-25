// Package destination limits which addresses DBShift may connect to on a
// user's behalf.
package destination

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// ErrBlocked means the allowlist does not cover an address.
var ErrBlocked = errors.New("destination is not on the allowlist")

type rule struct {
	prefix   netip.Prefix
	min, max uint16
}

// Policy is an allowlist. The zero value allows nothing.
type Policy struct{ rules []rule }

// Parse reads comma-separated CIDR:port or CIDR:low-high entries, such as
// "10.0.0.0/8:5432,[fd00::]/8:5432-5440".
func Parse(list string) (Policy, error) {
	var p Policy
	for entry := range strings.SplitSeq(list, ",") {
		entry = strings.TrimSpace(entry)
		if entry == "" {
			continue
		}
		r, err := parseRule(entry)
		if err != nil {
			return Policy{}, fmt.Errorf("allowed destination %q: %w", entry, err)
		}
		p.rules = append(p.rules, r)
	}
	return p, nil
}

func parseRule(entry string) (rule, error) {
	i := strings.LastIndex(entry, ":")
	if i < 0 {
		return rule{}, errors.New("want CIDR:port")
	}
	prefix, err := netip.ParsePrefix(strings.NewReplacer("[", "", "]", "").Replace(entry[:i]))
	if err != nil {
		return rule{}, errors.New("want CIDR:port")
	}
	low, high, isRange := strings.Cut(entry[i+1:], "-")
	if !isRange {
		high = low
	}
	from, err1 := strconv.ParseUint(low, 10, 16)
	to, err2 := strconv.ParseUint(high, 10, 16)
	if err1 != nil || err2 != nil || from == 0 || from > to {
		return rule{}, errors.New("invalid port")
	}
	return rule{prefix.Masked(), uint16(from), uint16(to)}, nil
}

// Allows checks one resolved address. Link-local addresses, which include
// cloud metadata services, are refused whatever the allowlist says.
func (p Policy) Allows(addr netip.AddrPort) bool {
	ip := addr.Addr().Unmap()
	if ip.Zone() != "" || ip.IsUnspecified() || ip.IsMulticast() || ip.IsLinkLocalUnicast() {
		return false
	}
	for _, r := range p.rules {
		if r.prefix.Contains(ip) && addr.Port() >= r.min && addr.Port() <= r.max {
			return true
		}
	}
	return false
}

// DialContext connects only to allowed addresses. The check runs on the
// address about to be used, after DNS, so a name that changes its answer
// cannot get past it.
func (p Policy) DialContext(ctx context.Context, network, address string) (net.Conn, error) {
	return p.dialer(false).DialContext(ctx, network, address)
}

// DialLoopback is DialContext restricted to this machine, for connections
// without TLS.
func (p Policy) DialLoopback(ctx context.Context, network, address string) (net.Conn, error) {
	return p.dialer(true).DialContext(ctx, network, address)
}

func (p Policy) dialer(loopbackOnly bool) *net.Dialer {
	return &net.Dialer{
		Timeout: 5 * time.Second,
		ControlContext: func(_ context.Context, _, address string, _ syscall.RawConn) error {
			addr, err := netip.ParseAddrPort(address)
			if err != nil || !p.Allows(addr) || loopbackOnly && !addr.Addr().Unmap().IsLoopback() {
				return ErrBlocked
			}
			return nil
		},
	}
}
