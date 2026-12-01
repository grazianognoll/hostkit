package api

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
	"strings"
	"time"

	"github.com/miekg/dns"
)

var errDNSNameMissing = errors.New("DNS lookup returned NXDOMAIN")

type upstreamDomainResolver struct {
	address string
}

func (r upstreamDomainResolver) LookupTXT(ctx context.Context, hostname string) ([]string, error) {
	records, err := r.lookup(ctx, hostname, dns.TypeTXT)
	if err != nil {
		return nil, err
	}
	values := make([]string, 0, len(records))
	for _, rr := range records {
		if txt, ok := rr.(*dns.TXT); ok {
			values = append(values, strings.Join(txt.Txt, ""))
		}
	}
	return values, nil
}

func (r upstreamDomainResolver) LookupIPs(ctx context.Context, hostname string) ([]netip.Addr, error) {
	type answer struct {
		records []dns.RR
		err     error
	}
	results := make(chan answer, 2)
	for _, typ := range []uint16{dns.TypeA, dns.TypeAAAA} {
		go func() {
			records, err := r.lookup(ctx, hostname, typ)
			results <- answer{records, err}
		}()
	}
	var addresses []netip.Addr
	for range 2 {
		result := <-results
		if result.err != nil {
			return nil, result.err
		}
		for _, rr := range result.records {
			switch record := rr.(type) {
			case *dns.A:
				if ip, ok := netip.AddrFromSlice(record.A); ok {
					addresses = append(addresses, ip.Unmap())
				}
			case *dns.AAAA:
				if ip, ok := netip.AddrFromSlice(record.AAAA); ok {
					addresses = append(addresses, ip.Unmap())
				}
			}
		}
	}
	return addresses, nil
}

func (r upstreamDomainResolver) lookup(ctx context.Context, name string, typ uint16) ([]dns.RR, error) {
	name = dns.Fqdn(name)
	seen := map[string]bool{strings.ToLower(name): true}
	for {
		query := new(dns.Msg).SetQuestion(name, typ)
		reply, err := r.exchange(ctx, query)
		if err != nil {
			return nil, err
		}
		if reply.Rcode == dns.RcodeNameError {
			return nil, errDNSNameMissing
		}
		if reply.Rcode != dns.RcodeSuccess {
			return nil, fmt.Errorf("DNS lookup returned %s", dns.RcodeToString[reply.Rcode])
		}
		queried := name
		for {
			var records []dns.RR
			var alias string
			for _, rr := range reply.Answer {
				header := rr.Header()
				if header.Class != dns.ClassINET || !strings.EqualFold(header.Name, name) {
					continue
				}
				if header.Rrtype == typ {
					records = append(records, rr)
				}
				if cname, ok := rr.(*dns.CNAME); ok {
					alias = cname.Target
				}
			}
			if len(records) > 0 {
				return records, nil
			}
			if alias == "" {
				if name == queried {
					return nil, nil
				}
				break // The resolver omitted the final records. Query the alias.
			}
			key := strings.ToLower(alias)
			if len(seen) >= 9 || seen[key] {
				return nil, fmt.Errorf("DNS alias chain is too long or cyclic")
			}
			seen[key] = true
			name = alias
		}
	}
}

func (r upstreamDomainResolver) exchange(ctx context.Context, question *dns.Msg) (*dns.Msg, error) {
	client := dns.Client{Net: "udp", Timeout: 2 * time.Second}
	reply, _, err := client.ExchangeContext(ctx, question, r.address)
	if err != nil {
		return nil, err
	}
	if reply.Truncated {
		client.Net = "tcp"
		reply, _, err = client.ExchangeContext(ctx, question, r.address)
		if err != nil {
			return nil, err
		}
	}
	if reply.Truncated || !reply.Response || len(reply.Question) != 1 ||
		!strings.EqualFold(reply.Question[0].Name, question.Question[0].Name) ||
		reply.Question[0].Qtype != question.Question[0].Qtype || reply.Question[0].Qclass != dns.ClassINET {
		return nil, fmt.Errorf("invalid upstream DNS response")
	}
	return reply, nil
}
