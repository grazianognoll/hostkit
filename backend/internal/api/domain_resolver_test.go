package api

import (
	"net"
	"net/netip"
	"slices"
	"testing"

	"github.com/miekg/dns"
)

func TestDirectWebsiteDNSFollowsAliasesAndRetriesTruncatedTXT(t *testing.T) {
	var udp net.PacketConn
	var tcp net.Listener
	var err error
	// UDP and TCP port spaces are independent, so an ephemeral UDP port can
	// already be taken on TCP. Retry until both bind the same address.
	for attempt := 0; attempt < 20; attempt++ {
		udp, err = net.ListenPacket("udp4", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		tcp, err = net.Listen("tcp4", udp.LocalAddr().String())
		if err == nil {
			break
		}
		_ = udp.Close()
		udp = nil
	}
	if err != nil || udp == nil || tcp == nil {
		t.Fatalf("listen dns test sockets: %v", err)
	}
	handler := dns.HandlerFunc(func(w dns.ResponseWriter, req *dns.Msg) {
		msg := new(dns.Msg).SetReply(req)
		q := req.Question[0]
		add := func(record string) {
			rr, err := dns.NewRR(record)
			if err != nil {
				t.Error(err)
				return
			}
			msg.Answer = append(msg.Answer, rr)
		}
		switch q.Name {
		case "_hostkit-challenge.example.com.":
			if w.LocalAddr().Network() == "udp" {
				msg.Truncated = true
			} else {
				add("irrelevant.example.com. 30 IN TXT \"hostkit-verify=unrelated\"")
				add("_HOSTKIT-CHALLENGE.example.com. 30 IN CNAME token.example.net.")
			}
		case "token.example.net.":
			add("token.example.net. 30 IN TXT \"hostkit-\" \"verify=abcdef\"")
		case "example.com.":
			add("example.com. 30 IN CNAME edge.example.net.")
			if q.Qtype == dns.TypeA {
				add("edge.example.net. 30 IN A 203.0.113.25")
			}
		case "edge.example.net.":
			if q.Qtype == dns.TypeAAAA {
				add("edge.example.net. 30 IN AAAA 2001:db8::25")
			}
		case "loop.example.com.":
			add("loop.example.com. 30 IN CNAME loop.example.com.")
		default:
			msg.Rcode = dns.RcodeNameError
		}
		if err := w.WriteMsg(msg); err != nil {
			t.Error(err)
		}
	})
	for _, server := range []*dns.Server{{PacketConn: udp, Handler: handler}, {Listener: tcp, Handler: handler}} {
		ready := make(chan struct{})
		server.NotifyStartedFunc = func() { close(ready) }
		done := make(chan error, 1)
		go func() { done <- server.ActivateAndServe() }()
		<-ready
		t.Cleanup(func() {
			if err := server.Shutdown(); err != nil {
				t.Error(err)
			}
			if err := <-done; err != nil {
				t.Error(err)
			}
		})
	}
	resolver := upstreamDomainResolver{address: udp.LocalAddr().String()}
	values, err := resolver.LookupTXT(t.Context(), "_hostkit-challenge.example.com.")
	if err != nil || !slices.Equal(values, []string{"hostkit-verify=abcdef"}) {
		t.Fatalf("TXT: %v %v", values, err)
	}
	ips, err := resolver.LookupIPs(t.Context(), "example.com.")
	if err != nil || len(ips) != 2 || !slices.Contains(ips, netip.MustParseAddr("203.0.113.25")) || !slices.Contains(ips, netip.MustParseAddr("2001:db8::25")) {
		t.Fatalf("addresses: %v %v", ips, err)
	}
	for _, name := range []string{"missing.example.com.", "loop.example.com."} {
		if _, err := resolver.LookupTXT(t.Context(), name); err == nil {
			t.Fatalf("accepted %s", name)
		}
	}
}
