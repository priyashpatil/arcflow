package view

import (
	"cmp"
	"crypto/sha1"
	"encoding/hex"
	"errors"
	"fmt"
	"maps"
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/priyashpatil/arcflow/internal/live"
)

// MaxNodes bounds one response, stubs included.
const MaxNodes = 500

// Lenses.
const (
	LensService = "service"
	LensHost    = "host"
)

// ErrNotFound means the requested parent is not on the map.
var ErrNotFound = errors.New("parent node not found")

// Request selects one view.
type Request struct {
	Lens             string
	Parent           uuid.UUID      // uuid.Nil: the root, whose children are the networks
	Depth            int            // levels below Parent to expand, 1 to 3
	Expand           []uuid.UUID    // stored nodes to open as well, where they fit
	DefaultDirection string         // layout direction without an override
	IconBase         string         // CDN base for dashboard-icons names; empty: no name icons
	Plumbing         map[int]string // architecture lens: ports whose links are plumbing, by kind; nil: DefaultPlumbing
}

// Topology is one /topology response.
type Topology struct {
	Parent    *Ref       `json:"parent"`
	Path      []PathItem `json:"path"`
	Depth     DepthInfo  `json:"depth"`
	Truncated bool       `json:"truncated"`
	Warming   bool       `json:"warming,omitempty" doc:"A datasource's first poll since the server started isn't in yet, so traffic and health are still loading"`
	Layout    Layout     `json:"layout"`
	Revision  int64      `json:"revision"`
	Nodes     []Node     `json:"nodes"`
	Edges     []Edge     `json:"edges"`
	Alerts    []MapAlert `json:"alerts"`
}

// MapAlert is a firing alert in a view, with the stored node it names, if any,
// and the way to that node from the view's parent.
type MapAlert struct {
	live.Alert
	NodeID   *uuid.UUID  `json:"node_id" doc:"The stored node the alert names; null when it names none"`
	NodeName string      `json:"node_name,omitempty" doc:"That node's name as the map shows it"`
	Path     []uuid.UUID `json:"path" doc:"Stored nodes below the view's parent down to node_id, outermost first, to open in place to reach it; empty when node_id is null"`
}

// Ref names a stored node.
type Ref struct {
	NodeID uuid.UUID `json:"node_id"`
	Key    string    `json:"key"`
	Name   string    `json:"name"`
}

// PathItem is one breadcrumb from the network down to the parent.
type PathItem struct {
	NodeID uuid.UUID `json:"node_id"`
	Name   string    `json:"name"`
	Type   string    `json:"type" enum:"network,group,host,workload,device,external"`
	Status string    `json:"status" enum:"healthy,degraded,down,stale" doc:"As the node's card shows it, rolled up from what it holds"`
}

// DepthInfo reports the depth asked for and the depth that fit.
type DepthInfo struct {
	Requested int `json:"requested"`
	Used      int `json:"used"`
}

// Layout tells the client how to lay the view out.
type Layout struct {
	Direction string `json:"direction" enum:"right,down,left,up"`
}

// Node is one node of a view. ID and ParentID are view IDs.
type Node struct {
	ID         string            `json:"id"`
	NodeID     uuid.UUID         `json:"node_id"`
	Key        string            `json:"key"`
	Type       string            `json:"type" enum:"network,group,host,workload,device,external,stub"`
	ParentID   *string           `json:"parent_id"`
	Name       string            `json:"name"`
	IconURL    *string           `json:"icon_url"`
	Category   string            `json:"category,omitempty" enum:"database,proxy,exporter,system" doc:"A workload's broad kind, for a generic icon when it has none"`
	Status     string            `json:"status" enum:"healthy,degraded,down,stale"`
	Collapsed  bool              `json:"collapsed"`
	ChildCount int               `json:"child_count"`
	Attributes map[string]string `json:"attributes,omitempty"`
	// Alerts count the firing alerts on the node, and on everything
	// inside it while it is collapsed.
	AlertCount    int         `json:"alert_count" doc:"Firing alerts on the node, and inside it while it is collapsed"`
	AlertSeverity string      `json:"alert_severity,omitempty" doc:"The most severe of those alerts' severity labels"`
	Role          string      `json:"role,omitempty" enum:"entry,edge,apps,data,external" doc:"Architecture lens: the column the card sits in"`
	Members       []uuid.UUID `json:"members,omitempty" doc:"Architecture lens: the stored nodes the card stands for"`
	Plumbing      bool        `json:"plumbing,omitempty" doc:"Architecture lens: every link of the card is plumbing; the map hides such cards by default"`
}

// Edge is one link between two view nodes: the stored edges between them,
// or beneath them when Aggregate.
type Edge struct {
	ID          string      `json:"id"`
	Source      string      `json:"source"`
	Target      string      `json:"target"`
	EdgeIDs     []uuid.UUID `json:"edge_ids"`
	Name        *string     `json:"name"`
	Ports       []string    `json:"ports"`
	Via         []string    `json:"via" doc:"Interfaces of the destination hosts' addresses its connections reach, such as wg0"`
	RateBps     float64     `json:"rate_bps"`
	Connections int         `json:"connections"`
	Status      string      `json:"status" enum:"healthy,stale"`
	Aggregate   bool        `json:"aggregate"`
	Forwarded   bool        `json:"forwarded" doc:"Clients' traffic a host routes on: the leg from the clients to that host, or from it to the destination"`
	Hidden      []string    `json:"hidden,omitempty" doc:"Architecture lens: the kinds of plumbing, such as SSH or monitoring, all its connections are; the map hides such links by default"`
	// Reported says a host that reports its traffic had a sample, for
	// replay frames; live polls mark such hosts stale instead.
	Reported bool `json:"-"`
}

type vnode struct {
	g        *GNode
	id       string
	path     string
	parent   *vnode
	leafHost bool   // a host frame under a workload in the service lens
	under    *GNode // host lens: the host a workload sits under
	expanded bool
	children []*vnode
	stub     bool
}

type builder struct {
	g    *Graph
	h    *Health
	req  Request
	memo map[uuid.UUID]string
	vis  map[uuid.UUID]*vnode
	pair map[[2]uuid.UUID]*vnode      // service: (workload, host); host lens: (host, workload)
	nets map[uuid.UUID][]netip.Prefix // network -> its hosts' zones, built on first use
}

// Build makes one view. It reads only g and h, so views for many
// subscribers can share them.
func Build(g *Graph, h *Health, req Request) (*Topology, error) {
	if req.Lens == "" {
		req.Lens = LensService
	}
	if req.Lens != LensService && req.Lens != LensHost && req.Lens != LensArchitecture {
		return nil, fmt.Errorf("unknown lens %q", req.Lens)
	}
	if req.Plumbing == nil {
		req.Plumbing = DefaultPlumbing
	}
	req.Depth = min(max(req.Depth, 1), 3)
	b := &builder{g: g, h: h, req: req, memo: map[uuid.UUID]string{},
		vis: map[uuid.UUID]*vnode{}, pair: map[[2]uuid.UUID]*vnode{}}
	// The architecture lens shows a network, the one its parent is in, or
	// at the root the networks alone.
	if req.Lens == LensArchitecture {
		if req.Parent == uuid.Nil {
			b.req.Depth, b.req.Expand = 1, nil
			req = b.req
		} else if p := g.Nodes[req.Parent]; p == nil {
			return nil, ErrNotFound
		} else if net := g.NetworkOf(p); net != nil {
			return b.architecture(net), nil
		}
	}

	t := &Topology{Depth: DepthInfo{Requested: req.Depth}, Layout: Layout{Direction: req.DefaultDirection},
		Nodes: []Node{}, Edges: []Edge{}, Alerts: []MapAlert{}, Path: []PathItem{}}
	root := &vnode{path: req.Lens}
	var parentAnc []*GNode // the parent's lens ancestors, network first, parent last
	if req.Parent != uuid.Nil {
		p := g.Nodes[req.Parent]
		if p == nil {
			return nil, ErrNotFound
		}
		parentAnc = b.ancestors(p, uuid.Nil)
		for _, a := range parentAnc {
			t.Path = append(t.Path, PathItem{NodeID: a.ID, Name: b.name(a), Type: a.Type, Status: b.agg(a)})
			root.path += "/" + a.Key
		}
		root.g = p
		t.Parent = &Ref{NodeID: p.ID, Key: p.Key, Name: b.name(p)}
		if d := g.Override("node", p.Key, "layout_direction"); d != "" {
			t.Layout.Direction = d
		}
	}

	// Expand level by level while the whole level fits.
	level := b.childrenOf(root)
	if len(level) > MaxNodes {
		level, t.Truncated = level[:MaxNodes], true
	}
	root.children = level
	total, used := len(level), 1
	for d := 2; d <= req.Depth && !t.Truncated; d++ {
		kids := make([][]*vnode, len(level))
		n := 0
		for i, v := range level {
			kids[i] = b.childrenOf(v)
			n += len(kids[i])
		}
		if n == 0 || total+n > MaxNodes {
			break
		}
		var next []*vnode
		for i, v := range level {
			if len(kids[i]) > 0 {
				v.expanded, v.children = true, kids[i]
				next = append(next, kids[i]...)
			}
		}
		level, total, used = next, total+n, d
	}
	t.Depth.Used = used

	// Then open the nodes asked for, in tree order, while each one fits.
	// Unknown or hidden ones are ignored, so old links stay valid.
	if want := setOf(req.Expand); len(want) > 0 && !t.Truncated {
		var walk func(v *vnode)
		walk = func(v *vnode) {
			for _, c := range v.children {
				if !c.expanded && want[c.g.ID] {
					if kids := b.childrenOf(c); len(kids) > 0 && total+len(kids) <= MaxNodes {
						c.expanded, c.children = true, kids
						total += len(kids)
					}
				}
				walk(c)
			}
		}
		walk(root)
	}

	all := t.collect(root)
	for _, v := range all {
		b.index(v)
	}
	stubs := map[string]*vnode{}
	t.Edges = b.edges(parentAnc, stubs, MaxNodes-total)

	for _, v := range all {
		t.Nodes = append(t.Nodes, b.node(v))
	}
	instances(t.Nodes, all)
	for _, k := range slices.Sorted(maps.Keys(stubs)) {
		t.Nodes = append(t.Nodes, b.node(stubs[k]))
	}

	t.Alerts = b.alerts(root)
	return t, nil
}

// instances tells apart workloads of one name side by side under one
// parent, such as replicas of an app: each gets attribute started, when it
// was first seen, and tag, its image's tag, when their tags differ; and
// they are listed newest first, in the places they held. ns[i] is vs[i].
func instances(ns []Node, vs []*vnode) {
	same := map[string][]int{}
	for i, n := range ns {
		if n.Type == "workload" && n.ParentID != nil {
			k := *n.ParentID + "\x00" + n.Name
			same[k] = append(same[k], i)
		}
	}
	for _, idx := range same {
		if len(idx) < 2 {
			continue
		}
		tags := map[string]bool{}
		for _, i := range idx {
			tags[imageTag(vs[i].g.Attrs["image"])] = true
		}
		byAge := slices.Clone(idx)
		slices.SortStableFunc(byAge, func(a, b int) int { return vs[b].g.FirstSeen.Compare(vs[a].g.FirstSeen) })
		moved := make([]Node, len(idx))
		for j, i := range byAge {
			n := ns[i]
			n.Attributes = maps.Clone(n.Attributes)
			if n.Attributes == nil {
				n.Attributes = map[string]string{}
			}
			n.Attributes["started"] = vs[i].g.FirstSeen.UTC().Format(time.RFC3339)
			if t := imageTag(vs[i].g.Attrs["image"]); len(tags) > 1 && t != "" {
				n.Attributes["tag"] = t
			}
			moved[j] = n
		}
		for j, i := range idx {
			ns[i] = moved[j]
		}
	}
}

// imageTag is an image reference's tag, or the start of its digest.
func imageTag(image string) string {
	if at := strings.LastIndexByte(image, '@'); at >= 0 {
		d := image[at+1:]
		d = d[strings.IndexByte(d, ':')+1:]
		return d[:min(len(d), 12)]
	}
	if c := strings.LastIndexByte(image, ':'); c > strings.LastIndexByte(image, '/') {
		return image[c+1:]
	}
	return ""
}

// alerts lists the firing alerts within the view's parent: those on nodes
// under it, each with the lens path to its node, and, when the parent is a
// network or the root, those that name no node.
func (b *builder) alerts(root *vnode) []MapAlert {
	out := []MapAlert{}
	for id, as := range b.h.Alerts {
		n := b.g.Nodes[id]
		if n == nil {
			continue
		}
		chain := b.ancestors(n, uuid.Nil)
		if root.g != nil {
			i := slices.Index(chain, root.g)
			if i < 0 || i == len(chain)-1 {
				continue
			}
			chain = chain[i+1:]
		}
		path := make([]uuid.UUID, len(chain))
		for i, c := range chain {
			path[i] = c.ID
		}
		for _, a := range as {
			out = append(out, MapAlert{Alert: a, NodeID: &n.ID, NodeName: b.name(n), Path: path})
		}
	}
	if root.g == nil || root.g.Type == "network" {
		for _, a := range b.h.Unplaced {
			if root.g == nil || a.Network == "" || "network:"+a.Network == root.g.Key {
				out = append(out, MapAlert{Alert: a, Path: []uuid.UUID{}})
			}
		}
	}
	slices.SortFunc(out, func(x, y MapAlert) int {
		if c := severity[y.Severity] - severity[x.Severity]; c != 0 {
			return c
		}
		return strings.Compare(x.Name+x.ID, y.Name+y.ID)
	})
	return out
}

// severity ranks alert severity labels; others rank below info.
var severity = map[string]int{"critical": 3, "warning": 2, "info": 1}

type alertSum struct {
	count    int
	severity string
}

func (s alertSum) add(o alertSum) alertSum {
	if o.count > 0 && (s.count == 0 || severity[o.severity] > severity[s.severity]) {
		s.severity = o.severity
	}
	s.count += o.count
	return s
}

// alertsOn sums the firing alerts on stored node n, and on what it holds in
// the lens when inside is set, as status rolls up.
func (b *builder) alertsOn(n *GNode, inside bool) alertSum {
	var s alertSum
	for _, a := range b.h.Alerts[n.ID] {
		s = s.add(alertSum{1, a.Severity})
	}
	if inside && (n.Type == "network" || n.Type == "group" || n.Type == "host") {
		for _, c := range b.lensChildren(&vnode{g: n}) {
			s = s.add(b.alertsOn(c, true))
		}
	}
	return s
}

// collect lists a view's nodes depth first, in key order.
func (t *Topology) collect(root *vnode) []*vnode {
	var out []*vnode
	var walk func(v *vnode)
	walk = func(v *vnode) {
		for _, c := range v.children {
			out = append(out, c)
			walk(c)
		}
	}
	walk(root)
	return out
}

// lensChildren returns a stored node's children in the lens tree.
func (b *builder) lensChildren(v *vnode) []*GNode {
	g := b.g
	if v.g == nil {
		return g.Networks
	}
	n := v.g
	if b.req.Lens == LensHost {
		switch n.Type {
		case "network":
			var out []*GNode
			for _, c := range g.Children[n.ID] {
				if c.Type == "host" || c.Type == "device" || c.Type == "external" {
					out = append(out, c)
				}
			}
			return out
		case "host":
			return g.OnHost[n.ID]
		}
		return nil
	}
	switch {
	case v.leafHost:
		return nil
	case n.Type == "workload":
		// The host an ungrouped workload already sits in would only repeat it.
		return slices.DeleteFunc(slices.Clone(g.HostsOf[n.ID]), v.within)
	}
	return g.Children[n.ID]
}

// within reports whether n frames v already.
func (v *vnode) within(n *GNode) bool {
	for p := v.parent; p != nil; p = p.parent {
		if p.g == n {
			return true
		}
	}
	return false
}

func (b *builder) childrenOf(v *vnode) []*vnode {
	var out []*vnode
	for _, c := range b.lensChildren(v) {
		cv := &vnode{g: c, parent: v, path: v.path + "/" + c.Key}
		if b.req.Lens == LensService && v.g != nil && v.g.Type == "workload" {
			cv.leafHost = true
		}
		if b.req.Lens == LensHost && c.Type == "workload" {
			cv.under = v.g
		}
		cv.id = viewID(cv.path)
		out = append(out, cv)
	}
	return out
}

func (b *builder) index(v *vnode) {
	switch {
	case v.leafHost:
		b.pair[[2]uuid.UUID{v.parent.g.ID, v.g.ID}] = v
	case v.under != nil:
		b.pair[[2]uuid.UUID{v.under.ID, v.g.ID}] = v
	default:
		b.vis[v.g.ID] = v
	}
}

// ancestors returns n's lens ancestry, network first and n last. In the host
// lens a workload sits under host when known.
// Path lists the stored nodes from stored node id's network down to it in
// the lens, as an alert's path does; a workload in the host lens goes under
// its first host. It is nil for a node the graph doesn't hold.
func Path(g *Graph, lens string, id uuid.UUID) []uuid.UUID {
	n := g.Nodes[id]
	if n == nil {
		return nil
	}
	b := &builder{g: g, req: Request{Lens: cmp.Or(lens, LensService)}}
	var out []uuid.UUID
	for _, a := range b.ancestors(n, uuid.Nil) {
		out = append(out, a.ID)
	}
	return out
}

// Status is stored node id's status as the map shows it in the lens: a
// network's, group's, or host's is the worst of its own and its members',
// leaving out retired members (see Health).
func Status(g *Graph, h *Health, lens string, id uuid.UUID) string {
	n := g.Nodes[id]
	if n == nil {
		return StatusHealthy
	}
	b := &builder{g: g, h: h, req: Request{Lens: cmp.Or(lens, LensService)}, memo: map[uuid.UUID]string{}}
	return b.agg(n)
}

func (b *builder) ancestors(n *GNode, host uuid.UUID) []*GNode {
	var chain []*GNode
	if b.req.Lens == LensHost && n.Type == "workload" {
		chain = append(chain, n)
		h := b.g.Nodes[host]
		if h == nil && len(b.g.HostsOf[n.ID]) > 0 {
			h = b.g.HostsOf[n.ID][0]
		}
		if h == nil {
			return chain
		}
		n = h
	}
	for ; n != nil; n = b.g.Nodes[n.ParentID] {
		if b.req.Lens == LensHost && n.Type == "group" {
			continue
		}
		chain = append(chain, n)
		if n.Type == "network" {
			break
		}
	}
	slices.Reverse(chain)
	return chain
}

// rep returns the deepest view node that shows stored node n, given the host
// the link runs through, or nil when n is outside the view.
func (b *builder) rep(n *GNode, host uuid.UUID) *vnode {
	if b.req.Lens == LensService {
		if v := b.vis[n.ID]; v != nil {
			if v.expanded && host != uuid.Nil {
				if hv := b.pair[[2]uuid.UUID{n.ID, host}]; hv != nil {
					return hv
				}
			}
			return v
		}
	} else if n.Type == "workload" {
		if host == uuid.Nil && len(b.g.HostsOf[n.ID]) > 0 {
			host = b.g.HostsOf[n.ID][0].ID
		}
		if v := b.pair[[2]uuid.UUID{host, n.ID}]; v != nil {
			return v
		}
	}
	chain := b.ancestors(n, host)
	for i := len(chain) - 1; i >= 0; i-- {
		if v := b.vis[chain[i].ID]; v != nil {
			return v
		}
	}
	return nil
}

// stub returns the stand-in for an end outside the view: its ancestor just
// below where its ancestry leaves the parent's.
func (b *builder) stub(n *GNode, host uuid.UUID, parentAnc []*GNode, stubs map[string]*vnode, budget *int) *vnode {
	chain := b.ancestors(n, host)
	var s *GNode
	for i, a := range chain {
		if i >= len(parentAnc) || parentAnc[i].ID != a.ID {
			s = a
			break
		}
	}
	if s == nil {
		return nil
	}
	if v := stubs[s.Key]; v != nil {
		return v
	}
	if *budget <= 0 {
		return nil
	}
	*budget--
	v := &vnode{g: s, stub: true, path: "stub/" + s.Key}
	v.id = viewID(v.path)
	stubs[s.Key] = v
	return v
}

type edgeAgg struct {
	src, dst  *vnode
	ids       map[uuid.UUID]bool
	ports     map[string]bool
	via       map[string]bool
	traffic   live.Traffic
	aggregate bool
	reported  bool
}

type aggKey struct {
	src, dst  string
	forwarded bool
}

func (b *builder) edges(parentAnc []*GNode, stubs map[string]*vnode, budget int) []Edge {
	aggs := map[aggKey]*edgeAgg{}
	end := func(n *GNode, host uuid.UUID) *vnode {
		if v := b.rep(n, host); v != nil {
			return v
		}
		return b.stub(n, host, parentAnc, stubs, &budget)
	}
	add := func(src, dst *vnode, e *GEdge, p HostPair, forwarded, via bool) {
		if src == nil || dst == nil || src == dst {
			return
		}
		k := aggKey{src.id, dst.id, forwarded}
		a := aggs[k]
		if a == nil {
			a = &edgeAgg{src: src, dst: dst, ids: map[uuid.UUID]bool{}, ports: map[string]bool{}, via: map[string]bool{}}
			aggs[k] = a
		}
		a.ids[e.ID] = true
		port := e.Proto
		if e.Port != 0 {
			port += "/" + strconv.Itoa(e.Port)
		}
		a.ports[port] = true
		if via {
			for _, v := range p.Via {
				a.via[v] = true
			}
		}
		a.reported = a.reported || b.reported(p)
		tr := b.h.Live.Pairs[live.Pair{Edge: e.ID, FromHost: p.From, ToHost: p.To}]
		a.traffic.RateBps += tr.RateBps
		a.traffic.Connections += tr.Connections
		if src.stub || dst.stub || src.g.ID != e.From || dst.g.ID != e.To {
			a.aggregate = true
		}
	}
	for _, e := range b.g.Edges {
		pairs := b.g.Pairs[e.ID]
		if len(pairs) == 0 {
			pairs = []HostPair{{}}
		}
		from, to := b.g.Nodes[e.From], b.g.Nodes[e.To]
		for _, p := range pairs {
			if b.rep(from, p.From) == nil && b.rep(to, p.To) == nil {
				continue
			}
			src, dst := end(from, p.From), end(to, p.To)
			// Clients' traffic a host routes on runs through that host: from
			// the clients to it, then on to the destination, unless both
			// sit in one box.
			if gw := b.g.Nodes[p.From]; from.Attrs["clients"] != "" && gw != nil && gw.Type == "host" {
				if g := end(gw, gw.ID); g != nil && g != dst {
					add(src, g, e, p, true, false)
					add(g, dst, e, p, true, true)
					continue
				}
			}
			add(src, dst, e, p, false, true)
		}
	}
	out := []Edge{}
	for _, k := range slices.SortedFunc(maps.Keys(aggs), func(x, y aggKey) int {
		return cmp.Or(strings.Compare(x.src+x.dst, y.src+y.dst), cmp.Compare(btoi(x.forwarded), btoi(y.forwarded)))
	}) {
		a := aggs[k]
		ids := slices.SortedFunc(maps.Keys(a.ids), func(x, y uuid.UUID) int { return strings.Compare(x.String(), y.String()) })
		id := a.src.id + ">" + a.dst.id
		if k.forwarded {
			id += ">forwarded"
		}
		e := Edge{
			ID: viewID(id), Source: a.src.id, Target: a.dst.id, EdgeIDs: ids,
			Ports: slices.Sorted(maps.Keys(a.ports)), Via: append([]string{}, slices.Sorted(maps.Keys(a.via))...), RateBps: a.traffic.RateBps, Connections: a.traffic.Connections,
			Status: StatusHealthy, Aggregate: a.aggregate, Forwarded: k.forwarded, Reported: a.reported,
		}
		if b.status(a.src) == StatusStale || b.status(a.dst) == StatusStale {
			e.Status = StatusStale
		}
		if len(ids) == 1 {
			if name := b.g.Override("edge", b.g.EdgeByID[ids[0]].Key, "display_name"); name != "" {
				e.Name = &name
			}
		}
		out = append(out, e)
	}
	return out
}

func (b *builder) node(v *vnode) Node {
	n := Node{
		ID: v.id, NodeID: v.g.ID, Key: v.g.Key, Type: v.g.Type, Name: b.name(v.g),
		Status: b.status(v), ChildCount: len(b.lensChildren(v)), Attributes: v.g.Attrs,
		IconURL: b.icon(v.g), Category: category(v.g),
	}
	if v.stub {
		n.Type, n.ChildCount = "stub", 0
	}
	if !v.stub {
		a := b.alertsOn(v.g, !v.expanded && !v.leafHost)
		n.AlertCount, n.AlertSeverity = a.count, a.severity
	}
	if v.parent != nil && v.parent.id != "" {
		pid := v.parent.id
		n.ParentID = &pid
	}
	if z := b.zone(v.g); z != "" && v.g.Attrs["zone"] == "" {
		n.Attributes = maps.Clone(v.g.Attrs)
		if n.Attributes == nil {
			n.Attributes = map[string]string{}
		}
		n.Attributes["zone"] = z
	}
	if v.g.Type == "workload" && !v.stub {
		n.Attributes = b.idle(n.Attributes, []*GNode{v.g})
	}
	n.Collapsed = !v.expanded && n.ChildCount > 0
	return n
}

// idle adds to attrs, a copy when it adds anything, what the workloads ws
// stand for are doing when none of them runs: stopped, when discovery last
// saw any of them, once all are unseen; else last_run, when all are unseen
// or scheduled and a timer starts at least one.
func (b *builder) idle(attrs map[string]string, ws []*GNode) map[string]string {
	var last time.Time
	unseen, scheduled := 0, 0
	for _, w := range ws {
		switch {
		case b.h.Unseen[w.ID]:
			unseen++
		case b.h.Scheduled[w.ID]:
			scheduled++
		default:
			continue
		}
		if w.LastSeen.After(last) {
			last = w.LastSeen
		}
	}
	key := "stopped"
	switch {
	case len(ws) == 0 || unseen+scheduled < len(ws):
		return attrs
	case scheduled > 0:
		key = "last_run"
	}
	attrs = maps.Clone(attrs)
	if attrs == nil {
		attrs = map[string]string{}
	}
	attrs[key] = last.UTC().Format(time.RFC3339)
	return attrs
}

// zone is the zone a group, workload or device sits in, as a host's zone
// attribute names it: a group's or workload's when every host it runs on
// is in that one zone, a device's when its address lies in a zone of its
// network's hosts; empty otherwise.
func (b *builder) zone(n *GNode) string {
	switch n.Type {
	case "group", "workload":
		z := ""
		for _, h := range b.hostsUnder(n) {
			if hz := h.Attrs["zone"]; hz == "" || z != "" && hz != z {
				return ""
			} else {
				z = hz
			}
		}
		return z
	case "device":
		if b.nets == nil {
			b.nets = map[uuid.UUID][]netip.Prefix{}
			for _, h := range b.g.Nodes {
				if p, err := netip.ParsePrefix(h.Attrs["zone"]); h.Type == "host" && err == nil && !slices.Contains(b.nets[h.ParentID], p) {
					b.nets[h.ParentID] = append(b.nets[h.ParentID], p)
				}
			}
		}
		best := netip.Prefix{}
		for _, e := range n.Endpoints {
			parts := strings.Split(e, "/") // network/address
			if len(parts) < 2 {
				continue
			}
			a, err := netip.ParseAddr(parts[1])
			if err != nil {
				continue
			}
			for _, p := range b.nets[n.ParentID] {
				if p.Contains(a.Unmap()) && p.Bits() > best.Bits() {
					best = p
				}
			}
		}
		if best.IsValid() {
			return best.String()
		}
	}
	return ""
}

// hostsUnder lists the hosts a workload runs on, or a group's workloads run
// on.
func (b *builder) hostsUnder(n *GNode) []*GNode {
	if n.Type == "workload" {
		return b.g.HostsOf[n.ID]
	}
	var out []*GNode
	for _, c := range b.g.Children[n.ID] {
		if c.Type == "group" || c.Type == "workload" {
			out = append(out, b.hostsUnder(c)...)
		}
	}
	return out
}

func (b *builder) name(n *GNode) string { return b.g.Name(n) }

// Name is a stored node's name as the map shows it, or "" for one the
// graph doesn't hold.
func Name(g *Graph, id uuid.UUID) string {
	if n := g.Nodes[id]; n != nil {
		return g.Name(n)
	}
	return ""
}

// reported says the host whose exporter counts a host pair's traffic had a
// sample: the sender's, or the receiver's for a client without an exporter,
// whose from end is an external or device. An edge no host has seen lately
// has no pair, and no host that counts it.
func (b *builder) reported(p HostPair) bool {
	h := b.g.Nodes[p.From]
	if h != nil && h.Type != "host" {
		h = b.g.Nodes[p.To]
	}
	return h != nil && h.Type == "host" && b.h.Live.Hosts[h.Key]
}

// status is a view node's health: a container's is the worst of its own and
// its members'; a host frame under a workload shows the host's own.
func (b *builder) status(v *vnode) string {
	if v.leafHost {
		return b.h.Own[v.g.ID]
	}
	return b.agg(v.g)
}

func (b *builder) agg(n *GNode) string {
	if s, ok := b.memo[n.ID]; ok {
		return s
	}
	s := b.h.Own[n.ID]
	if s == "" {
		s = StatusHealthy
	}
	if n.Type == "network" || n.Type == "group" || n.Type == "host" {
		for _, c := range b.lensChildren(&vnode{g: n}) {
			if !b.h.Retired[c.ID] && !b.h.Unseen[c.ID] {
				s = Worst(s, b.agg(c))
			}
		}
		b.memo[n.ID] = s
	}
	return s
}

func (b *builder) icon(n *GNode) *string {
	name := b.g.Override("node", n.Key, "icon")
	if strings.HasPrefix(name, "https://") {
		return &name
	}
	switch {
	case name != "":
	case n.Type == "workload":
		name = iconName(n.Attrs["image"], n.Name)
	case n.Type == "external":
		name = outsideIcon(n.Attrs["org"], n.Attrs["domain"])
	}
	if name == "" || b.req.IconBase == "" {
		return nil
	}
	// The map is dark: a logo with a variant for dark backgrounds uses it.
	if iconNames[name+"-light"] {
		name += "-light"
	}
	u := strings.TrimRight(b.req.IconBase, "/") + "/" + name + ".svg"
	return &u
}

func btoi(b bool) int {
	if b {
		return 1
	}
	return 0
}

func setOf(ids []uuid.UUID) map[uuid.UUID]bool {
	set := make(map[uuid.UUID]bool, len(ids))
	for _, id := range ids {
		set[id] = true
	}
	return set
}

func viewID(path string) string {
	sum := sha1.Sum([]byte(path))
	return "v:" + hex.EncodeToString(sum[:6])
}
