package gitdeploy

import (
	"context"
	"errors"
	"io"
	"net"
	"net/netip"
	"strings"
	"sync"
	"time"
)

var publicIPv6 = netip.MustParsePrefix("2000::/3")

var deniedAddresses = []netip.Prefix{
	netip.MustParsePrefix("0.0.0.0/8"),
	netip.MustParsePrefix("100.64.0.0/10"),
	netip.MustParsePrefix("192.0.0.0/24"),
	netip.MustParsePrefix("192.0.2.0/24"),
	netip.MustParsePrefix("192.88.99.0/24"),
	netip.MustParsePrefix("198.18.0.0/15"),
	netip.MustParsePrefix("198.51.100.0/24"),
	netip.MustParsePrefix("203.0.113.0/24"),
	netip.MustParsePrefix("240.0.0.0/4"),
	netip.MustParsePrefix("::/96"),
	netip.MustParsePrefix("64:ff9b::/96"),
	netip.MustParsePrefix("64:ff9b:1::/48"),
	netip.MustParsePrefix("2001::/23"),
	netip.MustParsePrefix("2001:db8::/32"),
	netip.MustParsePrefix("2002::/16"),
	netip.MustParsePrefix("3fff::/20"),
}

type Resolver interface {
	LookupNetIP(context.Context, string, string) ([]netip.Addr, error)
}

// Pin resolves every answer before returning a numeric dial target. No DNS
// lookup takes place between the address check and the TCP connection.
func Pin(ctx context.Context, resolver Resolver, host string, blocked []netip.Prefix) (netip.Addr, error) {
	addresses, err := resolver.LookupNetIP(ctx, "ip", host+".")
	if err != nil || len(addresses) == 0 {
		return netip.Addr{}, errors.New("Git host lookup failed")
	}
	for _, address := range addresses {
		ip := address.Unmap()
		if !ip.IsGlobalUnicast() || ip.IsPrivate() || ip.Zone() != "" || (ip.Is6() && !publicIPv6.Contains(ip)) {
			return netip.Addr{}, errors.New("Git host address denied")
		}
		for _, prefixes := range [][]netip.Prefix{deniedAddresses, blocked} {
			for _, prefix := range prefixes {
				if prefix.Contains(ip) {
					return netip.Addr{}, errors.New("Git host address denied")
				}
			}
		}
	}
	return addresses[0].Unmap(), nil
}

func LocalDenials(config string) ([]netip.Prefix, error) {
	addrs, err := net.InterfaceAddrs()
	if err != nil {
		return nil, err
	}
	var blocked []netip.Prefix
	for _, addr := range addrs {
		prefix, err := netip.ParsePrefix(addr.String())
		if err != nil {
			return nil, err
		}
		if prefix.Addr().Is4In6() {
			prefix = netip.PrefixFrom(prefix.Addr().Unmap(), max(0, prefix.Bits()-96))
		}
		blocked = append(blocked, prefix.Masked())
	}
	for _, value := range strings.Fields(config) {
		prefix, err := netip.ParsePrefix(value)
		if err != nil || prefix.Addr().Is4In6() {
			return nil, errors.New("invalid Git egress denial")
		}
		blocked = append(blocked, prefix)
	}
	return blocked, nil
}

func Serve(ctx context.Context, listener net.Listener, dial func(context.Context) (net.Conn, error)) {
	var active sync.WaitGroup
	defer active.Wait()
	stop := context.AfterFunc(ctx, func() { listener.Close() })
	defer stop()
	slots := make(chan struct{}, 4)
	for {
		incoming, err := listener.Accept()
		if err != nil {
			return
		}
		select {
		case slots <- struct{}{}:
		default:
			incoming.Close()
			continue
		}
		active.Add(1)
		go func() {
			defer active.Done()
			defer func() { <-slots }()
			defer incoming.Close()
			dialCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
			outgoing, err := dial(dialCtx)
			cancel()
			if err != nil {
				return
			}
			defer outgoing.Close()
			Relay(ctx, incoming, outgoing)
		}()
	}
}

func Relay(ctx context.Context, left, right net.Conn) {
	stop := context.AfterFunc(ctx, func() { left.Close(); right.Close() })
	defer stop()
	done := make(chan struct{})
	go func() {
		_, _ = io.Copy(right, left)
		if writer, ok := right.(interface{ CloseWrite() error }); ok {
			_ = writer.CloseWrite()
		}
		close(done)
	}()
	_, _ = io.Copy(left, right)
	if writer, ok := left.(interface{ CloseWrite() error }); ok {
		_ = writer.CloseWrite()
	}
	<-done
}
