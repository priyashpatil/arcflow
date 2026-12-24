// Package live holds what changes every poll and never lands in the
// database: traffic per edge and host pair, scrape health, and firing
// alerts. It also places alerts on nodes and keeps the global revision.
package live

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"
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
	ID           string            `json:"id" doc:"Stable while the alert fires: a hash of its datasource and labels"`
	Name         string            `json:"name"`
	Severity     string            `json:"severity"`
	Labels       map[string]string `json:"labels"`
	Network      string            `json:"network,omitempty"`
	DatasourceID uuid.UUID         `json:"datasource_id"`
	Datasource   string            `json:"datasource" doc:"The datasource's name"`
	ActiveSince  *time.Time        `json:"active_since" doc:"When the alert became active, from ALERTS_FOR_STATE; null when the ruler does not write it"`
}

// Source is the datasource a poll reads, which its alerts carry.
type Source struct {
	ID   uuid.UUID
	Name string
}

// AlertID is an alert's stable ID: a short hash of its datasource and
// labels.
func AlertID(ds uuid.UUID, labels map[string]string) string {
	h := sha256.New()
	h.Write(ds[:])
	for _, k := range slices.Sorted(maps.Keys(labels)) {
		h.Write([]byte{0})
		h.Write([]byte(k))
		h.Write([]byte{0})
		h.Write([]byte(labels[k]))
	}
	return hex.EncodeToString(h.Sum(nil)[:8])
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

// ConnLabels identify one connection series apart from its flow and the
// labels a scraper adds.
const ConnLabels = "network, host, workload, proto, direction, peer, peer_host, peer_domain, port"

// The live queries: small, outbound traffic only plus inbound from clients
// without exporters, flows summed, idle links dropped, and duplicates from
// paired scrapers taken once (max) before summing. up and ALERTS come from
// the scraper and the ruler, not from targets, so sel does not apply to them;
// alertSel does, and without a severity matcher of its own, alerts labelled
// severity="none", such as Watchdog, are left out. rateWindow is the traffic
// rate's window; connection counts take their peak over it too, since a
// sample sees only the connections open at that instant.
func liveQueries(sel, alertSel string, rateWindow time.Duration) map[string]string {
	alerts := alertSel
	if !slices.Contains(matcherLabels(alertSel), "severity") {
		alerts = strings.Trim(alerts+`, severity!="none"`, ", ")
	}
	window := `[` + strconv.Itoa(int(rateWindow.Seconds())) + `s]`
	return map[string]string{
		"traffic": `sum by (` + ConnLabels + `) (max by (` + ConnLabels + `, flow) (rate(` +
			topology.Series(contract.ConnectionBytes, sel) + window + `))) > 0`,
		"conns":     `max by (` + ConnLabels + `) (max_over_time(` + topology.Series(contract.Connections, sel) + window + `)) > 0`,
		"unix":      `max by (network, host, workload, peer) (` + topology.Series(contract.UnixConnections, sel) + `) > 0`,
		"hosts":     `count by (network, host, instance) (` + topology.Series(contract.ExporterInfo, sel) + `)`,
		"up":        `max by (instance) (up)`,
		"alerts":    `ALERTS{alertstate="firing", ` + alerts + `}`,
		"for_state": `ALERTS_FOR_STATE{` + alerts + `}`,
	}
}

// matcherRE is one label matcher of a checked selector; its value is
// consumed whole, so a comma inside it does not split.
var matcherRE = regexp.MustCompile(`([a-zA-Z_][a-zA-Z0-9_]*)\s*(?:=~|!~|!=|=)\s*"(?:[^"\\]|\\.)*"`)

// matcherLabels returns the label names a checked selector matches on.
func matcherLabels(sel string) []string {
	var out []string
	for _, m := range matcherRE.FindAllStringSubmatch(sel, -1) {
		out = append(out, m[1])
	}
	return out
}

// rateWindow is the traffic rate's window at the live poll.
const rateWindow = 2 * time.Minute

// Querier runs instant and range queries; *promql.Client implements it.
type Querier interface {
	Query(ctx context.Context, expr string, t time.Time) ([]promql.Sample, error)
	QueryRange(ctx context.Context, expr string, start, end time.Time, step time.Duration) ([]promql.Series, error)
	Selector() string
	AlertSelector() string
}

// Poll runs the live queries at t against src. links maps connection
// series to edges.
func Poll(ctx context.Context, q Querier, src Source, links []store.Link, t time.Time) (Snapshot, error) {
	res := map[string][]promql.Sample{}
	for name, expr := range liveQueries(q.Selector(), q.AlertSelector(), rateWindow) {
		s, err := q.Query(ctx, expr, t)
		if err != nil {
			return Snapshot{}, fmt.Errorf("live query %s: %w", name, err)
		}
		res[name] = s
	}
	return decode(res, linkIndex(links), src, t), nil
}

// Align returns the first multiple of step, counted from the Unix epoch, at
// or after start; or the last one before it when that would pass end. Range
// queries from an aligned start get the same timestamps from Prometheus,
// which steps from start, and VictoriaMetrics, which aligns start to step.
func Align(start, end time.Time, step time.Duration) time.Time {
	ms := step.Milliseconds()
	if ms <= 0 {
		return start
	}
	floor := time.UnixMilli(start.UnixMilli() / ms * ms)
	if floor.Before(start) && !floor.Add(step).After(end) {
		return floor.Add(step)
	}
	return floor
}

// PollRange runs the live queries against src over a window and returns one
// snapshot per step from Align(start, end, step), for replay. The traffic
// rate's window grows with the step, so no traffic falls between frames.
func PollRange(ctx context.Context, q Querier, src Source, links []store.Link, start, end time.Time, step time.Duration) ([]Snapshot, error) {
	start = Align(start, end, step)
	series := map[string][]promql.Series{}
	for name, expr := range liveQueries(q.Selector(), q.AlertSelector(), max(rateWindow, step)) {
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
				if v, ok := pointAt(s.Points, t, step); ok {
					res[name] = append(res[name], promql.Sample{Labels: s.Labels, Value: v})
				}
			}
		}
		out = append(out, decode(res, idx, src, t))
	}
	return out, nil
}

// pointAt returns the value of the latest point at or before t and within
// one step of it, so a backend that steps from another origin still lands
// one point on each frame.
func pointAt(ps []promql.Point, t time.Time, step time.Duration) (float64, bool) {
	i, _ := slices.BinarySearchFunc(ps, t, func(p promql.Point, t time.Time) int { return p.T.Compare(t) })
	if i < len(ps) && ps[i].T.Equal(t) {
		return ps[i].V, true
	}
	if i > 0 && ps[i-1].T.After(t.Add(-step)) {
		return ps[i-1].V, true
	}
	return 0, false
}

type connID struct {
	network, host, workload, proto, direction, peer, peerHost, peerDomain string
	port                                                                  int
}

func linkIndex(links []store.Link) map[connID][]Pair {
	idx := map[connID][]Pair{}
	for _, l := range links {
		c := l.Conn
		id := connID{c.Network, c.Host, c.Workload, c.Proto, c.Direction, c.Peer, c.PeerHost, c.PeerDomain, c.Port}
		idx[id] = append(idx[id], Pair{l.EdgeID, l.FromHost, l.ToHost})
	}
	return idx
}

func decode(res map[string][]promql.Sample, idx map[connID][]Pair, src Source, t time.Time) Snapshot {
	s := Snapshot{At: t, Pairs: map[Pair]Traffic{}, Hosts: map[string]bool{}, Instances: map[string]bool{}}
	conn := func(l map[string]string) connID {
		port, _ := strconv.Atoi(l[contract.LabelPort])
		return connID{l[contract.LabelNetwork], l[contract.LabelHost], l[contract.LabelWorkload], l[contract.LabelProto],
			l[contract.LabelDirection], l[contract.LabelPeer], l[contract.LabelPeerHost], l[contract.LabelPeerDomain], port}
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
		for _, p := range idx[connID{c.Network, c.Host, c.Workload, c.Proto, c.Direction, c.Peer, c.PeerHost, "", 0}] {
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
	// ALERTS_FOR_STATE has an active alert's labels without alertstate, and
	// the Unix time it became active as its value.
	since := map[string]time.Time{}
	for _, r := range res["for_state"] {
		l := maps.Clone(r.Labels)
		delete(l, "__name__")
		since[fmt.Sprint(l)] = time.Unix(int64(r.Value), 0).UTC()
	}
	for _, r := range res["alerts"] {
		l := maps.Clone(r.Labels)
		delete(l, "__name__")
		delete(l, "alertstate")
		a := Alert{ID: AlertID(src.ID, l), Name: l["alertname"], Severity: l["severity"], Labels: l, Network: l["network"],
			DatasourceID: src.ID, Datasource: src.Name}
		if at, ok := since[fmt.Sprint(l)]; ok {
			a.ActiveSince = &at
		}
		s.Alerts = append(s.Alerts, a)
	}
	slices.SortFunc(s.Alerts, func(a, b Alert) int { return compareAlerts(a, b) })
	return s
}

// Merge combines snapshots from several datasources. A pair two datasources
// both report is taken once, at its larger rate; an alert with the same
// labels, once, from the datasource with the smaller alert ID.
func Merge(snaps ...Snapshot) Snapshot {
	m := Snapshot{Pairs: map[Pair]Traffic{}, Hosts: map[string]bool{}, Instances: map[string]bool{}}
	seenAlert := map[string]int{}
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
			k := fmt.Sprint(a.Labels)
			i, ok := seenAlert[k]
			switch {
			case !ok:
				seenAlert[k] = len(m.Alerts)
				m.Alerts = append(m.Alerts, a)
			case a.ID < m.Alerts[i].ID:
				m.Alerts[i] = a
			}
		}
	}
	slices.SortFunc(m.Alerts, compareAlerts)
	return m
}

// Annotations finds an alert in an alerts API's list by its labels, and
// returns its annotations. When none has exactly its labels, the one alert
// whose labels hold all of the other's, or are all held by them, matches,
// since a ruler may add external labels on one side only.
func Annotations(a Alert, list []promql.ActiveAlert) (map[string]string, bool) {
	within := func(small, big map[string]string) bool {
		for k, v := range small {
			if big[k] != v {
				return false
			}
		}
		return true
	}
	var near []promql.ActiveAlert
	for _, x := range list {
		if maps.Equal(x.Labels, a.Labels) {
			return x.Annotations, true
		}
		if x.Labels["alertname"] == a.Name && (within(x.Labels, a.Labels) || within(a.Labels, x.Labels)) {
			near = append(near, x)
		}
	}
	if len(near) == 1 {
		return near[0].Annotations, true
	}
	return nil, false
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
