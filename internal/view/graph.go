// Package view builds topology responses: a stored node's children in a
// lens, expanded to a depth, with overrides, live status, traffic, and
// alerts applied. See docs/spec/api.md, "Topology".
package view

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/priyashpatil/arcflow/internal/db"
)

// GNode is one stored node.
type GNode struct {
	ID        uuid.UUID
	Key, Type string
	ParentID  uuid.UUID // uuid.Nil for networks
	Name      string
	Attrs     map[string]string
	Endpoints []string
	FirstSeen time.Time
	LastSeen  time.Time
	Scheduled time.Time // when a timer that starts it was last reported; zero for none
}

// GEdge is one stored edge.
type GEdge struct {
	ID       uuid.UUID
	Key      string
	From, To uuid.UUID
	Proto    string
	Port     int // 0 for unix
}

// HostPair is one edge_hosts row seen within the graph's window.
type HostPair struct {
	From, To uuid.UUID
	Via      []string // interfaces of the To host's addresses reached
}

// Graph is the stored topology at one moment, read once and shared by every
// view built from it.
type Graph struct {
	Nodes     map[uuid.UUID]*GNode
	ByKey     map[string]*GNode
	Children  map[uuid.UUID][]*GNode // service tree, by parent_id, in key order
	Networks  []*GNode
	Edges     []*GEdge
	EdgeByID  map[uuid.UUID]*GEdge
	HostsOf   map[uuid.UUID][]*GNode // workload -> hosts it runs on
	OnHost    map[uuid.UUID][]*GNode // host -> workloads placed on it
	Pairs     map[uuid.UUID][]HostPair
	Overrides map[string]map[string]any // "node:<key>" or "edge:<key>" -> fields
	DataPort  map[uuid.UUID]int         // device -> the lowest data port it is reached on, which names it
}

// Unseen is how long discovery can miss a node it saw before it counts as
// gone: the store advances last_seen_at only every 5 minutes, and a poll
// or two more may pass.
const Unseen = 10 * time.Minute

// Load reads the topology that existed at `at`. seenWithin is how recently a
// row must have been seen: the archive window for the live map, a few
// structure polls for replay.
func Load(ctx context.Context, q *db.Queries, at time.Time, seenWithin time.Duration) (*Graph, error) {
	nodes, err := q.NodesAt(ctx, db.NodesAtParams{At: at, SeenWithin: seenWithin})
	if err != nil {
		return nil, fmt.Errorf("read nodes: %w", err)
	}
	edges, err := q.EdgesAt(ctx, db.EdgesAtParams{At: at, SeenWithin: seenWithin})
	if err != nil {
		return nil, fmt.Errorf("read edges: %w", err)
	}
	placements, err := q.PlacementsAt(ctx, at)
	if err != nil {
		return nil, fmt.Errorf("read placements: %w", err)
	}
	pairs, err := q.EdgeHostsAt(ctx, db.EdgeHostsAtParams{At: at, SeenWithin: seenWithin})
	if err != nil {
		return nil, fmt.Errorf("read edge hosts: %w", err)
	}
	overrides, err := q.ListOverrides(ctx)
	if err != nil {
		return nil, fmt.Errorf("read overrides: %w", err)
	}

	g := &Graph{
		Nodes: map[uuid.UUID]*GNode{}, ByKey: map[string]*GNode{}, Children: map[uuid.UUID][]*GNode{},
		EdgeByID: map[uuid.UUID]*GEdge{}, HostsOf: map[uuid.UUID][]*GNode{}, OnHost: map[uuid.UUID][]*GNode{},
		Pairs: map[uuid.UUID][]HostPair{}, Overrides: map[string]map[string]any{}, DataPort: map[uuid.UUID]int{},
	}
	for _, n := range nodes { // in key order
		gn := &GNode{ID: n.ID, Key: n.Key, Type: n.Type, Name: n.Name, Endpoints: n.Endpoints, FirstSeen: n.FirstSeenAt, LastSeen: n.LastSeenAt}
		if n.ScheduledSeenAt != nil {
			gn.Scheduled = *n.ScheduledSeenAt
		}
		if n.ParentID.Valid {
			gn.ParentID = n.ParentID.UUID
		}
		_ = json.Unmarshal(n.Attributes, &gn.Attrs)
		g.Nodes[gn.ID], g.ByKey[gn.Key] = gn, gn
	}
	// A deploy starts a new container under a new hashed name. The old one
	// leaves the map once it has gone unseen for Unseen while another
	// container with the same clean name under the same parent is still
	// seen, or was replaced by one first seen after it was last seen,
	// whichever started first. Replicas running side by side keep being
	// seen and all stay.
	type slot struct {
		parent uuid.UUID
		name   string
	}
	newest, seen := map[slot]*GNode{}, map[slot]bool{}
	gone := func(n *GNode) bool { return n.LastSeen.Before(at.Add(-Unseen)) }
	containers := func(yield func(slot, *GNode) bool) {
		for _, n := range g.Nodes {
			if n.Type == "workload" && n.Attrs["kind"] == "container" && !yield(slot{n.ParentID, CleanName(n.Name, n.Attrs["image"])}, n) {
				return
			}
		}
	}
	for s, n := range containers {
		if m := newest[s]; m == nil || n.FirstSeen.After(m.FirstSeen) {
			newest[s] = n
		}
		seen[s] = seen[s] || !gone(n)
	}
	for s, n := range containers {
		if gone(n) && (seen[s] || n.LastSeen.Before(newest[s].FirstSeen)) {
			delete(g.Nodes, n.ID)
			delete(g.ByKey, n.Key)
		}
	}
	for _, n := range nodes {
		gn := g.Nodes[n.ID]
		if gn == nil {
			continue
		}
		switch {
		case gn.Type == "network":
			g.Networks = append(g.Networks, gn)
		case g.Nodes[gn.ParentID] != nil:
			g.Children[gn.ParentID] = append(g.Children[gn.ParentID], gn)
		}
	}
	for _, e := range edges {
		if g.Nodes[e.FromNodeID] == nil || g.Nodes[e.ToNodeID] == nil {
			continue
		}
		ge := &GEdge{ID: e.ID, Key: e.Key, From: e.FromNodeID, To: e.ToNodeID, Proto: e.Proto}
		if e.Port != nil {
			ge.Port = int(*e.Port)
		}
		g.Edges = append(g.Edges, ge)
		g.EdgeByID[ge.ID] = ge
		// A device reached on a data port is that store, such as a secrets
		// store known only by its address.
		if to := g.Nodes[ge.To]; to.Type == "device" && dataPorts[ge.Port] != "" && (g.DataPort[to.ID] == 0 || ge.Port < g.DataPort[to.ID]) {
			g.DataPort[to.ID] = ge.Port
		}
	}
	for _, p := range placements {
		w, h := g.Nodes[p.WorkloadID], g.Nodes[p.HostID]
		if w != nil && h != nil {
			g.HostsOf[w.ID] = append(g.HostsOf[w.ID], h)
			g.OnHost[h.ID] = append(g.OnHost[h.ID], w)
		}
	}
	// A per-host workload runs on the host it sits under, also after its
	// placement aged out, as on a stale host: both lenses then show it there.
	for _, w := range g.Nodes {
		if h := g.Nodes[w.ParentID]; w.Type == "workload" && h != nil && h.Type == "host" && !slices.Contains(g.HostsOf[w.ID], h) {
			g.HostsOf[w.ID] = append(g.HostsOf[w.ID], h)
			g.OnHost[h.ID] = append(g.OnHost[h.ID], w)
		}
	}
	byKey := func(a, b *GNode) int { return strings.Compare(a.Key, b.Key) }
	for _, l := range g.HostsOf {
		slices.SortFunc(l, byKey)
	}
	for _, l := range g.OnHost {
		slices.SortFunc(l, byKey)
	}
	// An edge ending at a host was seen before the listener behind its port
	// was known; once the same source reaches a workload on that host on the
	// same port, that edge is the one.
	type end struct {
		from, host uuid.UUID
		proto      string
		port       int
	}
	resolved := map[end]bool{}
	for _, e := range g.Edges {
		for _, h := range g.HostsOf[e.To] {
			resolved[end{e.From, h.ID, e.Proto, e.Port}] = true
		}
	}
	g.Edges = slices.DeleteFunc(g.Edges, func(e *GEdge) bool {
		if g.Nodes[e.To].Type == "host" && resolved[end{e.From, e.To, e.Proto, e.Port}] {
			delete(g.EdgeByID, e.ID)
			return true
		}
		return false
	})
	for _, p := range pairs {
		if g.EdgeByID[p.EdgeID] == nil {
			continue
		}
		hp := HostPair{From: p.FromHostID, Via: p.Interfaces}
		if p.ToHostID.Valid {
			hp.To = p.ToHostID.UUID
		}
		g.Pairs[p.EdgeID] = append(g.Pairs[p.EdgeID], hp)
	}
	for _, o := range overrides {
		var f map[string]any
		if json.Unmarshal(o.Fields, &f) == nil {
			g.Overrides[o.TargetType+":"+o.TargetKey] = f
		}
	}
	return g, nil
}

// Name is a node's name on the map: a display name set on it, a data
// store's kind and port for a device reached on one, as "secrets :8200",
// else its stored name.
func (g *Graph) Name(n *GNode) string {
	if s := g.Override("node", n.Key, "display_name"); s != "" {
		return s
	}
	if p := g.DataPort[n.ID]; p != 0 {
		return dataPorts[p] + " :" + strconv.Itoa(p)
	}
	if n.Type == "workload" {
		return CleanName(n.Name, n.Attrs["image"])
	}
	return n.Name
}

// Override returns one override field as a string, or "".
func (g *Graph) Override(targetType, key, field string) string {
	s, _ := g.Overrides[targetType+":"+key][field].(string)
	return s
}

// NetworkOf returns the network node a node belongs to.
func (g *Graph) NetworkOf(n *GNode) *GNode {
	for n != nil && n.Type != "network" {
		n = g.Nodes[n.ParentID]
	}
	return n
}
