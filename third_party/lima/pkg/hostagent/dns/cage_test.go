// SPDX-License-Identifier: Apache-2.0
package dns

import (
	"context"
	"errors"
	"net"
	"testing"

	"github.com/miekg/dns"
)

func TestCageDNSFailureDoesNotUseStaticOrHostResolver(t *testing.T) {
	previous := Exchange
	t.Cleanup(func() { Exchange = previous })
	Exchange = func(context.Context, *dns.Msg) (*dns.Msg, error) { return nil, errors.New("proxy down") }
	h, err := NewHandler(HandlerOptions{StaticHosts: map[string]string{"example.com": "1.1.1.1"}})
	if err != nil {
		t.Fatal(err)
	}
	q := new(dns.Msg)
	q.SetQuestion("example.com.", dns.TypeA)
	h.ServeDNS(TestResponseWriter{}, q)
	if dnsResult.Rcode != dns.RcodeServerFailure || len(dnsResult.Answer) != 0 {
		t.Fatal("expected SERVFAIL without static/host fallback")
	}
}

func TestCageDNSLongAliasesRespectGuestTransport(t *testing.T) {
	previous := Exchange
	t.Cleanup(func() { Exchange = previous })
	for _, tc := range []struct {
		name      string
		udp       bool
		edns      int
		addresses int
		wantTC    bool
	}{
		{"plain UDP compresses the aliases", true, -1, 8, false},
		{"zero EDNS retains the minimum size", true, 0, 8, false},
		{"large UDP answer needs TCP", true, 512, 40, true},
		{"larger EDNS allows the full answer", true, 1232, 40, false},
		{"TCP retry ignores the UDP limit", false, 512, 40, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, err := NewHandler(HandlerOptions{TruncateReply: tc.udp, UpstreamServers: []string{"192.0.2.1"}})
			if err != nil {
				t.Fatal(err)
			}
			q := new(dns.Msg).SetQuestion("login.example.", dns.TypeA)
			if tc.edns >= 0 {
				q.SetEdns0(uint16(tc.edns), false)
			}
			Exchange = func(_ context.Context, req *dns.Msg) (*dns.Msg, error) {
				answer := new(dns.Msg).SetReply(req)
				answer.RecursionAvailable = true
				target := "endpoint.with.several.labels.for.regional.routing.example."
				answer.Answer = []dns.RR{&dns.CNAME{Hdr: dns.RR_Header{Name: req.Question[0].Name, Rrtype: dns.TypeCNAME, Class: dns.ClassINET}, Target: target}}
				for i := 1; i <= tc.addresses; i++ {
					answer.Answer = append(answer.Answer, &dns.A{Hdr: dns.RR_Header{Name: target, Rrtype: dns.TypeA, Class: dns.ClassINET}, A: net.IPv4(192, 0, 2, byte(i))})
				}
				return answer, nil
			}
			h.ServeDNS(TestResponseWriter{}, q)
			wire, err := dnsResult.Pack()
			if err != nil {
				t.Fatal(err)
			}
			if tc.udp && len(wire) > max(tc.edns, 512) {
				t.Fatalf("%d bytes exceed the guest UDP receive buffer", len(wire))
			}
			got := new(dns.Msg)
			if err := got.Unpack(wire); err != nil {
				t.Fatal(err)
			}
			want := tc.addresses + 1
			if tc.wantTC {
				want = 0
			}
			if got.Id != q.Id || !got.RecursionAvailable || got.Truncated != tc.wantTC || len(got.Answer) != want {
				t.Fatalf("guest received TC=%v and %d records, want TC=%v and %d", got.Truncated, len(got.Answer), tc.wantTC, want)
			}
		})
	}
}
