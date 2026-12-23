// Package live holds what changes every poll and never lands in the
// database: traffic per edge and host pair, scrape health, and firing
// alerts. It also places alerts on nodes and keeps the global revision.
package live

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"time"

	"github.com/google/uuid"

	"github.com/priyashpatil/arcflow/internal/promql"
	"github.com/priyashpatil/arcflow/internal/topology"
	"github.com/priyashpatil/arcflow/internal/topology/store"
	"github.com/priyashpatil/arcflow/pkg/contract"
)

// Pair is one edge as carried between two hosts; ToHost is uuid.Nil when
// unknown.
type Pair struct {
	Edge, FromHost, ToHost uuid.UUID
}

// Traffic is a link's live rate.
type Traffic struct {
	RateBps     float64 `json:"rate_bps"`
	Connections int     `json:"connections"`
}

// Alert is one firing alert.
type Alert struct {
	Name     string            `json:"name"`
	Severity string            `json:"severity"`
	Labels   map[string]string `json:"labels"`
	Network  string            `json:"network,omitempty"`
}

// Snapshot is the live state from one poll of one datasource, or several
// merged.
type Snapshot struct {
	At        time.Time
	Pairs     map[Pair]Traffic
	Hosts     map[string]bool // host key -> its exporter reported at this poll
	Instances map[string]bool // scrape instance -> up
	Alerts    []Alert
}

// The live queries: small, outbound traffic only plus inbound from clients
// without exporters, flows summed, idle links dropped, and duplicates from
// paired scrapers taken once (max) before summing. up and ALERTS come from
// the scraper and the ruler, not from targets, so sel does not apply to them.
const connLabels = "network, host, workload, proto, direction, peer, peer_host, port"

func liveQueries(sel string) map[string]string {
	return map[string]string{
		"traffic": `sum by (` + connLabels + `) (max by (` + connLabels + `, flow) (rate(` +
			topology.Series(contract.ConnectionBytes, sel) + `[2m]))) > 0`,
		"conns":  `max by (` + connLabels + `) (` + topology.Series(contract.Connections, sel) + `) > 0`,
		"unix":   `max by (network, host, workload, peer) (` + topology.Series(contract.UnixConnections, sel) + `) > 0`,
		"hosts":  `count by (network, host, instance) (` + topology.Series(contract.ExporterInfo, sel) + `)`,
		"up":     `max by (instance) (up)`,
		"alerts": `ALERTS{alertstate="firing"}`,
	}
}

// Querier runs instant and range queries; *promql.Client implements it.
type Querier interface {
	Query(ctx context.Context, expr string, t time.Time) ([]promql.Sample, error)
	QueryRange(ctx context.Context, expr string, start, end time.Time, step time.Duration) ([]promql.Series, error)
	Selector() string
}

// Poll runs the live queries at t. links maps connection series to edges.
func Poll(ctx context.Context, q Querier, links []store.Link, t time.Time) (Snapshot, error) {
	res := map[string][]promql.Sample{}
	for name, expr := range liveQueries(q.Selector()) {
		s, err := q.Query(ctx, expr, t)
		if err != nil {
			return Snapshot{}, fmt.Errorf("live query %s: %w", name, err)
		}
		res[name] = s
	}
	return decode(res, linkIndex(links), t), nil
}

// PollRange runs the live queries over a window and returns one snapshot per
// step, for replay.
func PollRange(ctx context.Context, q Querier, links []store.Link, start, end time.Time, step time.Duration) ([]Snapshot, error) {
	series := map[string][]promql.Series{}
	for name, expr := range liveQueries(q.Selector()) {
		s, err := q.QueryRange(ctx, expr, start, end, step)
		if err != nil {
			return nil, fmt.Errorf("live range query %s: %w", name, err)
		}
		series[name] = s
	}
	idx := linkIndex(links)
	var out []Snapshot
	for t := start; !t.After(end); t = t.Add(step) {
		res := map[string][]promql.Sample{}
		for name, ss := range series {
			for _, s := range ss {
				for _, p := range s.Points {
					if p.T.Equal(t) {
						res[name] = append(res[name], promql.Sample{Labels: s.Labels, Value: p.V})
						break
					}
				}
			}
		}
		out = append(out, decode(res, idx, t))
	}
	return out, nil
}

type connID struct {
	network, host, workload, proto, direction, peer, peerHost string
	port                                                      int
}

func linkIndex(links []store.Link) map[connID][]Pair {
	idx := map[connID][]Pair{}
	for _, l := range links {
		c := l.Conn
		id := connID{c.Network, c.Host, c.Workload, c.Proto, c.Direction, c.Peer, c.PeerHost, c.Port}
		idx[id] = append(idx[id], Pair{l.EdgeID, l.FromHost, l.ToHost})
	}
	return idx
}

func decode(res map[string][]promql.Sample, idx map[connID][]Pair, t time.Time) Snapshot {
	s := Snapshot{At: t, Pairs: map[Pair]Traffic{}, Hosts: map[string]bool{}, Instances: map[string]bool{}}
	conn := func(l map[string]string) connID {
		port, _ := strconv.Atoi(l[contract.LabelPort])
		return connID{l[contract.LabelNetwork], l[contract.LabelHost], l[contract.LabelWorkload], l[contract.LabelProto],
			l[contract.LabelDirection], l[contract.LabelPeer], l[contract.LabelPeerHost], port}
	}
	for _, r := range res["traffic"] {
		for _, p := range idx[conn(r.Labels)] {
			tr := s.Pairs[p]
			tr.RateBps += r.Value
			s.Pairs[p] = tr
		}
	}
	for _, r := range res["conns"] {
		for _, p := range idx[conn(r.Labels)] {
			tr := s.Pairs[p]
			tr.Connections += int(r.Value)
			s.Pairs[p] = tr
		}
	}
	for _, r := range res["unix"] {
		c := topology.UnixConn(r.Labels)
		for _, p := range idx[connID{c.Network, c.Host, c.Workload, c.Proto, c.Direction, c.Peer, c.PeerHost, 0}] {
			tr := s.Pairs[p]
			tr.Connections += int(r.Value)
			s.Pairs[p] = tr
		}
	}
	for _, r := range res["hosts"] {
		s.Hosts["host:"+r.Labels["network"]+"/"+r.Labels["host"]] = true
	}
	for _, r := range res["up"] {
		s.Instances[r.Labels["instance"]] = r.Value == 1
	}
	for _, r := range res["alerts"] {
		l := maps.Clone(r.Labels)
		delete(l, "__name__")
		delete(l, "alertstate")
		s.Alerts = append(s.Alerts, Alert{Name: l["alertname"], Severity: l["severity"], Labels: l, Network: l["network"]})
	}
	slices.SortFunc(s.Alerts, func(a, b Alert) int { return compareAlerts(a, b) })
	return s
}

// Merge combines snapshots from several datasources. A pair two datasources
// both report is taken once, at its larger rate.
func Merge(snaps ...Snapshot) Snapshot {
	m := Snapshot{Pairs: map[Pair]Traffic{}, Hosts: map[string]bool{}, Instances: map[string]bool{}}
	seenAlert := map[string]bool{}
	for _, s := range snaps {
		if s.At.After(m.At) {
			m.At = s.At
		}
		for p, tr := range s.Pairs {
			if tr.RateBps >= m.Pairs[p].RateBps {
				m.Pairs[p] = tr
			}
		}
		for h := range s.Hosts {
			m.Hosts[h] = true
		}
		for i, up := range s.Instances {
			m.Instances[i] = m.Instances[i] || up
		}
		for _, a := range s.Alerts {
			if k := fmt.Sprint(a.Labels); !seenAlert[k] {
				seenAlert[k] = true
				m.Alerts = append(m.Alerts, a)
			}
		}
	}
	slices.SortFunc(m.Alerts, compareAlerts)
	return m
}

func compareAlerts(a, b Alert) int {
	if c := cmpString(a.Name, b.Name); c != 0 {
		return c
	}
	return cmpString(fmt.Sprint(a.Labels), fmt.Sprint(b.Labels))
}

func cmpString(a, b string) int {
	switch {
	case a < b:
		return -1
	case a > b:
		return 1
	}
	return 0
}
