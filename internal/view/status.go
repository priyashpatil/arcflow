package view

import (
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/priyashpatil/arcflow/internal/live"
	"github.com/priyashpatil/arcflow/internal/topology"
)

// Statuses, worst first.
const (
	StatusDown     = "down"
	StatusDegraded = "degraded"
	StatusStale    = "stale"
	StatusHealthy  = "healthy"
)

var rank = map[string]int{StatusDown: 3, StatusDegraded: 2, StatusStale: 1, StatusHealthy: 0}

// Worst is the worse of two statuses.
func Worst(a, b string) string {
	if rank[b] > rank[a] {
		return b
	}
	return a
}

// Health is every stored node's own status and its placed alerts.
type Health struct {
	Own map[uuid.UUID]string
	// Retired nodes have been stale and unseen for the retire period, as a
	// host that was shut down for good: their own cards stay stale, but they
	// no longer count toward their parents' status.
	Retired map[uuid.UUID]bool
	// Unseen workloads are ones discovery stopped reporting: stale on their
	// own cards, but a stopped unit or a replaced container says nothing of
	// its host, group, or network, so they don't count toward those.
	Unseen map[uuid.UUID]bool
	// Scheduled workloads are ones a timer starts that discovery hasn't seen
	// for Unseen while the timer is still reported: idle between runs, not
	// stopped, so neither unseen nor stale.
	Scheduled map[uuid.UUID]bool
	Alerts    map[uuid.UUID][]live.Alert
	Unplaced  []live.Alert
	Live      live.Snapshot
}

// Evaluate places alerts and derives each node's own status from a live
// snapshot. A workload is stale when all its hosts are, or when discovery
// hasn't seen it for Unseen before the snapshot, unless a timer that starts
// it was reported within Unseen. A stale host or device last seen more than
// retireAfter before the snapshot is retired, and so is a workload all of
// whose hosts are; zero retires nothing.
func Evaluate(g *Graph, s live.Snapshot, retireAfter time.Duration) *Health {
	h := &Health{Own: map[uuid.UUID]string{}, Retired: map[uuid.UUID]bool{}, Unseen: map[uuid.UUID]bool{}, Scheduled: map[uuid.UUID]bool{}, Alerts: map[uuid.UUID][]live.Alert{}, Live: s}
	stale := map[uuid.UUID]bool{}
	for _, n := range g.Nodes {
		switch n.Type {
		case "host":
			up, scraped := s.Instances[n.Attrs["instance"]]
			stale[n.ID] = !s.Hosts[n.Key] || (scraped && !up)
		case "device":
			// One known only from the traffic to it has no scrape to go stale.
			stale[n.ID] = n.Attrs["instance"] != "" && !s.Instances[n.Attrs["instance"]]
		}
	}
	for _, n := range g.Nodes {
		if n.Type == "workload" {
			hosts := g.HostsOf[n.ID]
			all := len(hosts) > 0
			for _, host := range hosts {
				all = all && stale[host.ID]
			}
			idle := !s.At.IsZero() && n.LastSeen.Before(s.At.Add(-Unseen))
			h.Scheduled[n.ID] = idle && !n.Scheduled.Before(s.At.Add(-Unseen))
			h.Unseen[n.ID] = idle && !h.Scheduled[n.ID]
			stale[n.ID] = all || h.Unseen[n.ID]
		}
	}
	if retireAfter > 0 && !s.At.IsZero() {
		before := s.At.Add(-retireAfter)
		for _, n := range g.Nodes {
			h.Retired[n.ID] = stale[n.ID] && (n.Type == "host" || n.Type == "device") && n.LastSeen.Before(before)
		}
		for _, n := range g.Nodes {
			if n.Type == "workload" && stale[n.ID] {
				all := true
				for _, host := range g.HostsOf[n.ID] {
					all = all && h.Retired[host.ID]
				}
				h.Retired[n.ID] = all
			}
		}
	}
	for _, a := range s.Alerts {
		if n := place(g, a); n != nil {
			h.Alerts[n.ID] = append(h.Alerts[n.ID], a)
		} else {
			h.Unplaced = append(h.Unplaced, a)
		}
	}
	for id := range g.Nodes {
		st := StatusHealthy
		if stale[id] {
			st = StatusStale
		}
		for _, a := range h.Alerts[id] {
			if a.Severity == "critical" {
				st = Worst(st, StatusDown)
			} else {
				st = Worst(st, StatusDegraded)
			}
		}
		h.Own[id] = st
	}
	return h
}

// place finds the one node an alert's own labels name: a workload (directly
// or by Kubernetes owner), else a host or device by instance address or host
// name, never the workload on the scrape port. No unique match: nil.
func place(g *Graph, a live.Alert) *GNode {
	l := a.Labels
	network := l["network"]
	workload := l["workload"]
	if workload == "" && l["namespace"] != "" {
		for _, kind := range []string{"deployment", "statefulset", "daemonset"} {
			if name := l[kind]; name != "" {
				workload = "k8s/" + l["namespace"] + "/" + kind + "/" + name
				break
			}
		}
	}
	if workload != "" {
		if network != "" {
			return g.ByKey["workload:"+network+"/"+workload]
		}
		return unique(g, func(n *GNode) bool { return n.Type == "workload" && n.Attrs["workload"] == workload })
	}
	if inst := l["instance"]; inst != "" {
		if addr := topology.InstanceAddr(inst); addr != "" {
			if n := unique(g, func(n *GNode) bool {
				return (n.Type == "host" || n.Type == "device") && ownsAddr(n, network, addr)
			}); n != nil {
				return n
			}
		}
		if n := unique(g, func(n *GNode) bool { return n.Type == "host" && n.Attrs["instance"] == inst }); n != nil {
			return n
		}
	}
	if host := l["host"]; host != "" {
		if network != "" {
			return g.ByKey["host:"+network+"/"+host]
		}
		return unique(g, func(n *GNode) bool { return n.Type == "host" && n.Name == host })
	}
	return nil
}

func ownsAddr(n *GNode, network, addr string) bool {
	for _, e := range n.Endpoints {
		net, ip, _ := strings.Cut(e, "/")
		if ip == addr && (network == "" || network == net) {
			return true
		}
	}
	return false
}

func unique(g *Graph, match func(*GNode) bool) *GNode {
	var found *GNode
	for _, n := range g.Nodes {
		if match(n) {
			if found != nil {
				return nil
			}
			found = n
		}
	}
	return found
}
