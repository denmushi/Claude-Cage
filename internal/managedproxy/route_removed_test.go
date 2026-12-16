package managedproxy

import (
	"errors"
	"testing"
)

func TestRefreshWithoutRouteHopNeedsConfirmationToClearRoute(t *testing.T) {
	const both = `proxies:
  - {name: a, type: http, server: 198.51.100.1, port: 8080}
  - {name: b, type: http, server: 198.51.100.2, port: 8080}
`
	const onlyB = `proxies: [{name: b, type: http, server: 198.51.100.2, port: 8080}]`
	s, _ := Load(t.TempDir())
	if err := s.Import("airport", "", []byte(both), "airport", 0, ""); err != nil {
		t.Fatal(err)
	}
	s.Selected = s.Sources[0].Nodes[0].ID
	var removed *RouteRemovedError
	if _, err := s.ImportWithPruned("airport", "", []byte(onlyB), "airport", 0, ""); !errors.As(err, &removed) {
		t.Fatalf("refresh without the exit = %v, want RouteRemovedError", err)
	}
	if s.Selected == "" || len(s.Sources[0].Nodes) != 2 {
		t.Fatal("rejected refresh changed the store")
	}
	if _, err := s.ImportDroppingRoute("airport", "", []byte(onlyB), "airport", 0, ""); err != nil {
		t.Fatal(err)
	}
	if s.Selected != "" || s.Chain != nil || len(s.Sources[0].Nodes) != 1 {
		t.Fatalf("confirmed refresh kept a stale route: selected=%q chain=%v nodes=%d", s.Selected, s.Chain, len(s.Sources[0].Nodes))
	}

	// A route that keeps all of its hops is never cleared by the confirmation.
	s.Selected = s.Sources[0].Nodes[0].ID
	if _, err := s.ImportDroppingRoute("airport", "", []byte(both), "airport", 0, ""); err != nil || s.Selected == "" {
		t.Fatalf("intact route was cleared: selected=%q err=%v", s.Selected, err)
	}
}

func TestRefreshWithoutRelayRouteExitClearsWholeRouteOnlyWhenConfirmed(t *testing.T) {
	const relays = `proxies:
  - {name: n1, type: http, server: 198.51.100.1, port: 8080}
  - {name: n2, type: http, server: 198.51.100.2, port: 8080}
`
	s, _ := Load(t.TempDir())
	if err := s.Import("relay", "", []byte(relays), "relay", 0, ""); err != nil {
		t.Fatal(err)
	}
	if err := s.Import("exit", "", []byte(`proxies: [{name: exit, type: socks5, server: 203.0.113.10, port: 1080}]`), "exit", 0, ""); err != nil {
		t.Fatal(err)
	}
	if err := s.SetRouteHops([]RouteHop{{Relay: &RelayGroup{Strategy: RelayStrategyFallback, SourceID: "relay"}}, {NodeID: s.Sources[1].Nodes[0].ID}}); err != nil {
		t.Fatal(err)
	}
	const replacedExit = `proxies: [{name: other, type: socks5, server: 203.0.113.11, port: 1080}]`
	var removed *RouteRemovedError
	if _, err := s.ImportWithPruned("exit", "", []byte(replacedExit), "exit", 0, ""); !errors.As(err, &removed) {
		t.Fatalf("refresh without the exit = %v, want RouteRemovedError", err)
	}
	if len(s.RouteHops) != 2 || s.Sources[1].Nodes[0].Name != "exit" {
		t.Fatal("rejected refresh changed the route or source")
	}
	if _, err := s.ImportDroppingRoute("exit", "", []byte(replacedExit), "exit", 0, ""); err != nil {
		t.Fatal(err)
	}
	// The relay group still has candidates, but keeping it would leave a
	// route without the exit the user applied.
	if s.Selected != "" || s.RouteHops != nil || s.Chain != nil || s.Sources[1].Nodes[0].Name != "other" {
		t.Fatalf("confirmed refresh kept part of the route: selected=%q hops=%v", s.Selected, s.RouteHops)
	}
}
