// Package store writes a decoded structure poll as node, edge, placement,
// and edge-host rows, linking connections in SQL. Keys and endpoints are
// described in internal/db/migrations/00001_init.sql.
package store

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/priyashpatil/arcflow/internal/db"
	"github.com/priyashpatil/arcflow/internal/ipranges"
	"github.com/priyashpatil/arcflow/internal/topology"
	"github.com/priyashpatil/arcflow/pkg/contract"
)

// Windows are the time-based archive and retention settings.
type Windows struct {
	ArchiveAfter time.Duration // unseen nodes and edges leave the map; 24 h
	Retention    time.Duration // archived rows are deleted; 90 days
}

// Store serializes topology writes from every datasource.
type Store struct {
	pool   *pgxpool.Pool
	win    Windows
	ranges *ipranges.Ranges // names public peers by provider; nil for none
	mu     sync.Mutex       // one topology write at a time, so shared keys never deadlock
}

// New returns a store.
func New(pool *pgxpool.Pool, win Windows, ranges *ipranges.Ranges) *Store {
	return &Store{pool: pool, win: win, ranges: ranges}
}

// Link ties one connection series to the stored edge it became, for the live
// poller to attribute traffic.
type Link struct {
	Conn             topology.Conn
	EdgeID           uuid.UUID
	FromHost, ToHost uuid.UUID // ToHost is uuid.Nil when unknown
}

type nodeRow struct {
	key, typ, parent, name string
	attrs                  map[string]string
	endpoints              []string
}

// Apply writes one structure poll in a single transaction and returns its
// links.
func (s *Store) Apply(ctx context.Context, st topology.Structure, now time.Time) ([]Link, error) {
	s.ensureRanges(ctx, st.Conns)
	s.mu.Lock()
	defer s.mu.Unlock()
	var links []Link
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		q := db.New(tx)
		var err error
		links, err = apply(ctx, q, st, s.ranges, now)
		if err != nil {
			return err
		}
		return s.cleanup(ctx, q, now)
	})
	return links, err
}

// ensureRanges loads the provider ranges, outside any transaction, before
// the first poll with a public peer to name.
func (s *Store) ensureRanges(ctx context.Context, conns []topology.Conn) {
	if s.ranges == nil {
		return
	}
	for _, c := range conns {
		switch topology.PeerForm(c.Peer) {
		case topology.PeerNet:
			s.ranges.Ensure(ctx)
			return
		case topology.PeerIP:
			if a, err := netip.ParseAddr(c.Peer); err == nil && a.Unmap().IsGlobalUnicast() && !a.Unmap().IsPrivate() {
				s.ranges.Ensure(ctx)
				return
			}
		}
	}
}

// rangeNode is the provider external for a peer in a published range, keyed
// by what the range names, so every peer in it shares one node.
func rangeNode(ranges *ipranges.Ranges, network, peer string) (nodeRow, bool) {
	rg, ok := ranges.Lookup(peer)
	if !ok {
		return nodeRow{}, false
	}
	k := "external:" + network + "/ranges/" + slug(rg.Provider) + "/" + slug(rg.Service) + "/" + slug(rg.Region)
	match := "range"
	if rg.Likely {
		k += "/likely"
		match = "likely"
	}
	return nodeRow{key: k, typ: "external", parent: "network:" + network, name: rg.Label(),
		attrs: map[string]string{"provider": rg.Provider, "service": rg.Service, "region": rg.Region, "match": match}}, true
}

// slug keeps a key segment to [a-z0-9._-]; "-" stands for an empty one.
func slug(s string) string {
	if s == "" {
		return "-"
	}
	return strings.Map(func(r rune) rune {
		switch {
		case 'a' <= r && r <= 'z', '0' <= r && r <= '9', r == '.', r == '-':
			return r
		case 'A' <= r && r <= 'Z':
			return r + 'a' - 'A'
		}
		return '_'
	}, s)
}

// netKey is the external of its own an address or network peer had before
// public peers were named outside and private ones became devices; a
// private network peer nothing else names still has one.
func netKey(network, peer string) string { return "external:" + network + "/" + peer }

func apply(ctx context.Context, q *db.Queries, st topology.Structure, ranges *ipranges.Ranges, now time.Time) ([]Link, error) {
	networks := map[string]nodeRow{}
	level1 := map[string]nodeRow{} // groups, hosts
	workloads := map[string]nodeRow{}

	network := func(n string) string {
		k := "network:" + n
		networks[k] = nodeRow{key: k, typ: "network", name: n}
		return k
	}
	for _, h := range st.Hosts {
		nk := network(h.Network)
		eps := make([]string, 0, len(h.Addrs))
		for _, a := range h.Addrs {
			eps = append(eps, h.Network+"/"+a)
		}
		k := hostKey(h.Network, h.Name)
		level1[k] = nodeRow{key: k, typ: "host", parent: nk, name: h.Name, attrs: h.Attrs, endpoints: eps}
	}
	type placement struct{ workload, host string }
	var placements []placement
	for _, w := range st.Workloads {
		nk := network(w.Network)
		parent := nk
		switch {
		case w.Group != "":
			gk := "group:" + w.Network + "/" + w.Group
			level1[gk] = nodeRow{key: gk, typ: "group", parent: nk, name: w.Group}
			parent = gk
		case perHost(w.Kind):
			parent = hostKey(w.Network, w.Host)
		}
		k := workloadKey(w.Network, w.Key)
		row, seen := workloads[k]
		if !seen {
			name := w.Name
			if name == "" {
				name = w.Key
			}
			row = nodeRow{key: k, typ: "workload", parent: parent, name: name,
				attrs: map[string]string{"kind": w.Kind, "role": w.Role, "image": w.Image, "group": w.Group, "workload": w.Key}}
		}
		row.endpoints = append(row.endpoints, w.Endpoints...)
		workloads[k] = row
		placements = append(placements, placement{k, hostKey(w.Network, w.Host)})
	}

	dropSharedEndpoints(level1, workloads)
	for _, level := range []map[string]nodeRow{networks, level1, workloads} {
		if err := upsertNodes(ctx, q, level, now); err != nil {
			return nil, err
		}
	}
	// A running workload stays seen, and placed on its host, without sockets;
	// only rows discovery has created are touched.
	if len(st.Running) > 0 {
		p := db.MarkRunningParams{Now: now}
		for _, r := range st.Running {
			k := workloadKey(r.Network, r.Workload)
			p.Keys = append(p.Keys, k)
			placements = append(placements, placement{k, hostKey(r.Network, r.Host)})
		}
		if err := q.MarkRunning(ctx, p); err != nil {
			return nil, fmt.Errorf("mark running: %w", err)
		}
	}
	if len(placements) > 0 {
		p := db.UpsertPlacementsParams{Now: now}
		for _, pl := range placements {
			p.WorkloadKeys = append(p.WorkloadKeys, pl.workload)
			p.HostKeys = append(p.HostKeys, pl.host)
		}
		if err := q.UpsertPlacements(ctx, p); err != nil {
			return nil, fmt.Errorf("upsert placements: %w", err)
		}
	}
	if len(st.Triggers) > 0 {
		p := db.MarkScheduledParams{Now: now}
		for _, t := range st.Triggers {
			p.Keys = append(p.Keys, workloadKey(t.Network, t.Workload))
		}
		if err := q.MarkScheduled(ctx, p); err != nil {
			return nil, fmt.Errorf("mark scheduled: %w", err)
		}
	}

	// Peers no node explains are named outside the network (see outside),
	// or else are devices in it: a private address is something on the
	// network, such as a scraped switch (an `up` target has its address) or
	// a provider's resolver. A peer named outside releases the external of
	// its own it may have had.
	var ipPeers db.UnresolvedPeerIPsParams
	others := map[string]nodeRow{}
	var released []string
	for _, c := range st.Conns {
		if c.Client != "" {
			r := clientsNode(c.Network, c.Client)
			others[r.key] = r
			if c.Direction == contract.DirectionInbound {
				continue
			}
		}
		switch topology.PeerForm(c.Peer) {
		case topology.PeerIP:
			ipPeers.Networks = append(ipPeers.Networks, c.Network)
			ipPeers.Peers = append(ipPeers.Peers, c.Peer)
			ipPeers.Protos = append(ipPeers.Protos, c.Proto)
			ipPeers.Ports = append(ipPeers.Ports, int32(c.Port))
		case topology.PeerNet, topology.PeerPublic:
			if r, ok := outside(ranges, c); ok {
				merge(others, r)
			}
			if topology.PeerForm(c.Peer) == topology.PeerNet {
				released = append(released, netKey(c.Network, c.Peer))
			}
		}
	}
	if len(ipPeers.Peers) > 0 {
		rows, err := q.UnresolvedPeerIPs(ctx, ipPeers)
		if err != nil {
			return nil, fmt.Errorf("find unresolved peers: %w", err)
		}
		unresolved := map[string]bool{}
		for _, u := range rows {
			unresolved[u.Network+"/"+u.Peer] = true
		}
		targets := map[string]topology.Target{}
		for _, t := range st.Targets {
			targets[t.Address] = t
		}
		for _, c := range st.Conns {
			ep := c.Network + "/" + c.Peer
			if topology.PeerForm(c.Peer) != topology.PeerIP || !unresolved[ep] || c.Client != "" && c.Direction == contract.DirectionInbound {
				continue
			}
			t, target := targets[c.Peer]
			if r, ok := outside(ranges, c); ok && !target {
				merge(others, r)
				released = append(released, netKey(c.Network, c.Peer))
			} else {
				k := "device:" + ep
				others[k] = nodeRow{key: k, typ: "device", parent: "network:" + c.Network, name: c.Peer,
					attrs: map[string]string{"job": t.Job, "instance": t.Instance}, endpoints: []string{ep}}
			}
		}
	}
	// Externals the rules above no longer make are left from before and go
	// at once rather than when they go unseen: a public address or network
	// of its own, which outside now names; a private address of its own,
	// which becomes its device; a domain keyed by its range, which now
	// joins the range or is keyed by the domain alone; and a domain grouped
	// with the provider it was found on, which is now its own organization
	// or behind a proxy.
	exts, err := q.LiveExternals(ctx)
	if err != nil {
		return nil, fmt.Errorf("list externals: %w", err)
	}
	var gone []string
	for _, e := range exts {
		nw, local, _ := strings.Cut(strings.TrimPrefix(e.Key, "external:"), "/")
		domain, ranged := strings.CutPrefix(local, "domains/")
		_, addrErr := netip.ParseAddr(local)
		switch {
		case public(local):
			released = append(released, e.Key)
		case addrErr == nil && e.Owned:
			k := "device:" + nw + "/" + local
			if _, ok := others[k]; !ok {
				others[k] = nodeRow{key: k, typ: "device", parent: "network:" + nw, name: local, endpoints: []string{nw + "/" + local}}
			}
		case ranged && strings.Contains(domain, "/"):
			gone = append(gone, e.Key)
		case ranged && e.Org != "" && e.Org != orgOf(domain) && e.ProxiedBy == "":
			gone = append(gone, e.Key)
		}
	}
	if err := upsertNodes(ctx, q, others, now); err != nil {
		return nil, err
	}
	if len(released) > 0 {
		if err := q.ReleaseExternals(ctx, released); err != nil {
			return nil, fmt.Errorf("release externals: %w", err)
		}
	}
	if len(gone) > 0 {
		if err := q.ArchiveNodes(ctx, db.ArchiveNodesParams{Now: now, Keys: gone}); err != nil {
			return nil, fmt.Errorf("archive old domain externals: %w", err)
		}
	}
	if err := q.ArchiveClaimedExternals(ctx, now); err != nil {
		return nil, fmt.Errorf("archive claimed externals: %w", err)
	}

	return link(ctx, q, st.Conns, ranges, now)
}

// dropSharedEndpoints removes endpoints that more than one node claims in
// this poll, such as a default bridge address on every host: no single
// node owns them, so a connection to one shows as an external peer.
func dropSharedEndpoints(levels ...map[string]nodeRow) {
	claims := map[string]int{}
	for _, rows := range levels {
		for _, r := range rows {
			for _, e := range slices.Compact(slices.Sorted(slices.Values(r.endpoints))) {
				claims[e]++
			}
		}
	}
	for _, rows := range levels {
		for k, r := range rows {
			r.endpoints = slices.DeleteFunc(slices.Clone(r.endpoints), func(e string) bool { return claims[e] > 1 })
			rows[k] = r
		}
	}
}

type edge struct {
	key      string
	from, to uuid.UUID
	proto    string
	port     int32
}

// resolve maps every connection to the edge it belongs to, reading only.
// Outbound series point client to server; an inbound series counts only when
// its client has no exporter (an external or device). keys[i] is links[i]'s
// edge key.
func resolve(ctx context.Context, q *db.Queries, conns []topology.Conn, ranges *ipranges.Ranges) (links []Link, keys []string, edges map[string]edge, err error) {
	edges = map[string]edge{}
	if len(conns) == 0 {
		return nil, nil, edges, nil
	}
	var p db.ResolveConnectionsParams
	for i, c := range conns {
		p.Networks = append(p.Networks, c.Network)
		from := workloadKey(c.Network, c.Workload)
		if c.Direction == contract.DirectionForwarded {
			from = clientsKey(c.Network, c.Client)
		}
		p.WorkloadKeys = append(p.WorkloadKeys, from)
		p.HostKeys = append(p.HostKeys, hostKey(c.Network, c.Host))
		form, rangeKey := topology.PeerForm(c.Peer), ""
		switch r, ok := outside(ranges, c); {
		case c.Client != "" && c.Direction == contract.DirectionInbound:
			form, rangeKey = topology.PeerClients, clientsKey(c.Network, c.Client)
		case ok && form != topology.PeerWorkload:
			rangeKey = r.key
		case form == topology.PeerNet:
			rangeKey = netKey(c.Network, c.Peer)
		}
		p.Peers = append(p.Peers, c.Peer)
		p.Forms = append(p.Forms, form)
		p.RangeKeys = append(p.RangeKeys, rangeKey)
		p.PeerHosts = append(p.PeerHosts, c.PeerHost)
		p.Protos = append(p.Protos, c.Proto)
		p.Ports = append(p.Ports, int32(c.Port))
		p.Ords = append(p.Ords, int32(i))
	}
	rows, err := q.ResolveConnections(ctx, p)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("resolve connections: %w", err)
	}
	for _, r := range rows {
		c := conns[r.Ord]
		if !r.ToID.Valid {
			continue // the peer's workload was filtered on its own host
		}
		otherHost := r.ToHostID
		if r.ToType == "external" || r.ToType == "device" {
			otherHost = r.ToID.UUID // in the host lens an external stands for its own host
		}
		e := edge{proto: c.Proto, port: int32(c.Port)}
		l := Link{Conn: c}
		if c.Direction == contract.DirectionInbound {
			if r.ToType != "external" && r.ToType != "device" {
				continue
			}
			e.from, e.to = r.ToID.UUID, r.WorkloadID
			e.key = edgeKey(r.ToKey, r.WorkloadKey, c.Proto, c.Port)
			l.FromHost, l.ToHost = otherHost, r.HostID
		} else {
			e.from, e.to = r.WorkloadID, r.ToID.UUID
			e.key = edgeKey(r.WorkloadKey, r.ToKey, c.Proto, c.Port)
			l.FromHost, l.ToHost = r.HostID, otherHost // a forwarded link's from host is the router
		}
		if e.from == e.to {
			continue
		}
		edges[e.key] = e
		links = append(links, l)
		keys = append(keys, e.key)
	}
	return links, keys, edges, nil
}

// Resolve maps connection series to the edges that already exist, writing
// nothing, for replay; series without an edge are left out.
func (s *Store) Resolve(ctx context.Context, conns []topology.Conn) ([]Link, error) {
	s.ensureRanges(ctx, conns)
	q := db.New(s.pool)
	links, keys, edges, err := resolve(ctx, q, conns, s.ranges)
	if err != nil || len(edges) == 0 {
		return nil, err
	}
	ids, err := q.EdgeIDsByKey(ctx, slices.Sorted(maps.Keys(edges)))
	if err != nil {
		return nil, fmt.Errorf("read edge ids: %w", err)
	}
	idOf := map[string]uuid.UUID{}
	for _, r := range ids {
		idOf[r.Key] = r.ID
	}
	out := links[:0]
	for i, l := range links {
		if id, ok := idOf[keys[i]]; ok {
			l.EdgeID = id
			out = append(out, l)
		}
	}
	return out, nil
}

// link resolves every connection and writes its edge and edge hosts.
func link(ctx context.Context, q *db.Queries, conns []topology.Conn, ranges *ipranges.Ranges, now time.Time) ([]Link, error) {
	links, linkKeys, edges, err := resolve(ctx, q, conns, ranges)
	if err != nil {
		return nil, err
	}
	if len(edges) == 0 {
		return nil, nil
	}

	up := db.UpsertEdgesParams{Now: now}
	for _, k := range slices.Sorted(maps.Keys(edges)) {
		e := edges[k]
		id, _ := uuid.NewV7()
		up.Ids = append(up.Ids, id)
		up.Keys = append(up.Keys, k)
		up.FromIds = append(up.FromIds, e.from)
		up.ToIds = append(up.ToIds, e.to)
		up.Protos = append(up.Protos, e.proto)
		up.Ports = append(up.Ports, e.port)
	}
	if err := q.UpsertEdges(ctx, up); err != nil {
		return nil, fmt.Errorf("upsert edges: %w", err)
	}
	ids, err := q.EdgeIDsByKey(ctx, up.Keys)
	if err != nil {
		return nil, fmt.Errorf("read edge ids: %w", err)
	}
	idOf := map[string]uuid.UUID{}
	for _, r := range ids {
		idOf[r.Key] = r.ID
	}

	eh := db.UpsertEdgeHostsParams{Now: now}
	vias := map[[3]uuid.UUID]map[string]bool{}
	var order [][3]uuid.UUID
	for i := range links {
		l := &links[i]
		l.EdgeID = idOf[linkKeys[i]]
		sk := [3]uuid.UUID{l.EdgeID, l.FromHost, l.ToHost}
		if vias[sk] == nil {
			vias[sk] = map[string]bool{}
			order = append(order, sk)
		}
		if l.Conn.Via != "" && l.ToHost != uuid.Nil {
			vias[sk][l.Conn.Via] = true
		}
	}
	for _, sk := range order {
		to := ""
		if sk[2] != uuid.Nil {
			to = sk[2].String()
		}
		eh.EdgeIds = append(eh.EdgeIds, sk[0])
		eh.FromHostIds = append(eh.FromHostIds, sk[1])
		eh.ToHostIds = append(eh.ToHostIds, to)
		eh.Interfaces = append(eh.Interfaces, strings.Join(slices.Sorted(maps.Keys(vias[sk])), ","))
	}
	if len(eh.EdgeIds) > 0 {
		if err := q.UpsertEdgeHosts(ctx, eh); err != nil {
			return nil, fmt.Errorf("upsert edge hosts: %w", err)
		}
	}
	return links, nil
}

func (s *Store) cleanup(ctx context.Context, q *db.Queries, now time.Time) error {
	before := now.Add(-s.win.ArchiveAfter)
	if _, err := q.ArchiveUnseenNodes(ctx, db.ArchiveUnseenNodesParams{Now: now, Before: before}); err != nil {
		return fmt.Errorf("archive nodes: %w", err)
	}
	if _, err := q.ArchiveUnseenEdges(ctx, db.ArchiveUnseenEdgesParams{Now: now, Before: before}); err != nil {
		return fmt.Errorf("archive edges: %w", err)
	}
	if _, err := q.DeleteUnseenPlacements(ctx, before); err != nil {
		return fmt.Errorf("delete placements: %w", err)
	}
	if _, err := q.DeleteUnseenEdgeHosts(ctx, before); err != nil {
		return fmt.Errorf("delete edge hosts: %w", err)
	}
	expired := now.Add(-s.win.Retention)
	if _, err := q.DeleteArchivedEdges(ctx, expired); err != nil {
		return fmt.Errorf("delete archived edges: %w", err)
	}
	if _, err := q.DeleteArchivedNodes(ctx, expired); err != nil {
		return fmt.Errorf("delete archived nodes: %w", err)
	}
	return nil
}

// upsertNodes writes one level of nodes, parents before children, and then
// takes their endpoints away from every other node.
func upsertNodes(ctx context.Context, q *db.Queries, rows map[string]nodeRow, now time.Time) error {
	if len(rows) == 0 {
		return nil
	}
	p := db.UpsertNodesParams{Now: now}
	var claimed []string
	for _, k := range slices.Sorted(maps.Keys(rows)) {
		r := rows[k]
		id, _ := uuid.NewV7()
		attrs := map[string]string{}
		for ak, av := range r.attrs {
			if av != "" {
				attrs[ak] = av
			}
		}
		aj, _ := json.Marshal(attrs)
		eps := slices.Compact(slices.Sorted(slices.Values(r.endpoints)))
		ej, _ := json.Marshal(append([]string{}, eps...))
		p.Ids = append(p.Ids, id)
		p.Keys = append(p.Keys, k)
		p.Types = append(p.Types, r.typ)
		p.ParentKeys = append(p.ParentKeys, r.parent)
		p.Names = append(p.Names, r.name)
		p.Attributes = append(p.Attributes, aj)
		p.Endpoints = append(p.Endpoints, ej)
		if len(eps) > 0 {
			claimed = append(claimed, k)
		}
	}
	if err := q.UpsertNodes(ctx, p); err != nil {
		return fmt.Errorf("upsert nodes: %w", err)
	}
	if len(claimed) > 0 {
		if err := q.ReleaseEndpoints(ctx, claimed); err != nil {
			return fmt.Errorf("release endpoints: %w", err)
		}
	}
	return nil
}

// perHost reports whether a workload kind's key is unique only per host, so
// an ungrouped one sits under its host.
func perHost(kind string) bool {
	return kind == contract.KindSystemd || kind == contract.KindProcess || kind == contract.KindContainer
}

// clientsNode is a network's one external for a kind of client coming in
// from outside it (see topology.Conn.Client).
func clientsNode(network, kind string) nodeRow {
	name := kind
	switch kind {
	case "internet":
		name = "Internet clients"
	case "vpn":
		name = "VPN clients"
	}
	return nodeRow{key: clientsKey(network, kind), typ: "external", parent: "network:" + network, name: name,
		attrs: map[string]string{"clients": kind}}
}

func clientsKey(network, kind string) string { return "external:" + network + "/clients/" + slug(kind) }

func hostKey(network, host string) string { return "host:" + network + "/" + host }

func workloadKey(network, key string) string { return "workload:" + network + "/" + key }

func edgeKey(from, to, proto string, port int) string {
	if proto == "unix" {
		return "edge:" + from + "|" + to + "|unix"
	}
	return "edge:" + from + "|" + to + "|" + proto + "/" + strconv.Itoa(port)
}
