// Package config loads service settings from environment variables.
package config

import (
	"fmt"
	"net"
	"net/netip"
	"strconv"
)

// Lookup matches os.Getenv.
type Lookup func(string) string

// ListenAddr reads a host:port setting. Services have no authentication until
// Phase 02, so anything other than a loopback IP address is refused.
func ListenAddr(get Lookup, name, fallback string) (string, error) {
	addr := get(name)
	if addr == "" {
		addr = fallback
	}
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return "", fmt.Errorf("%s: want host:port: %w", name, err)
	}
	ip, err := netip.ParseAddr(host)
	if err != nil || !ip.IsLoopback() {
		return "", fmt.Errorf("%s: %q is not a loopback IP address; services have no authentication yet", name, host)
	}
	if _, err := strconv.ParseUint(port, 10, 16); err != nil {
		return "", fmt.Errorf("%s: invalid port %q", name, port)
	}
	return addr, nil
}
