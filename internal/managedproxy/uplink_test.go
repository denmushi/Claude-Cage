package managedproxy

import (
	"reflect"
	"testing"
)

func TestRankUplinksKeepsPhysicalRoutedIPv4ByRouteCost(t *testing.T) {
	ranked := rankUplinks([]uplink{
		{Name: "tun0", IPv4: true, Routed: true, Metric: 0},                              // a tunnel that owns the default route
		{Name: "eth1", Physical: true, IPv4: true, Routed: true, Metric: 200},            // a second network card
		{Name: "eth2", Physical: true, Routed: true, Metric: 1},                          // no address to leave from
		{Name: "eth3", Physical: true, IPv4: true},                                       // connected, no way out
		{Name: "wlan0", Physical: true, IPv4: true, Routed: true, Metric: 100, Order: 9}, // equal cost, later in the system's order
		{Name: "eth0", Physical: true, IPv4: true, Routed: true, Metric: 100, Order: 2},
		{Name: "eth9", Physical: true, IPv4: true, Routed: true, Metric: 100, Order: 2}, // equal in everything but the name
		{Physical: true, IPv4: true, Routed: true},                                      // nameless
	})
	if want := []string{"eth0", "eth9", "wlan0", "eth1"}; !reflect.DeepEqual(ranked, want) {
		t.Fatalf("ranked %v, want %v", ranked, want)
	}
	if ranked := rankUplinks([]uplink{{Name: "utun4", IPv4: true, Routed: true}}); len(ranked) != 0 {
		t.Fatalf("a machine with only a tunnel has no uplink, got %v", ranked)
	}
}
