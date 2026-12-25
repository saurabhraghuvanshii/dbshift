// Package config loads service settings from environment variables.
package config

import (
	"fmt"
	"net"
	"net/netip"
	"net/url"
	"strconv"
)

// Lookup matches os.Getenv.
type Lookup func(string) string

// ListenAddr reads a host:port setting. The services speak plain HTTP, so
// anything other than a loopback IP address is refused.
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
		return "", fmt.Errorf("%s: %q is not a loopback IP address; services speak plain HTTP", name, host)
	}
	if _, err := strconv.ParseUint(port, 10, 16); err != nil {
		return "", fmt.Errorf("%s: invalid port %q", name, port)
	}
	return addr, nil
}

// Required reads a setting that has no default.
func Required(get Lookup, name string) (string, error) {
	value := get(name)
	if value == "" {
		return "", fmt.Errorf("%s is not set; make bootstrap adds missing settings to .env", name)
	}
	return value, nil
}

// WebURL reads an http or https URL. Plain http is accepted only for loopback
// addresses, because session cookies and sign-in codes travel over it.
func WebURL(get Lookup, name string) (*url.URL, error) {
	value, err := Required(get, name)
	if err != nil {
		return nil, err
	}
	u, err := url.Parse(value)
	if err != nil || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return nil, fmt.Errorf("%s: want an http or https URL", name)
	}
	ip, ipErr := netip.ParseAddr(u.Hostname())
	loopback := u.Hostname() == "localhost" || ipErr == nil && ip.IsLoopback()
	if u.Scheme != "https" && (u.Scheme != "http" || !loopback) {
		return nil, fmt.Errorf("%s: use https, or http with a loopback address", name)
	}
	return u, nil
}
