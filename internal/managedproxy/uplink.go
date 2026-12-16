package managedproxy

import "sort"

// uplink is what a system reports about one network interface that could
// carry the core's traffic to the nodes. Each system finds these facts in its
// own way; what makes an interface the uplink is decided here, once.
type uplink struct {
	Name string
	// Hardware, or what stands in for it on this machine: a bond or VLAN over
	// a network card, or the adapter a Hyper-V switch moved the card's address
	// to. A tunnel is never physical, even when it owns the default route.
	Physical bool
	// Holds an IPv4 address traffic can leave from.
	IPv4 bool
	// Carries an IPv4 default route.
	Routed bool
	// The cost of that route: the lowest wins.
	Metric uint64
	// Decides between equal costs; after it, the name does.
	Order uint32
}

// rankUplinks returns the interfaces the core may be bound to, best first:
// the physical ones with IPv4 and a default route, by the cost of that route.
func rankUplinks(candidates []uplink) []string {
	var usable []uplink
	for _, c := range candidates {
		if c.Name != "" && c.Physical && c.IPv4 && c.Routed {
			usable = append(usable, c)
		}
	}
	sort.SliceStable(usable, func(i, j int) bool {
		a, b := usable[i], usable[j]
		if a.Metric != b.Metric {
			return a.Metric < b.Metric
		}
		if a.Order != b.Order {
			return a.Order < b.Order
		}
		return a.Name < b.Name
	})
	names := make([]string, len(usable))
	for i, c := range usable {
		names[i] = c.Name
	}
	return names
}

// bestUplink is the first of rankUplinks, for facts gathered under any key.
func bestUplink[K comparable](candidates map[K]*uplink) (string, bool) {
	facts := make([]uplink, 0, len(candidates))
	for _, c := range candidates {
		facts = append(facts, *c)
	}
	if ranked := rankUplinks(facts); len(ranked) > 0 {
		return ranked[0], true
	}
	return "", false
}
