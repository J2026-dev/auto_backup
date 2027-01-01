// Package target validates outbound destinations shared by storage probes and
// notifications. Private LAN addresses are intentional for self-hosted services.
package target

import (
	"errors"
	"net/netip"
	"net/url"
	"regexp"
	"strconv"
	"strings"
)

var (
	hostname    = regexp.MustCompile(`^[a-zA-Z0-9_-]+(\.[a-zA-Z0-9_-]+)*$`)
	numericHost = regexp.MustCompile(`(?i)^(0x[0-9a-f]+|[0-9]+)(\.(0x[0-9a-f]+|[0-9]+))*$`)
)

func AllowedIP(ip netip.Addr) bool {
	ip = ip.Unmap()
	return ip.Zone() == "" && ip.IsGlobalUnicast() && !(ip.Is4() && ip.As4()[0] == 0) && ip.String() != "100.100.100.200"
}

func ValidHost(host string) bool {
	host = strings.TrimSuffix(strings.ToLower(host), ".")
	if ip, err := netip.ParseAddr(host); err == nil {
		return AllowedIP(ip)
	}
	switch host {
	case "localhost", "localhost.localdomain", "host.docker.internal", "gateway.docker.internal", "metadata", "metadata.google.internal":
		return false
	}
	return hostname.MatchString(host) && !numericHost.MatchString(host) && !strings.HasSuffix(host, ".localhost")
}

func ValidPort(port string) bool {
	n, err := strconv.ParseUint(port, 10, 16)
	return err == nil && n != 0
}

func HTTPURL(raw string) (*url.URL, error) {
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.User != nil ||
		strings.ContainsAny(raw, "#\\") || strings.TrimSpace(raw) != raw || !ValidHost(u.Hostname()) ||
		strings.HasSuffix(u.Host, ":") || (u.Port() != "" && !ValidPort(u.Port())) {
		return nil, errors.New("invalid or disallowed HTTP(S) target")
	}
	return u, nil
}
