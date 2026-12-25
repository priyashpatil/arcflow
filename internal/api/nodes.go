package api

import (
	"cmp"
	"context"
	"encoding/json"
	"net/http"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/priyashpatil/arcflow/internal/auth"
	"github.com/priyashpatil/arcflow/internal/db"
	"github.com/priyashpatil/arcflow/internal/live"
	"github.com/priyashpatil/arcflow/internal/poll"
	"github.com/priyashpatil/arcflow/internal/view"
	"github.com/priyashpatil/arcflow/pkg/contract"
)

// NodeRow is a discovered node as stored.
type NodeRow struct {
	ID          uuid.UUID         `json:"id"`
	Key         string            `json:"key"`
	Type        string            `json:"type" enum:"network,group,host,workload,device,external"`
	ParentID    *uuid.UUID        `json:"parent_id"`
	Name        string            `json:"name"`
	Attributes  map[string]string `json:"attributes"`
	Endpoints   []string          `json:"endpoints"`
	FirstSeenAt time.Time         `json:"first_seen_at"`
	LastSeenAt  time.Time         `json:"last_seen_at" doc:"When discovery last saw it, advanced at most every 5 minutes"`
	ArchivedAt  *time.Time        `json:"archived_at"`
}

func nodeRow(n db.Node) NodeRow {
	r := NodeRow{ID: n.ID, Key: n.Key, Type: n.Type, Name: n.Name, Endpoints: n.Endpoints,
		FirstSeenAt: n.FirstSeenAt, LastSeenAt: n.LastSeenAt, ArchivedAt: n.ArchivedAt, Attributes: map[string]string{}}
	if n.ParentID.Valid {
		r.ParentID = &n.ParentID.UUID
	}
	_ = json.Unmarshal(n.Attributes, &r.Attributes)
	return r
}

// NodeRef names another node.
type NodeRef struct {
	NodeID uuid.UUID `json:"node_id"`
	Key    string    `json:"key"`
	Name   string    `json:"name"`
	Host   string    `json:"host,omitempty" doc:"The host a workload runs on, when it runs on one"`
	// StandIn lets a link to a host without a card list under the card
	// that runs on it.
	StandIn *uuid.UUID `json:"stand_in,omitempty" doc:"In the architecture lens, a workload whose card stands for this host"`
}

// EdgeRow is a discovered edge with its live traffic.
type EdgeRow struct {
	ID          uuid.UUID  `json:"id"`
	Key         string     `json:"key"`
	FromNodeID  uuid.UUID  `json:"from_node_id"`
	ToNodeID    uuid.UUID  `json:"to_node_id"`
	Proto       string     `json:"proto" enum:"tcp,udp,unix"`
	Port        *int32     `json:"port"`
	FirstSeenAt time.Time  `json:"first_seen_at"`
	LastSeenAt  time.Time  `json:"last_seen_at" doc:"When discovery last saw it, advanced at most every 5 minutes"`
	ArchivedAt  *time.Time `json:"archived_at"`
	RateBps     float64    `json:"rate_bps"`
	Connections int        `json:"connections"`
}

func edgeRow(e db.Edge, h live.Snapshot) EdgeRow {
	r := EdgeRow{ID: e.ID, Key: e.Key, FromNodeID: e.FromNodeID, ToNodeID: e.ToNodeID, Proto: e.Proto, Port: e.Port,
		FirstSeenAt: e.FirstSeenAt, LastSeenAt: e.LastSeenAt, ArchivedAt: e.ArchivedAt}
	for p, tr := range h.Pairs {
		if p.Edge == e.ID {
			r.RateBps += tr.RateBps
			r.Connections += tr.Connections
		}
	}
	return r
}

// NodeOverrides are the presentation fields a user may lay over a node.
type NodeOverrides struct {
	DisplayName     *string `json:"display_name,omitempty" nullable:"true" minLength:"1" maxLength:"200"`
	Icon            *string `json:"icon,omitempty" nullable:"true" maxLength:"2048" pattern:"^([a-z0-9][a-z0-9-]*|https://\\S+)$" doc:"A dashboard-icons name or an https URL"`
	LayoutDirection *string `json:"layout_direction,omitempty" nullable:"true" enum:"right,down,left,up" doc:"Network and group nodes only"`
	Role            *string `json:"role,omitempty" nullable:"true" enum:"entry,edge,apps,data,external" doc:"The column the node's card sits in on the architecture lens"`
}

// EdgeOverrides are the presentation fields a user may lay over an edge.
type EdgeOverrides struct {
	DisplayName *string `json:"display_name,omitempty" nullable:"true" minLength:"1" maxLength:"200"`
}

// SparkPoint is one sparkline value.
type SparkPoint struct {
	T time.Time `json:"t"`
	V float64   `json:"v"`
}

// Sparkline is traffic over the requested range.
type Sparkline struct {
	StepSeconds int          `json:"step_seconds"`
	RateBps     []SparkPoint `json:"rate_bps"`
}

// NodeDetail is a node with everything known about it.
type NodeDetail struct {
	NodeRow
	Overrides NodeOverrides `json:"overrides"`
	Status    string        `json:"status" enum:"healthy,degraded,down,stale"`
	Alerts    []live.Alert  `json:"alerts"`
	Hosts     []NodeRef     `json:"hosts" doc:"Hosts a workload runs on"`
	Workloads []NodeRef     `json:"workloads" doc:"Workloads placed on a host"`
	Edges     []EdgeLink    `json:"edges" doc:"The node's own links, with both ends named"`
	Path      []uuid.UUID   `json:"path" doc:"Stored nodes from its network down to it in the lens, for opening the way to it"`
	Sparkline Sparkline     `json:"sparkline"`
}

// HostPair is one pair of hosts an edge is carried between.
type HostPair struct {
	EdgeID      uuid.UUID `json:"edge_id" doc:"The link it carries"`
	FromHost    NodeRef   `json:"from_host"`
	ToHost      *NodeRef  `json:"to_host"`
	Via         []string  `json:"via" doc:"Interfaces of the destination host's addresses reached, such as wg0"`
	RateBps     float64   `json:"rate_bps"`
	Connections int       `json:"connections"`
}

// EdgeLink is one stored edge of an edge detail, with its own traffic.
type EdgeLink struct {
	EdgeRow
	From    NodeRef  `json:"from"`
	To      NodeRef  `json:"to"`
	Status  string   `json:"status" enum:"healthy,stale"`
	Through []string `json:"through,omitempty" doc:"Hosts that forward clients' traffic on it, on a node's own links"`
}

// EdgeDetail is an edge with everything known about it. The embedded row,
// overrides, from, to, and status are the requested edge's; links, the
// totals, host pairs, and sparkline cover it and every edge in `with`.
type EdgeDetail struct {
	EdgeRow
	Overrides        EdgeOverrides `json:"overrides"`
	From             NodeRef       `json:"from"`
	To               NodeRef       `json:"to"`
	Status           string        `json:"status" enum:"healthy,stale"`
	Links            []EdgeLink    `json:"links" doc:"The requested edge first, then each edge in with that exists"`
	TotalRateBps     float64       `json:"total_rate_bps"`
	TotalConnections int           `json:"total_connections"`
	HostPairs        []HostPair    `json:"host_pairs"`
	Sparkline        Sparkline     `json:"sparkline"`
}

type nodesInput struct {
	PageQuery
	Type           string    `query:"type" enum:"network,group,host,workload,device,external"`
	Parent         string    `query:"parent" format:"uuid"`
	Match          string    `query:"match" maxLength:"200" doc:"Substring of the name or key"`
	Key            string    `query:"key" maxLength:"2048"`
	FirstSeenAfter time.Time `query:"first_seen_after" doc:"New nodes, oldest first; combines only with type"`
	Archived       bool      `query:"archived"`
}

// SparkQuery picks a detail sparkline's range and end.
type SparkQuery struct {
	Range string    `query:"range" default:"1h" doc:"Sparkline range, a duration such as 1h or 30m, at most 7 days"`
	To    time.Time `query:"to" doc:"Sparkline end, for a replayed moment; omitted means now"`
}

type detailInput struct {
	ID string `path:"id" format:"uuid"`
	SparkQuery
	Lens string   `query:"lens" enum:"service,host,architecture" default:"service" doc:"The lens to give the path in"`
	With []string `query:"with" maxItems:"100" doc:"More stored nodes of the same map card, such as an architecture card's members; their hosts, workloads, links and alerts are merged in; unknown ones are ignored"`
}

type edgeDetailInput struct {
	ID string `path:"id" format:"uuid"`
	SparkQuery
	With []string `query:"with" maxItems:"100" doc:"More stored edges of the same map link, such as its edge_ids; unknown ones are ignored"`
}

type nodeOverridesInput struct {
	ID      string `path:"id" format:"uuid"`
	RawBody []byte
	Body    NodeOverrides `contentType:"application/merge-patch+json"`
}

type edgeOverridesInput struct {
	ID      string `path:"id" format:"uuid"`
	RawBody []byte
	Body    EdgeOverrides `contentType:"application/merge-patch+json"`
}

type nodeCursor struct {
	Key string    `json:"k,omitempty"`
	At  time.Time `json:"t,omitzero"`
	ID  uuid.UUID `json:"i,omitzero"`
}

func notFound(err error, what string) error {
	if poll.IsNotFound(err) {
		return huma.Error404NotFound("no such " + what)
	}
	return internal(err)
}

func (s *Server) registerNodes() {
	huma.Register(s.api, op(http.MethodGet, "/nodes", "listNodes", auth.Viewer, "List nodes", 400),
		func(ctx context.Context, in *nodesInput) (*struct{ Body Page[NodeRow] }, error) {
			var c nodeCursor
			if err := decodeCursor(in.Cursor, &c); err != nil {
				return nil, err
			}
			lim := in.limit()
			var rows []db.Node
			var err error
			if !in.FirstSeenAfter.IsZero() {
				if in.Parent != "" || in.Match != "" || in.Key != "" || in.Archived {
					return nil, huma.Error400BadRequest("first_seen_after combines only with type")
				}
				rows, err = s.q.ListNewNodes(ctx, db.ListNewNodesParams{FirstSeenAfter: in.FirstSeenAfter,
					AfterAt: c.At, AfterID: c.ID, Type: in.Type, Lim: lim + 1})
			} else {
				p := db.ListNodesParams{AfterKey: c.Key, Type: in.Type, Match: in.Match, Key: in.Key, Archived: in.Archived, Lim: lim + 1}
				if in.Parent != "" {
					id, _ := uuid.Parse(in.Parent)
					p.ParentID = uuid.NullUUID{UUID: id, Valid: true}
				}
				rows, err = s.q.ListNodes(ctx, p)
			}
			if err != nil {
				return nil, internal(err)
			}
			out := &struct{ Body Page[NodeRow] }{Body: Page[NodeRow]{Items: []NodeRow{}}}
			if len(rows) > int(lim) {
				rows = rows[:lim]
				last := rows[len(rows)-1]
				if in.FirstSeenAfter.IsZero() {
					out.Body.NextCursor = encodeCursor(nodeCursor{Key: last.Key})
				} else {
					out.Body.NextCursor = encodeCursor(nodeCursor{At: last.FirstSeenAt, ID: last.ID})
				}
			}
			for _, n := range rows {
				out.Body.Items = append(out.Body.Items, nodeRow(n))
			}
			return out, nil
		})

	huma.Register(s.api, op(http.MethodGet, "/nodes/{id}", "getNode", auth.Viewer, "Node detail", 400, 404, 502),
		func(ctx context.Context, in *detailInput) (*struct{ Body NodeDetail }, error) {
			rng, err := parseRange(in.Range)
			if err != nil {
				return nil, err
			}
			id, err := parseID(in.ID)
			if err != nil {
				return nil, err
			}
			n, err := s.q.GetNode(ctx, id)
			if err != nil {
				return nil, notFound(err, "node")
			}
			st, _ := s.polls.Hub.Current()
			d := NodeDetail{NodeRow: nodeRow(n), Status: "healthy", Alerts: []live.Alert{}, Hosts: []NodeRef{}, Workloads: []NodeRef{}, Edges: []EdgeLink{}}
			var lv live.Snapshot
			if st.Health != nil {
				lv = st.Health.Live
				if st.Graph != nil {
					d.Status = view.Status(st.Graph, st.Health, in.Lens, id)
				}
				d.Alerts = append(d.Alerts, st.Health.Alerts[id]...)
			}
			if o, err := s.q.GetOverride(ctx, db.GetOverrideParams{TargetType: "node", TargetKey: n.Key}); err == nil {
				_ = json.Unmarshal(o.Fields, &d.Overrides)
			}
			// The node and the others of its card, in that order; each one's
			// hosts, workloads and links are listed once.
			nodes, seen := []db.Node{n}, map[uuid.UUID]bool{id: true}
			for _, w := range in.With {
				wid, err := uuid.Parse(w)
				if err != nil || seen[wid] {
					continue
				}
				seen[wid] = true
				if wn, err := s.q.GetNode(ctx, wid); err == nil {
					nodes = append(nodes, wn)
				} else if !poll.IsNotFound(err) {
					return nil, internal(err)
				}
			}
			refs := map[uuid.UUID]NodeRef{}
			ref := func(id uuid.UUID) NodeRef {
				if r, ok := refs[id]; ok {
					return r
				}
				r, _ := s.ref(ctx, id)
				refs[id] = r
				return r
			}
			if n.Type == "workload" {
				d.Name = view.CleanName(n.Name, d.Attributes["image"])
			}
			listed := map[uuid.UUID]bool{}
			list := func(to *[]NodeRef, id uuid.UUID) {
				if r := ref(id); r.Key != "" && !listed[id] {
					listed[id] = true
					*to = append(*to, r)
				}
			}
			var sel []string
			edgeSeen := map[uuid.UUID]bool{}
			for _, n := range nodes {
				// A group's card lists the services it holds.
				if n.ID != id && d.Type == "group" && n.Type == "workload" {
					list(&d.Workloads, n.ID)
				}
				if n.ID != id {
					if st.Health != nil {
						d.Alerts = append(d.Alerts, st.Health.Alerts[n.ID]...)
						if st.Graph != nil {
							d.Status = view.Worst(d.Status, view.Status(st.Graph, st.Health, in.Lens, n.ID))
						}
					}
				}
				placements, err := s.q.PlacementsOfNode(ctx, n.ID)
				if err != nil {
					return nil, internal(err)
				}
				for _, p := range placements {
					if p.HostID == n.ID {
						list(&d.Workloads, p.WorkloadID)
					} else {
						list(&d.Hosts, p.HostID)
					}
				}
				// A workload without a group runs on the host it sits under.
				if n.Type == "workload" && n.ParentID.Valid {
					if h, err := s.q.GetNode(ctx, n.ParentID.UUID); err == nil && h.Type == "host" {
						list(&d.Hosts, h.ID)
					}
				}
				own, err := s.q.EdgesOfNode(ctx, n.ID)
				if err != nil {
					return nil, internal(err)
				}
				for _, e := range own {
					// Links the map left out, such as those of a container a deploy
					// replaced, stay out of the panel too.
					if edgeSeen[e.ID] || st.Graph != nil && (st.Graph.EdgeByID[e.ID] == nil || in.Lens == view.LensArchitecture && noiseEnd(st.Graph, e)) {
						continue
					}
					edgeSeen[e.ID] = true
					l := EdgeLink{EdgeRow: edgeRow(e, lv), From: ref(e.FromNodeID), To: ref(e.ToNodeID), Status: "healthy"}
					if in.Lens == view.LensArchitecture && st.Graph != nil {
						port := 0
						if e.Port != nil {
							port = int(*e.Port)
						}
						if w := view.StandIn(st.Graph, e.ToNodeID, e.FromNodeID, port); w != nil {
							l.To.StandIn = &w.ID
						}
						if w := view.StandIn(st.Graph, e.FromNodeID, uuid.Nil, 0); w != nil {
							l.From.StandIn = &w.ID
						}
					}
					if st.Health != nil && (st.Health.Own[e.FromNodeID] == "stale" || st.Health.Own[e.ToNodeID] == "stale") {
						l.Status = "stale"
					}
					// An outside end's pair starts at that end, unless a gateway
					// forwards it.
					if strings.HasPrefix(l.From.Key, "external:") {
						pairs, err := s.q.EdgeHostsOfEdge(ctx, e.ID)
						if err != nil {
							return nil, internal(err)
						}
						for _, p := range pairs {
							if name := ref(p.FromHostID).Name; p.FromHostID != e.FromNodeID && time.Since(p.LastSeenAt) < 10*time.Minute && !slices.Contains(l.Through, name) {
								l.Through = append(l.Through, name)
							}
						}
						slices.Sort(l.Through)
					}
					d.Edges = append(d.Edges, l)
				}
				sel = append(sel, nodeSelectors(nodeRow(n), own, s)...)
			}
			// In the architecture lens a card carries its hosts' alerts.
			if in.Lens == view.LensArchitecture && st.Health != nil {
				for _, h := range d.Hosts {
					d.Alerts = append(d.Alerts, st.Health.Alerts[h.NodeID]...)
					if st.Graph != nil {
						d.Status = view.Worst(d.Status, st.Health.Own[h.NodeID])
					}
				}
			}
			ids := map[string]bool{}
			d.Alerts = slices.DeleteFunc(d.Alerts, func(a live.Alert) bool {
				dup := ids[a.ID]
				ids[a.ID] = true
				return dup
			})
			if st.Graph != nil {
				d.Path = view.Path(st.Graph, in.Lens, id)
			}
			if d.Path == nil {
				d.Path = []uuid.UUID{}
			}
			slices.Sort(sel)
			sel = slices.Compact(sel)
			d.Sparkline = s.sparkline(ctx, sel[:min(len(sel), maxSparkSeries)], rng, in.To)
			return &struct{ Body NodeDetail }{d}, nil
		})

	huma.Register(s.api, op(http.MethodGet, "/edges/{id}", "getEdge", auth.Viewer, "Edge detail", 400, 404, 502),
		func(ctx context.Context, in *edgeDetailInput) (*struct{ Body EdgeDetail }, error) {
			rng, err := parseRange(in.Range)
			if err != nil {
				return nil, err
			}
			id, err := parseID(in.ID)
			if err != nil {
				return nil, err
			}
			e, err := s.q.GetEdge(ctx, id)
			if err != nil {
				return nil, notFound(err, "edge")
			}
			edges, seen := []db.Edge{e}, map[uuid.UUID]bool{id: true}
			for _, w := range in.With {
				wid, err := uuid.Parse(w)
				if err != nil || seen[wid] {
					continue
				}
				seen[wid] = true
				if we, err := s.q.GetEdge(ctx, wid); err == nil {
					edges = append(edges, we)
				} else if !poll.IsNotFound(err) {
					return nil, internal(err)
				}
			}
			st, _ := s.polls.Hub.Current()
			var lv live.Snapshot
			if st.Health != nil {
				lv = st.Health.Live
			}
			d := EdgeDetail{Links: []EdgeLink{}, HostPairs: []HostPair{}}
			var sel []string
			for _, e := range edges {
				l := EdgeLink{EdgeRow: edgeRow(e, lv), Status: "healthy"}
				if st.Health != nil && (st.Health.Own[e.FromNodeID] == "stale" || st.Health.Own[e.ToNodeID] == "stale") {
					l.Status = "stale"
				}
				l.From, _ = s.ref(ctx, e.FromNodeID)
				l.To, _ = s.ref(ctx, e.ToNodeID)
				d.Links = append(d.Links, l)
				d.TotalRateBps += l.RateBps
				d.TotalConnections += l.Connections

				pairs, err := s.q.EdgeHostsOfEdge(ctx, e.ID)
				if err != nil {
					return nil, internal(err)
				}
				for _, p := range pairs {
					hp := HostPair{EdgeID: e.ID, Via: append([]string{}, p.Interfaces...)}
					hp.FromHost, _ = s.ref(ctx, p.FromHostID)
					to := uuid.Nil
					if p.ToHostID.Valid {
						to = p.ToHostID.UUID
						if ref, ok := s.ref(ctx, to); ok {
							hp.ToHost = &ref
						}
					}
					tr := lv.Pairs[live.Pair{Edge: e.ID, FromHost: p.FromHostID, ToHost: to}]
					hp.RateBps, hp.Connections = tr.RateBps, tr.Connections
					d.HostPairs = append(d.HostPairs, hp)
				}
				for _, l := range s.polls.LinksOf(e.ID) {
					c := l.Conn
					if c.Proto == "unix" || len(sel) == maxSparkSeries {
						continue
					}
					sel = append(sel, labels(contract.LabelNetwork, c.Network, contract.LabelHost, c.Host,
						contract.LabelWorkload, c.Workload, contract.LabelProto, c.Proto, contract.LabelDirection, c.Direction,
						contract.LabelPeer, c.Peer, contract.LabelPeerDomain, c.PeerDomain, contract.LabelPort, strconv.Itoa(c.Port)))
				}
			}
			first := d.Links[0]
			d.EdgeRow, d.From, d.To, d.Status = first.EdgeRow, first.From, first.To, first.Status
			if o, err := s.q.GetOverride(ctx, db.GetOverrideParams{TargetType: "edge", TargetKey: e.Key}); err == nil {
				_ = json.Unmarshal(o.Fields, &d.Overrides)
			}
			d.Sparkline = s.sparkline(ctx, sel, rng, in.To)
			return &struct{ Body EdgeDetail }{d}, nil
		})

	huma.Register(s.api, op(http.MethodPatch, "/nodes/{id}/overrides", "patchNodeOverrides", auth.Editor,
		"Change a node's presentation fields (JSON Merge Patch)", 404, 422),
		func(ctx context.Context, in *nodeOverridesInput) (*struct{ Body NodeOverrides }, error) {
			id, err := parseID(in.ID)
			if err != nil {
				return nil, err
			}
			n, err := s.q.GetNode(ctx, id)
			if err != nil {
				return nil, notFound(err, "node")
			}
			if in.Body.LayoutDirection != nil && n.Type != "network" && n.Type != "group" {
				return nil, huma.Error422UnprocessableEntity("layout_direction applies to network and group nodes only")
			}
			if ic := in.Body.Icon; ic != nil && strings.HasPrefix(*ic, "https://") &&
				!slices.Contains(s.cfg.IconOrigins, "https:") && !slices.Contains(s.cfg.IconOrigins, origin(*ic)) {
				return nil, huma.Error422UnprocessableEntity("icon URLs must start with one of " + strings.Join(s.cfg.IconOrigins, ", ") +
					"; ARCFLOW_ICON_ORIGINS sets them")
			}
			out := &struct{ Body NodeOverrides }{}
			return out, s.mergeOverride(ctx, "node", n.Key, n.ID.String(), in.RawBody, &out.Body)
		})

	huma.Register(s.api, op(http.MethodPatch, "/edges/{id}/overrides", "patchEdgeOverrides", auth.Editor,
		"Change an edge's presentation fields (JSON Merge Patch)", 404, 422),
		func(ctx context.Context, in *edgeOverridesInput) (*struct{ Body EdgeOverrides }, error) {
			id, err := parseID(in.ID)
			if err != nil {
				return nil, err
			}
			e, err := s.q.GetEdge(ctx, id)
			if err != nil {
				return nil, notFound(err, "edge")
			}
			out := &struct{ Body EdgeOverrides }{}
			return out, s.mergeOverride(ctx, "edge", e.Key, e.ID.String(), in.RawBody, &out.Body)
		})
}

// mergeOverride applies a validated merge patch, audits it, and republishes
// the map.
func (s *Server) mergeOverride(ctx context.Context, targetType, key, id string, patch []byte, out any) error {
	// Validation matched keys case-insensitively; the stored patch must use
	// the exact field names, or it would hold keys nothing reads.
	var keys map[string]json.RawMessage
	_ = json.Unmarshal(patch, &keys)
	t, names := reflect.TypeOf(out).Elem(), map[string]bool{}
	for i := range t.NumField() {
		name, _, _ := strings.Cut(t.Field(i).Tag.Get("json"), ",")
		names[name] = true
	}
	for k := range keys {
		if !names[k] {
			return huma.Error422UnprocessableEntity("unknown field " + strconv.Quote(k))
		}
	}
	var fields json.RawMessage
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		q := db.New(tx)
		var err error
		fields, err = q.MergeOverride(ctx, db.MergeOverrideParams{TargetType: targetType, TargetKey: key,
			Patch: patch, UpdatedBy: principal(ctx).Subject})
		if err != nil {
			return err
		}
		return s.audit(ctx, q, targetType+".override", targetType, id, map[string]any{"key": key, "patch": json.RawMessage(patch)})
	})
	if err != nil {
		return internal(err)
	}
	if err := s.polls.Reload(ctx); err != nil {
		s.log.Error("reload after override", "err", err)
	}
	_ = json.Unmarshal(fields, out)
	return nil
}

// ref names a stored node as the map does, with the host a workload runs on.
func (s *Server) ref(ctx context.Context, id uuid.UUID) (NodeRef, bool) {
	n, err := s.q.GetNode(ctx, id)
	if err != nil {
		return NodeRef{NodeID: id}, false
	}
	r := NodeRef{NodeID: n.ID, Key: n.Key, Name: n.Name}
	if st, _ := s.polls.Hub.Current(); st.Graph != nil {
		r.Name = cmp.Or(view.Name(st.Graph, id), r.Name)
	}
	if n.Type != "workload" {
		return r, true
	}
	if n.ParentID.Valid {
		if h, err := s.q.GetNode(ctx, n.ParentID.UUID); err == nil && h.Type == "host" {
			r.Host = h.Name
			return r, true
		}
	}
	// A grouped workload names its host when it runs on just one.
	if ps, err := s.q.PlacementsOfNode(ctx, id); err == nil && len(ps) == 1 && ps[0].WorkloadID == id {
		if h, err := s.q.GetNode(ctx, ps[0].HostID); err == nil {
			r.Host = h.Name
		}
	}
	return r, true
}

// noiseEnd says an edge reaches an OS unit or tool, which the architecture
// lens leaves out.
func noiseEnd(g *view.Graph, e db.Edge) bool {
	for _, id := range []uuid.UUID{e.FromNodeID, e.ToNodeID} {
		if n := g.Nodes[id]; n != nil && view.Noise(n) {
			return true
		}
	}
	return false
}

func parseRange(s string) (time.Duration, error) {
	if s == "" {
		return time.Hour, nil
	}
	d, err := time.ParseDuration(s)
	if err != nil || d < time.Minute || d > 7*24*time.Hour {
		return 0, huma.Error400BadRequest("range must be a duration between 1m and 168h")
	}
	return d, nil
}

// labels renders a PromQL label matcher list from name, value pairs.
func labels(kv ...string) string {
	var parts []string
	for i := 0; i+1 < len(kv); i += 2 {
		parts = append(parts, kv[i]+"="+strconv.Quote(kv[i+1]))
	}
	return strings.Join(parts, ",")
}

// nodeSelectors picks the exporter series a node's traffic shows in; those
// of an external that stands for many peers, such as a domain, a provider,
// or the Internet, are the peers its edges carry.
func nodeSelectors(n NodeRow, edges []db.Edge, s *Server) []string {
	typ, rest, _ := strings.Cut(n.Key, ":")
	network, local, _ := strings.Cut(rest, "/")
	switch typ {
	case "network":
		return []string{labels(contract.LabelNetwork, network)}
	case "host":
		return []string{labels(contract.LabelNetwork, network, contract.LabelHost, local)}
	case "workload":
		return []string{labels(contract.LabelNetwork, network, contract.LabelWorkload, local)}
	case "device", "external":
		if n.Attributes["clients"] != "" {
			// A peer such as public also names outbound series, so a kind of
			// client is the very series its links carry.
			var sel []string
			for _, e := range edges {
				for _, l := range s.polls.LinksOf(e.ID) {
					c := l.Conn
					sel = append(sel, labels(contract.LabelNetwork, network, contract.LabelHost, c.Host, contract.LabelWorkload, c.Workload,
						contract.LabelDirection, c.Direction, contract.LabelPeer, c.Peer, contract.LabelPort, strconv.Itoa(c.Port)))
				}
			}
			slices.Sort(sel)
			sel = slices.Compact(sel)
			return sel[:min(len(sel), maxSparkSeries)]
		}
		if n.Attributes["org"] == "" {
			return []string{labels(contract.LabelNetwork, network, contract.LabelPeer, local)}
		}
		var sel []string
		for _, e := range edges {
			for _, l := range s.polls.LinksOf(e.ID) {
				sel = append(sel, labels(contract.LabelNetwork, network, contract.LabelPeer, l.Conn.Peer, contract.LabelPeerDomain, l.Conn.PeerDomain))
			}
		}
		slices.Sort(sel)
		sel = slices.Compact(sel)
		return sel[:min(len(sel), maxSparkSeries)]
	case "group":
		st, _ := s.polls.Hub.Current()
		if st.Graph == nil || st.Graph.ByKey[n.Key] == nil {
			return nil
		}
		var keys []string
		for _, c := range st.Graph.Children[st.Graph.ByKey[n.Key].ID] {
			if w := c.Attrs["workload"]; w != "" && len(keys) < 50 {
				keys = append(keys, regexp.QuoteMeta(w))
			}
		}
		if len(keys) == 0 {
			return nil
		}
		return []string{labels(contract.LabelNetwork, network) + "," + contract.LabelWorkload + "=~" + strconv.Quote(strings.Join(keys, "|"))}
	}
	return nil
}

// maxSparkSeries caps the connection series one edge sparkline selects.
const maxSparkSeries = 100

// sparkline sums the byte rate of the selected series over rng up to end,
// or now when end is zero, taking the larger value where several
// datasources report the same point. It is best effort: a datasource that
// fails leaves its points out, and with every query slot taken it is empty.
func (s *Server) sparkline(ctx context.Context, selectors []string, rng time.Duration, end time.Time) Sparkline {
	step := max(rng/60, 15*time.Second).Truncate(time.Second)
	out := Sparkline{StepSeconds: int(step.Seconds()), RateBps: []SparkPoint{}}
	if len(selectors) == 0 {
		return out
	}
	release, err := s.querySlot()
	if err != nil {
		return out
	}
	defer release()
	if end.IsZero() || end.After(time.Now()) {
		end = time.Now()
	}
	end = end.Truncate(step)
	byT := map[time.Time]float64{}
	for _, c := range s.polls.Clients() {
		parts := make([]string, len(selectors))
		for i, sel := range selectors {
			if ds := c.Selector(); ds != "" {
				sel += "," + ds
			}
			parts[i] = "rate(" + contract.ConnectionBytes + "{" + sel + "}[2m])"
		}
		// As the live rate: duplicates from paired scrapers once, flows summed.
		expr := "sum(max by (" + live.ConnLabels + ", flow) (" + strings.Join(parts, " or ") + "))"
		series, err := c.QueryRange(ctx, expr, end.Add(-rng), end, step)
		if err != nil {
			s.log.Warn("sparkline query", "err", err)
			continue
		}
		for _, se := range series {
			for _, p := range se.Points {
				byT[p.T] = max(byT[p.T], p.V)
			}
		}
	}
	for t, v := range byT {
		out.RateBps = append(out.RateBps, SparkPoint{T: t, V: v})
	}
	slices.SortFunc(out.RateBps, func(a, b SparkPoint) int { return a.T.Compare(b.T) })
	return out
}
