package api

import (
	"net"
	"net/http"
	"net/netip"
	"strings"
)

const maxForwardedForBytes = 4096

func parseTrustedProxies(raw string) []netip.Prefix {
	var proxies []netip.Prefix
	for _, entry := range strings.Split(raw, ",") {
		if prefix, err := netip.ParsePrefix(strings.TrimSpace(entry)); err == nil {
			if prefix.Addr().Is4In6() && prefix.Bits() >= 96 {
				prefix = netip.PrefixFrom(prefix.Addr().Unmap(), prefix.Bits()-96)
			}
			proxies = append(proxies, prefix.Masked())
		}
	}
	return proxies
}

func (s *Server) clientIP(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	peer, err := netip.ParseAddr(host)
	if err != nil {
		return ""
	}
	peer = peer.WithZone("").Unmap()
	trusted := func(ip netip.Addr) bool {
		for _, prefix := range s.trustedProxies {
			if prefix.Contains(ip) {
				return true
			}
		}
		return false
	}
	if !trusted(peer) {
		return peer.String()
	}
	values := r.Header.Values("X-Forwarded-For")
	size := len(values)
	for _, value := range values {
		size += len(value)
		if size > maxForwardedForBytes {
			return peer.String()
		}
	}
	for i := len(values) - 1; i >= 0; i-- {
		chain := values[i]
		for {
			last := strings.LastIndexByte(chain, ',')
			item := chain[last+1:]
			if ip, err := netip.ParseAddr(strings.Trim(item, " \t")); err == nil && ip.Zone() == "" {
				ip = ip.Unmap()
				if !trusted(ip) {
					return ip.String()
				}
			}
			if last < 0 {
				break
			}
			chain = chain[:last]
		}
	}
	return peer.String()
}
