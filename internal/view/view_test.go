package view

import (
	"context"
	"maps"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/priyashpatil/arcflow/internal/db"
	"github.com/priyashpatil/arcflow/internal/live"
	"github.com/priyashpatil/arcflow/internal/topology"
	"github.com/priyashpatil/arcflow/internal/topology/store"
)

func setup(t *testing.T) (*Graph, []store.Link) {
	t.Helper()
	pool := testPool(t)
	links, err := store.New(pool, store.Windows{ArchiveAfter: 24 * time.Hour, Retention: 24 * time.Hour}, nil).Apply(context.Background(), structure(), time.Now())
	if err != nil {
		t.Fatal(err)
	}
	return load(t, pool), links
}

func load(t *testing.T, pool *pgxpool.Pool) *Graph {
	t.Helper()
	g, err := Load(context.Background(), db.New(pool), time.Now().Add(time.Second), 24*time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	return g
}

func testPool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	url := os.Getenv("ARCFLOW_TEST_DATABASE_URL")
	if url == "" {
		t.Skip("ARCFLOW_TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	pool, err := pgxpool.New(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	if _, err := pool.Exec(ctx, `DROP SCHEMA public CASCADE; CREATE SCHEMA public`); err != nil {
		t.Fatal(err)
	}
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	return pool
}

func structure() topology.Structure {
	return topology.Structure{
		Hosts: []topology.Host{
			{Network: "lab", Name: "web-1", Instance: "10.0.0.11:9810", Addrs: []string{"10.0.0.11"}, Attrs: map[string]string{"instance": "10.0.0.11:9810"}},
			{Network: "lab", Name: "db-1", Instance: "10.0.0.31:9810", Addrs: []string{"10.0.0.31"}, Attrs: map[string]string{"instance": "10.0.0.31:9810"}},
		},
		Workloads: []topology.Workload{
			{Network: "lab", Host: "web-1", Key: "compose/shop/web", Kind: "compose", Group: "shop", Name: "web", Image: "nginx:1.27"},
			{Network: "lab", Host: "db-1", Key: "compose/shop/db", Kind: "compose", Group: "shop", Name: "db", Image: "postgres:17",
				Endpoints: []string{"lab/10.0.0.31/tcp/5432"}},
			{Network: "lab", Host: "db-1", Key: "systemd/db-1/backup.service", Kind: "systemd", Name: "backup.service"},
		},
		Conns: []topology.Conn{
			{Network: "lab", Host: "web-1", Workload: "compose/shop/web", Proto: "tcp", Direction: "outbound", Peer: "10.0.0.31", Port: 5432},
			{Network: "lab", Host: "db-1", Workload: "systemd/db-1/backup.service", Proto: "tcp", Direction: "outbound", Peer: "compose/shop/db", PeerHost: "db-1", Port: 5432},
			{Network: "lab", Host: "web-1", Workload: "compose/shop/web", Proto: "tcp", Direction: "outbound", Peer: "public", Port: 443},
			topology.UnixConn(map[string]string{"network": "lab", "host": "db-1", "workload": "systemd/db-1/backup.service", "peer": "compose/shop/db"}),
		},
	}
}

func snapshot(g *Graph, links []store.Link) live.Snapshot {
	s := live.Snapshot{Pairs: map[live.Pair]live.Traffic{}, Hosts: map[string]bool{"host:lab/web-1": true},
		Instances: map[string]bool{"10.0.0.11:9810": true, "10.0.0.31:9810": false},
		Alerts: []live.Alert{
			{Name: "HighLatency", Severity: "warning", Labels: map[string]string{"alertname": "HighLatency", "workload": "compose/shop/web"}},
			{Name: "Orphan", Severity: "critical", Labels: map[string]string{"alertname": "Orphan", "network": "lab"}},
		}}
	for _, l := range links {
		s.Pairs[live.Pair{Edge: l.EdgeID, FromHost: l.FromHost, ToHost: l.ToHost}] = live.Traffic{RateBps: 1000, Connections: 2}
	}
	return s
}

func find(t *testing.T, top *Topology, key string) Node {
	t.Helper()
	for _, n := range top.Nodes {
		if n.Key == key {
			return n
		}
	}
	t.Fatalf("no node %s in %s", key, top.Text())
	return Node{}
}

func TestBuildServiceLens(t *testing.T) {
	g, links := setup(t)
	h := Evaluate(g, snapshot(g, links), 0)
	top, err := Build(g, h, Request{Lens: LensService, Depth: 3, DefaultDirection: "right", IconBase: "https://cdn/svg"})
	if err != nil {
		t.Fatal(err)
	}
	if top.Depth.Used != 3 {
		t.Errorf("depth used %d, want 3", top.Depth.Used)
	}
	web, db1, shop := find(t, top, "workload:lab/compose/shop/web"), find(t, top, "host:lab/db-1"), find(t, top, "group:lab/shop")
	if web.Status != StatusDegraded || db1.Status != StatusStale || shop.Status != StatusDegraded {
		t.Errorf("statuses web=%s db-1=%s shop=%s", web.Status, db1.Status, shop.Status)
	}
	// A node's panel shows the status its card does.
	for _, n := range []Node{web, db1, shop, find(t, top, "network:lab")} {
		if got := Status(g, h, LensService, n.NodeID); got != n.Status {
			t.Errorf("%s: Status %s, card %s", n.Key, got, n.Status)
		}
	}
	if web.IconURL == nil || *web.IconURL != "https://cdn/svg/nginx.svg" {
		t.Errorf("icon %v", web.IconURL)
	}
	// A name dashboard-icons lacks gets no icon, so it is never requested.
	if b := find(t, top, "workload:lab/systemd/db-1/backup.service"); b.IconURL != nil {
		t.Errorf("unlisted icon %v", *b.IconURL)
	}
	// Every firing alert is listed, most severe first; a placed one names
	// its node and the way to it, and rolls up onto the collapsed nodes
	// above it.
	if len(top.Alerts) != 2 || top.Alerts[0].Name != "Orphan" || top.Alerts[0].NodeID != nil ||
		top.Alerts[1].NodeID == nil || *top.Alerts[1].NodeID != web.NodeID || top.Alerts[1].NodeName != web.Name {
		t.Fatalf("alerts %+v", top.Alerts)
	}
	if p := top.Alerts[1].Path; len(p) != 3 || p[0] != find(t, top, "network:lab").NodeID || p[2] != web.NodeID {
		t.Errorf("path to the placed alert %v", p)
	}
	if web.AlertCount != 1 || web.AlertSeverity != "warning" || shop.AlertCount != 0 {
		t.Errorf("alert counts web=%d/%s shop=%d", web.AlertCount, web.AlertSeverity, shop.AlertCount)
	}
	closed, err := Build(g, h, Request{Lens: LensService, Depth: 1})
	if err != nil {
		t.Fatal(err)
	}
	if lab := find(t, closed, "network:lab"); lab.AlertCount != 1 || lab.AlertSeverity != "warning" {
		t.Errorf("collapsed network alerts %d/%s", lab.AlertCount, lab.AlertSeverity)
	}
	// The ungrouped backup job sits in db-1's frame, so it offers nothing to
	// open: its only host is that frame.
	text := top.Text()
	for _, want := range []string{"-> db  tcp/5432  1 kB/s", "-> Internet  tcp/443", "-> db  tcp/5432,unix  2 kB/s", "backup (workload, stale)"} {
		if !strings.Contains(text, want) {
			t.Errorf("text lacks %q:\n%s", want, text)
		}
	}

	// Drilling into the group: the backup job on db-1's host is outside, so
	// its link into db ends at a stub for db-1.
	in, err := Build(g, h, Request{Lens: LensService, Parent: g.ByKey["group:lab/shop"].ID, Depth: 1})
	if err != nil {
		t.Fatal(err)
	}
	stub := find(t, in, "host:lab/db-1")
	if stub.Type != "stub" {
		t.Errorf("db-1 is %s, want stub", stub.Type)
	}
	if web.ID != find(t, in, "workload:lab/compose/shop/web").ID {
		t.Error("view ID differs between views")
	}
	// Each breadcrumb has the status its card has a level up, so a network
	// reads the same as a card and as the frame around its members.
	lab := find(t, closed, "network:lab")
	if len(in.Path) != 2 || in.Path[0].Status != lab.Status || in.Path[1].Status != shop.Status {
		t.Errorf("path statuses %+v, want network %s and group %s", in.Path, lab.Status, shop.Status)
	}

	// Opening the network and the group in place shows the group's members
	// under the same view IDs as at depth 3; an unknown node is ignored.
	open, err := Build(g, h, Request{Lens: LensService, Depth: 1,
		Expand: []uuid.UUID{g.ByKey["network:lab"].ID, g.ByKey["group:lab/shop"].ID, uuid.New()}})
	if err != nil {
		t.Fatal(err)
	}
	if find(t, open, "workload:lab/compose/shop/web").ID != web.ID || find(t, open, "group:lab/shop").Collapsed {
		t.Errorf("expand did not open lab and shop:\n%s", open.Text())
	}
	if !find(t, open, "host:lab/db-1").Collapsed {
		t.Error("an unrequested node opened")
	}

	// A smaller response is a patch away; the same one is empty.
	_, ok, empty := Diff(top, top)
	if !ok || !empty {
		t.Error("diff of identical views not empty")
	}
}

func TestBuildHostLens(t *testing.T) {
	g, links := setup(t)
	top, err := Build(g, Evaluate(g, snapshot(g, links), 0), Request{Lens: LensHost, Depth: 3})
	if err != nil {
		t.Fatal(err)
	}
	// Hosts expand to the workloads placed on them, and the link runs
	// between the host-scoped workload frames.
	web, db := find(t, top, "workload:lab/compose/shop/web"), find(t, top, "workload:lab/compose/shop/db")
	found := false
	for _, e := range top.Edges {
		if e.Source == web.ID && e.Target == db.ID && e.RateBps == 1000 && !e.Aggregate {
			found = true
		}
	}
	if !found {
		t.Errorf("no web -> db edge in host lens:\n%s", top.Text())
	}
	if _, err := Build(g, &Health{}, Request{Parent: uuid.New()}); err != ErrNotFound {
		t.Errorf("unknown parent: %v", err)
	}
}

// A link has data when the host that counts its traffic reported: with only
// web-1 reporting, web's links have data and backup's on db-1 do not. With
// no host reporting, or once a link's host pairs aged out, none do.
func TestEdgeReported(t *testing.T) {
	g, links := setup(t)
	s := snapshot(g, links)
	for _, c := range []struct {
		name        string
		hosts       []string
		agedOut     bool
		web, backup bool
	}{
		{"web-1 only", []string{"host:lab/web-1"}, false, true, false},
		{"both", []string{"host:lab/web-1", "host:lab/db-1"}, false, true, true},
		{"none", nil, false, false, false},
		{"pairs aged out", []string{"host:lab/web-1", "host:lab/db-1"}, true, false, false},
	} {
		s.Hosts = map[string]bool{}
		for _, h := range c.hosts {
			s.Hosts[h] = true
		}
		gc := *g
		if c.agedOut {
			gc.Pairs = map[uuid.UUID][]HostPair{}
		}
		top, err := Build(&gc, Evaluate(&gc, s, 0), Request{Lens: LensService, Depth: 3})
		if err != nil {
			t.Fatal(err)
		}
		web, backup := find(t, top, "workload:lab/compose/shop/web").ID, find(t, top, "workload:lab/systemd/db-1/backup.service").ID
		seen := 0
		for _, e := range top.Edges {
			if e.Source == web || e.Source == backup {
				seen++
				if want := (e.Source == web && c.web) || (e.Source == backup && c.backup); e.Reported != want {
					t.Errorf("%s: edge from %s reported %v, want %v", c.name, e.Source, e.Reported, want)
				}
			}
		}
		if seen < 3 {
			t.Errorf("%s: found %d edges from web and backup:\n%s", c.name, seen, top.Text())
		}
	}
}

// With icons by name off, no node points at a remote icon.
func TestIconsOff(t *testing.T) {
	g, links := setup(t)
	top, err := Build(g, Evaluate(g, snapshot(g, links), 0), Request{Depth: 3})
	if err != nil {
		t.Fatal(err)
	}
	for _, n := range top.Nodes {
		if n.IconURL != nil {
			t.Errorf("%s has icon %s", n.Key, *n.IconURL)
		}
	}
}

// A stale host unseen for the retire period keeps its own stale card but no
// longer holds its network and group stale; one seen lately still does.
func TestRetiredHostLeavesRollup(t *testing.T) {
	g, links := setup(t)
	s := snapshot(g, links)
	s.Alerts, s.At = nil, time.Now()
	statuses := func() (string, string, string) {
		top, err := Build(g, Evaluate(g, s, time.Hour), Request{Lens: LensService, Depth: 3})
		if err != nil {
			t.Fatal(err)
		}
		return find(t, top, "host:lab/db-1").Status, find(t, top, "group:lab/shop").Status, find(t, top, "network:lab").Status
	}
	if db1, shop, lab := statuses(); db1 != StatusStale || shop != StatusStale || lab != StatusStale {
		t.Errorf("seen lately: db-1=%s shop=%s lab=%s, want all stale", db1, shop, lab)
	}
	g.ByKey["host:lab/db-1"].LastSeen = s.At.Add(-2 * time.Hour)
	if db1, shop, lab := statuses(); db1 != StatusStale || shop != StatusHealthy || lab != StatusHealthy {
		t.Errorf("retired: db-1=%s shop=%s lab=%s, want stale, healthy, healthy", db1, shop, lab)
	}
	if got := Status(g, Evaluate(g, s, time.Hour), LensService, g.ByKey["network:lab"].ID); got != StatusHealthy {
		t.Errorf("node detail of lab: %s", got)
	}
}

// Each level adds the next tier of the lens tree, from the root and from a
// network.
func TestDepthLevels(t *testing.T) {
	g, links := setup(t)
	h := Evaluate(g, snapshot(g, links), 0)
	lab := g.ByKey["network:lab"].ID
	for _, tc := range []struct {
		lens   string
		parent uuid.UUID
		want   [3]string // the node types each depth adds
	}{
		{LensService, uuid.Nil, [3]string{"network", "external,group,host", "workload"}},
		{LensHost, uuid.Nil, [3]string{"network", "external,host", "workload"}},
		{LensService, lab, [3]string{"external,group,host", "workload", "host"}},
		{LensHost, lab, [3]string{"external,host", "workload", ""}},
	} {
		seen := map[string]bool{}
		for d := 1; d <= 3; d++ {
			top, err := Build(g, h, Request{Lens: tc.lens, Parent: tc.parent, Depth: d})
			if err != nil {
				t.Fatal(err)
			}
			added := map[string]bool{}
			for _, n := range top.Nodes {
				if !seen[n.ID] && n.Type != "stub" {
					added[n.Type], seen[n.ID] = true, true
				}
			}
			if got := strings.Join(slices.Sorted(maps.Keys(added)), ","); got != tc.want[d-1] {
				t.Errorf("%s lens, parent %v, depth %d added %q, want %q", tc.lens, tc.parent, d, got, tc.want[d-1])
			}
		}
	}
}

// A host whose exporter stopped keeps its per-host workloads in both lenses
// after their placements age out, and they show as stale.
func TestStaleHostKeepsItsWorkloads(t *testing.T) {
	pool := testPool(t)
	ctx := context.Background()
	links, err := store.New(pool, store.Windows{ArchiveAfter: 24 * time.Hour, Retention: 24 * time.Hour}, nil).Apply(ctx, structure(), time.Now().Add(-time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	g := load(t, pool)
	h := Evaluate(g, snapshot(g, links), 0)
	db1 := g.ByKey["host:lab/db-1"].ID
	counts := map[string]int{}
	for _, lens := range []string{LensService, LensHost} {
		top, err := Build(g, h, Request{Lens: lens, Parent: db1})
		if err != nil {
			t.Fatal(err)
		}
		for _, n := range top.Nodes {
			if n.Type != "stub" {
				counts[lens]++
			}
		}
		backup := find(t, top, "workload:lab/systemd/db-1/backup.service")
		if backup.Status != StatusStale {
			t.Errorf("%s lens: backup.service is %s, want stale", lens, backup.Status)
		}
	}
	if counts[LensService] != 1 || counts[LensHost] != 1 {
		t.Errorf("workloads inside db-1: service lens %d, host lens %d, want 1 each", counts[LensService], counts[LensHost])
	}
}

// A device seen before its address's host started exporting leaves the map
// once the host reports the address, and its traffic goes to the host.
func TestHostAddressReplacesDevice(t *testing.T) {
	pool := testPool(t)
	ctx := context.Background()
	s := store.New(pool, store.Windows{ArchiveAfter: 24 * time.Hour, Retention: 24 * time.Hour}, nil)
	now := time.Now().Add(-time.Minute)
	st := structure()
	st.Conns = append(st.Conns, topology.Conn{Network: "lab", Host: "web-1", Workload: "compose/shop/web", Proto: "tcp",
		Direction: "outbound", Peer: "10.0.0.41", Port: 9100})
	st.Targets = []topology.Target{{Address: "10.0.0.41", Job: "node", Instance: "10.0.0.41:9100"}}
	if _, err := s.Apply(ctx, st, now); err != nil {
		t.Fatal(err)
	}
	if g := load(t, pool); g.ByKey["device:lab/10.0.0.41"] == nil {
		t.Fatal("no device before the host exports")
	}

	st.Hosts = append(st.Hosts, topology.Host{Network: "lab", Name: "mon-1", Instance: "10.0.0.41:9810", Addrs: []string{"10.0.0.41"}})
	links, err := s.Apply(ctx, st, now.Add(30*time.Second))
	if err != nil {
		t.Fatal(err)
	}
	g := load(t, pool)
	if g.ByKey["device:lab/10.0.0.41"] != nil {
		t.Error("the device stayed after its host reported the address")
	}
	var archived bool
	pool.QueryRow(ctx, `SELECT archived_at IS NOT NULL FROM nodes WHERE key = 'device:lab/10.0.0.41'`).Scan(&archived)
	if !archived {
		t.Error("the device row was not archived")
	}
	mon := g.ByKey["host:lab/mon-1"]
	found := false
	for _, e := range g.Edges {
		found = found || e.To == mon.ID && e.Port == 9100
		if g.Nodes[e.To] == nil || g.Nodes[e.From] == nil {
			t.Errorf("edge %s ends outside the map", e.Key)
		}
	}
	if !found {
		t.Error("no edge to the host")
	}
	top, err := Build(g, Evaluate(g, snapshot(g, links), 0), Request{Lens: LensHost, Depth: 2})
	if err != nil {
		t.Fatal(err)
	}
	for _, n := range top.Nodes {
		if n.Type == "device" {
			t.Errorf("device %s still on the map", n.Name)
		}
	}
}

// A link seen before the listener behind its port was known ends at the
// host; once the listener is known, only the link to it remains.
func TestListenerReplacesHostEdge(t *testing.T) {
	pool := testPool(t)
	ctx := context.Background()
	s := store.New(pool, store.Windows{ArchiveAfter: 24 * time.Hour, Retention: 24 * time.Hour}, nil)
	now := time.Now().Add(-time.Minute)
	st := structure()
	st.Conns = append(st.Conns, topology.Conn{Network: "lab", Host: "web-1", Workload: "compose/shop/web", Proto: "tcp",
		Direction: "outbound", Peer: "10.0.0.31", Port: 6379})
	if _, err := s.Apply(ctx, st, now); err != nil {
		t.Fatal(err)
	}
	g := load(t, pool)
	db1 := g.ByKey["host:lab/db-1"].ID
	toHost := func(g *Graph) bool {
		return slices.ContainsFunc(g.Edges, func(e *GEdge) bool { return e.To == db1 && e.Port == 6379 })
	}
	if !toHost(g) {
		t.Fatal("no link to the host before the listener is known")
	}

	st.Workloads = append(st.Workloads, topology.Workload{Network: "lab", Host: "db-1", Key: "compose/shop/cache", Kind: "compose",
		Group: "shop", Name: "cache", Image: "redis:8", Endpoints: []string{"lab/10.0.0.31/tcp/6379"}})
	if _, err := s.Apply(ctx, st, now.Add(30*time.Second)); err != nil {
		t.Fatal(err)
	}
	g = load(t, pool)
	if toHost(g) {
		t.Error("the link to the host stayed after the listener was known")
	}
	cache := g.ByKey["workload:lab/compose/shop/cache"].ID
	if !slices.ContainsFunc(g.Edges, func(e *GEdge) bool { return e.To == cache && e.Port == 6379 }) {
		t.Error("no link to the listener")
	}
}

// A link to a host without a card lists under the card running on it: the
// workload the same source reaches on that port, else the host's one card.
func TestStandIn(t *testing.T) {
	pool := testPool(t)
	ctx := context.Background()
	s := store.New(pool, store.Windows{ArchiveAfter: 24 * time.Hour, Retention: 24 * time.Hour}, nil)
	st := structure()
	st.Hosts = append(st.Hosts, topology.Host{Network: "lab", Name: "app-1", Instance: "10.0.0.21:9810", Addrs: []string{"10.0.0.21"},
		Attrs: map[string]string{"instance": "10.0.0.21:9810"}})
	st.Workloads = append(st.Workloads,
		topology.Workload{Network: "lab", Host: "app-1", Key: "systemd/app-1/api.service", Kind: "systemd", Name: "api.service",
			Endpoints: []string{"lab/10.0.0.21/tcp/8443"}},
		topology.Workload{Network: "lab", Host: "app-1", Key: "systemd/app-1/ssh.service", Kind: "systemd", Name: "ssh.service",
			Endpoints: []string{"lab/10.0.0.21/tcp/22"}})
	for _, c := range []struct {
		proto string
		port  int
	}{{"tcp", 8443}, {"udp", 8443}, {"udp", 51820}} {
		st.Conns = append(st.Conns, topology.Conn{Network: "lab", Host: "web-1", Workload: "compose/shop/web", Proto: c.proto,
			Direction: "outbound", Peer: "10.0.0.21", Port: c.port})
	}
	if _, err := s.Apply(ctx, st, time.Now().Add(-time.Minute)); err != nil {
		t.Fatal(err)
	}
	g := load(t, pool)
	app, web := g.ByKey["host:lab/app-1"].ID, g.ByKey["workload:lab/compose/shop/web"].ID
	api := g.ByKey["workload:lab/systemd/app-1/api.service"]
	for _, port := range []int{8443, 51820} {
		if w := StandIn(g, app, web, port); w != api {
			t.Errorf("port %d: stand-in %v, want api", port, w)
		}
	}
	if w := StandIn(g, api.ID, web, 8443); w != nil {
		t.Errorf("a workload got a stand-in: %v", w.Name)
	}
}

// A container replaced by a deploy's new one leaves the map with its links
// once the new one is seen; a replica running beside it stays.
func TestReplacedContainerLeaves(t *testing.T) {
	pool := testPool(t)
	ctx := context.Background()
	s := store.New(pool, store.Windows{ArchiveAfter: 24 * time.Hour, Retention: 24 * time.Hour}, nil)
	now := time.Now().Add(-20 * time.Minute)
	api := func(hash string) topology.Workload {
		return topology.Workload{Network: "lab", Host: "web-1", Key: "container/web-1/api-" + hash, Kind: "container",
			Name: "api-" + hash, Image: "ghcr.io/example/api:1", Endpoints: []string{"lab/10.0.0.11/tcp/3000"}}
	}
	call := topology.Conn{Network: "lab", Host: "db-1", Workload: "systemd/db-1/backup.service", Proto: "tcp",
		Direction: "outbound", Peer: "10.0.0.11", Port: 3000}
	st := structure()
	st.Workloads = append(st.Workloads, api("0a1b2c3d4e5f"))
	st.Conns = append(st.Conns, call)
	if _, err := s.Apply(ctx, st, now); err != nil {
		t.Fatal(err)
	}
	// The deploy: the old container is gone, the new one listens.
	st = structure()
	st.Workloads = append(st.Workloads, api("9f8e7d6c5b4a"))
	st.Conns = append(st.Conns, call)
	if _, err := s.Apply(ctx, st, now.Add(30*time.Second)); err != nil {
		t.Fatal(err)
	}
	// A replica starts beside the new one, which is still running.
	st.Workloads = append(st.Workloads, api("1122334455aa"))
	if _, err := s.Apply(ctx, st, time.Now().Add(-time.Minute)); err != nil {
		t.Fatal(err)
	}
	g := load(t, pool)
	if g.ByKey["workload:lab/container/web-1/api-0a1b2c3d4e5f"] != nil {
		t.Error("the replaced container stayed")
	}
	for _, hash := range []string{"9f8e7d6c5b4a", "1122334455aa"} {
		if g.ByKey["workload:lab/container/web-1/api-"+hash] == nil {
			t.Errorf("container api-%s left the map", hash)
		}
	}
	for _, e := range g.Edges {
		if g.Nodes[e.From] == nil || g.Nodes[e.To] == nil {
			t.Errorf("edge %s ends outside the map", e.Key)
		}
	}
	// The two running instances share a name: each says when it started,
	// the newest first, and no tag, as both run the same image.
	top, err := Build(g, Evaluate(g, snapshot(g, nil), 0), Request{Lens: LensHost, Depth: 3})
	if err != nil {
		t.Fatal(err)
	}
	var started []string
	for _, n := range top.Nodes {
		if n.Name == "api" {
			started = append(started, n.Attributes["started"])
			if n.Attributes["tag"] != "" {
				t.Errorf("instances of one image got tag %q", n.Attributes["tag"])
			}
		}
	}
	if len(started) != 2 || started[0] == "" || started[0] <= started[1] {
		t.Errorf("instances started %v, want two, newest first", started)
	}
}

// Instances that ran side by side with a newer one and then stopped leave
// the map while it runs, and a workload discovery no longer reports reads
// stale on its own card without making its host stale.
func TestUnseenWorkloads(t *testing.T) {
	pool := testPool(t)
	ctx := context.Background()
	s := store.New(pool, store.Windows{ArchiveAfter: 24 * time.Hour, Retention: 24 * time.Hour}, nil)
	now := time.Now()
	api := func(hash string) topology.Workload {
		return topology.Workload{Network: "lab", Host: "web-1", Key: "container/web-1/api-" + hash, Kind: "container",
			Name: "api-" + hash, Image: "ghcr.io/example/api:" + hash}
	}
	job := topology.Workload{Network: "lab", Host: "web-1", Key: "systemd/web-1/report.service", Kind: "systemd", Name: "report.service"}
	apply := func(at time.Time, ws ...topology.Workload) {
		st := structure()
		st.Workloads = append(st.Workloads, ws...)
		if _, err := s.Apply(ctx, st, at); err != nil {
			t.Fatal(err)
		}
	}
	// Two old instances run, a new one starts beside them, then only the
	// new one is reported.
	apply(now.Add(-40*time.Minute), api("0a1b2c3"), api("1b2c3d4"), job)
	apply(now.Add(-34*time.Minute), api("0a1b2c3"), api("1b2c3d4"), api("2c3d4e5"), job)
	apply(now.Add(-time.Minute), api("2c3d4e5"))
	g := load(t, pool)
	for hash, want := range map[string]bool{"0a1b2c3": false, "1b2c3d4": false, "2c3d4e5": true} {
		if got := g.ByKey["workload:lab/container/web-1/api-"+hash] != nil; got != want {
			t.Errorf("container api-%s on the map: %v, want %v", hash, got, want)
		}
	}
	snap := snapshot(g, nil)
	snap.At = now
	w := g.ByKey["workload:lab/systemd/web-1/report.service"]
	h := Evaluate(g, snap, time.Hour)
	if h.Own[w.ID] != StatusStale || !h.Unseen[w.ID] {
		t.Errorf("unseen workload: %s, unseen %v; want stale and unseen", h.Own[w.ID], h.Unseen[w.ID])
	}
	if h.Own[g.ByKey["workload:lab/container/web-1/api-2c3d4e5"].ID] != StatusHealthy {
		t.Error("the running instance is not healthy")
	}
	// The stopped unit reads stale on its own card only: its host is fine.
	top, err := Build(g, h, Request{Lens: LensHost, Depth: 3})
	if err != nil {
		t.Fatal(err)
	}
	if n := find(t, top, "workload:lab/systemd/web-1/report.service"); n.Status != StatusStale || n.Attributes["stopped"] != w.LastSeen.UTC().Format(time.RFC3339) {
		t.Errorf("stopped unit's card is %s with %v, want stale with stopped", n.Status, n.Attributes)
	}
	// Degraded by the snapshot's alert on its compose app, but not stale.
	if n := find(t, top, "host:lab/web-1"); n.Status == StatusStale {
		t.Error("the host of a stopped unit reads stale")
	}
}

// A unit a timer starts is idle between runs, not stopped: healthy, with
// its last run, and kept past the archive window while the timer is
// reported. A unit no timer starts stops and archives as before.
// A workload with a process but no sockets stays seen and placed while its
// exporter reports it running; one never reported running stops as before.
func TestRunningWorkloads(t *testing.T) {
	pool := testPool(t)
	ctx := context.Background()
	s := store.New(pool, store.Windows{ArchiveAfter: 24 * time.Hour, Retention: 72 * time.Hour}, nil)
	now := time.Now()
	getty := topology.Workload{Network: "lab", Host: "web-1", Key: "systemd/web-1/getty@tty1.service", Kind: "systemd", Name: "getty@tty1.service"}
	worker := topology.Workload{Network: "lab", Host: "web-1", Key: "compose/shop/worker", Kind: "compose", Group: "shop", Name: "worker"}
	report := topology.Workload{Network: "lab", Host: "web-1", Key: "systemd/web-1/report.service", Kind: "systemd", Name: "report.service"}
	apply := func(at time.Time, running []string, ws ...topology.Workload) {
		st := structure()
		st.Workloads = append(st.Workloads, ws...)
		for _, k := range running {
			st.Running = append(st.Running, topology.HostWorkload{Network: "lab", Host: "web-1", Workload: k})
		}
		if _, err := s.Apply(ctx, st, at); err != nil {
			t.Fatal(err)
		}
	}
	live := []string{getty.Key, worker.Key, "systemd/web-1/never-discovered.service"}
	apply(now.Add(-30*time.Hour), nil, getty, worker, report)
	apply(now.Add(-29*time.Hour), live)
	apply(now.Add(-time.Minute), live)

	var archived []string
	rows, err := pool.Query(ctx, `SELECT key FROM nodes WHERE archived_at IS NOT NULL AND type = 'workload' ORDER BY key`)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var k string
		rows.Scan(&k)
		archived = append(archived, k)
	}
	if want := []string{"workload:lab/" + report.Key}; !slices.Equal(archived, want) {
		t.Fatalf("archived %v, want %v", archived, want)
	}
	var created bool
	pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM nodes WHERE key LIKE '%never-discovered%')`).Scan(&created)
	if created {
		t.Error("a running unit discovery never reported got a node")
	}

	g := load(t, pool)
	snap := snapshot(g, nil)
	snap.At = now
	h := Evaluate(g, snap, time.Hour)
	for _, wl := range []topology.Workload{getty, worker} {
		w := g.ByKey["workload:lab/"+wl.Key]
		if w == nil || h.Own[w.ID] != StatusHealthy || h.Unseen[w.ID] || h.Scheduled[w.ID] {
			t.Fatalf("%s on the map %v, want healthy and seen", wl.Key, w != nil)
		}
	}
	top, err := Build(g, h, Request{Lens: LensHost, Depth: 3})
	if err != nil {
		t.Fatal(err)
	}
	if n := find(t, top, "workload:lab/"+getty.Key); n.Attributes["stopped"] != "" || n.Attributes["last_run"] != "" {
		t.Errorf("running unit's attributes %v, want neither stopped nor last_run", n.Attributes)
	}
	host, w := g.ByKey["host:lab/web-1"], g.ByKey["workload:lab/"+worker.Key]
	if !slices.Contains(g.HostsOf[w.ID], host) {
		t.Errorf("running container lost its placement on web-1")
	}
}

func TestScheduledJobs(t *testing.T) {
	pool := testPool(t)
	ctx := context.Background()
	s := store.New(pool, store.Windows{ArchiveAfter: 24 * time.Hour, Retention: 72 * time.Hour}, nil)
	now := time.Now()
	backup := topology.Workload{Network: "lab", Host: "web-1", Key: "systemd/web-1/backup.service", Kind: "systemd", Name: "backup.service"}
	report := topology.Workload{Network: "lab", Host: "web-1", Key: "systemd/web-1/report.service", Kind: "systemd", Name: "report.service"}
	timer := topology.HostWorkload{Network: "lab", Host: "web-1", Workload: backup.Key}
	apply := func(at time.Time, triggered bool, ws ...topology.Workload) {
		st := structure()
		st.Workloads = append(st.Workloads, ws...)
		if triggered {
			st.Triggers = []topology.HostWorkload{timer}
		}
		if _, err := s.Apply(ctx, st, at); err != nil {
			t.Fatal(err)
		}
	}
	apply(now.Add(-30*time.Hour), true, backup, report)
	apply(now.Add(-29*time.Hour), true)
	apply(now.Add(-time.Minute), true)

	var archived []string
	rows, err := pool.Query(ctx, `SELECT key FROM nodes WHERE archived_at IS NOT NULL AND key LIKE 'workload:lab/systemd/web-1/%' ORDER BY key`)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var k string
		rows.Scan(&k)
		archived = append(archived, k)
	}
	if want := []string{"workload:lab/systemd/web-1/report.service"}; !slices.Equal(archived, want) {
		t.Fatalf("archived %v, want %v", archived, want)
	}

	g := load(t, pool)
	snap := snapshot(g, nil)
	snap.At = now
	h := Evaluate(g, snap, time.Hour)
	w := g.ByKey["workload:lab/"+backup.Key]
	if w == nil || h.Own[w.ID] != StatusHealthy || !h.Scheduled[w.ID] || h.Unseen[w.ID] {
		t.Fatalf("scheduled job on the map %v, status %s; want healthy, scheduled, not unseen", w != nil, h.Own[w.ID])
	}
	top, err := Build(g, h, Request{Lens: LensHost, Depth: 3})
	if err != nil {
		t.Fatal(err)
	}
	if n := find(t, top, "workload:lab/"+backup.Key); n.Attributes["last_run"] != w.LastSeen.UTC().Format(time.RFC3339) || n.Attributes["stopped"] != "" {
		t.Errorf("scheduled job's attributes %v, want last_run %s", n.Attributes, w.LastSeen.UTC().Format(time.RFC3339))
	}

	// The timer is gone: the unit is stopped, and archives with the window.
	apply(now.Add(25*time.Hour), false)
	snap.At = now.Add(time.Hour)
	g, err = Load(ctx, db.New(pool), now.Add(time.Hour), 24*time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	h = Evaluate(g, snap, time.Hour)
	if w := g.ByKey["workload:lab/"+backup.Key]; w == nil || !h.Unseen[w.ID] || h.Own[w.ID] != StatusStale {
		t.Errorf("job whose timer went: want on the map, unseen and stale an hour later")
	}
	var gone bool
	if err := pool.QueryRow(ctx, `SELECT archived_at IS NOT NULL FROM nodes WHERE key = $1`, "workload:lab/"+backup.Key).Scan(&gone); err != nil || !gone {
		t.Errorf("job whose timer went a day ago: archived %v, err %v", gone, err)
	}
}

func TestImageTag(t *testing.T) {
	for image, want := range map[string]string{
		"ghcr.io/example/api:1.4":                 "1.4",
		"registry.local:5000/api":                 "",
		"api@sha256:0a1b2c3d4e5f60718293a4b5c6d7": "0a1b2c3d4e5f",
		"": "",
	} {
		if got := imageTag(image); got != want {
			t.Errorf("imageTag(%q) = %q, want %q", image, got, want)
		}
	}
}

func TestIconName(t *testing.T) {
	for _, c := range []struct{ image, name, want string }{
		{"postgres:17", "db", "postgres"},
		{"", "postgresql@18-main.service", "postgresql"},
		{"", "redis-server.service", "redis"},
		{"", "mysqld", "mysql"},
		{"ghcr.io/acme/nginx-1.27:latest", "web", "nginx"},
		{"registry.local:5000/grafana-0a1b2c3d4e5f", "", "grafana"},
		{"", "shop-api-0a1b2c3d4e5f60718293a4b5c6d7e8f901234567", ""},
		{"", "node_exporter.service", ""},
	} {
		if got := iconName(c.image, c.name); got != c.want {
			t.Errorf("iconName(%q, %q) = %q, want %q", c.image, c.name, got, c.want)
		}
	}
}

func TestOutsideIcon(t *testing.T) {
	for _, c := range []struct{ org, domain, want string }{
		{"AWS", "amazonaws.com", "aws"},
		{"Google Cloud", "", "google-cloud"},
		{"DigitalOcean", "", "digital-ocean"},
		{"Backblaze", "backblazeb2.com", "backblaze"},
		{"sentry.io", "sentry.io", "sentry"},
		{"Fastly", "", ""},
		{"Internet", "", ""},
	} {
		if got := outsideIcon(c.org, c.domain); got != c.want {
			t.Errorf("outsideIcon(%q, %q) = %q, want %q", c.org, c.domain, got, c.want)
		}
	}
}

func TestCategory(t *testing.T) {
	for _, c := range []struct {
		name, image string
		endpoints   []string
		want        string
	}{
		{"postgres_exporter.service", "", nil, "exporter"},
		{"systemd-journal-upload.service", "", nil, "system"},
		{"getty@tty1.service", "", nil, "system"},
		{"pgbouncer.service", "", nil, "database"},
		{"orders-db", "", []string{"lab/10.0.0.5/tcp/5432"}, "database"},
		{"deploy-proxy", "", nil, "proxy"},
		{"edge", "envoyproxy/envoy:v1.31", nil, "proxy"},
		{"shop-api", "", []string{"lab/10.0.0.5/tcp/3000"}, ""},
	} {
		n := &GNode{Type: "workload", Name: c.name, Attrs: map[string]string{"image": c.image}, Endpoints: c.endpoints}
		if got := category(n); got != c.want {
			t.Errorf("category(%q) = %q, want %q", c.name, got, c.want)
		}
	}
}

// A group or workload sits in a zone when every host it runs on is in it,
// and a device when its address lies in one of its network's zones.
func TestZone(t *testing.T) {
	net := &GNode{ID: uuid.New(), Type: "network"}
	host := func(zone string) *GNode {
		return &GNode{ID: uuid.New(), Type: "host", ParentID: net.ID, Attrs: map[string]string{"zone": zone}}
	}
	h1, h2, h3 := host("10.0.0.0/16"), host("10.0.0.0/16"), host("")
	work := func() *GNode { return &GNode{ID: uuid.New(), Type: "workload", Attrs: map[string]string{}} }
	w1, w2, w3 := work(), work(), work()
	inZone := &GNode{ID: uuid.New(), Type: "group", ParentID: net.ID}
	spans := &GNode{ID: uuid.New(), Type: "group", ParentID: net.ID}
	dev := func(addr string) *GNode {
		return &GNode{ID: uuid.New(), Type: "device", ParentID: net.ID, Endpoints: []string{"lab/" + addr}}
	}
	inside, beyond := dev("10.0.255.254"), dev("192.168.1.9")
	g := &Graph{Nodes: map[uuid.UUID]*GNode{}, Children: map[uuid.UUID][]*GNode{
		inZone.ID: {w1, w2},
		spans.ID:  {w1, w3},
	}, HostsOf: map[uuid.UUID][]*GNode{w1.ID: {h1}, w2.ID: {h2, h1}, w3.ID: {h3}}}
	for _, n := range []*GNode{net, h1, h2, h3, w1, w2, w3, inZone, spans, inside, beyond} {
		g.Nodes[n.ID] = n
	}
	b := &builder{g: g}
	for name, c := range map[string]struct {
		n    *GNode
		want string
	}{
		"group on zone hosts":      {inZone, "10.0.0.0/16"},
		"group spanning no zone":   {spans, ""},
		"workload on a zone host":  {w1, "10.0.0.0/16"},
		"workload on no zone host": {w3, ""},
		"device in the zone":       {inside, "10.0.0.0/16"},
		"device outside it":        {beyond, ""},
	} {
		if got := b.zone(c.n); got != c.want {
			t.Errorf("%s: zone = %q, want %q", name, got, c.want)
		}
	}
}

// Clients a gateway forwards reach their destination through it: one leg
// from the clients to the gateway, one on to the destination, both marked
// forwarded. Clients that reach a service directly link straight to it.
func TestForwardedThroughGateway(t *testing.T) {
	pool := testPool(t)
	st := topology.Structure{
		Hosts: []topology.Host{
			{Network: "lab", Name: "gw-1", Addrs: []string{"10.0.0.5"}},
			{Network: "lab", Name: "app-1", Addrs: []string{"10.0.0.21"}},
		},
		Workloads: []topology.Workload{
			{Network: "lab", Host: "app-1", Key: "compose/app/web", Kind: "compose", Name: "web", Endpoints: []string{"lab/10.0.0.21/tcp/443"}},
		},
		Conns: []topology.Conn{
			{Network: "lab", Host: "gw-1", Workload: "clients/vpn-clients", Proto: "tcp", Direction: "forwarded", Peer: "10.0.0.21", Port: 443, Client: "vpn"},
			{Network: "lab", Host: "app-1", Workload: "compose/app/web", Proto: "tcp", Direction: "inbound", Peer: "public", Port: 443, Client: "internet"},
		},
	}
	links, err := store.New(pool, store.Windows{ArchiveAfter: 24 * time.Hour, Retention: 24 * time.Hour}, nil).Apply(context.Background(), st, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	g := load(t, pool)
	h := Evaluate(g, snapshot(g, links), 0)
	edges := func(depth int) map[string]bool {
		top, err := Build(g, h, Request{Lens: LensService, Depth: depth})
		if err != nil {
			t.Fatal(err)
		}
		name := map[string]string{}
		for _, n := range top.Nodes {
			name[n.ID] = n.Name
		}
		out := map[string]bool{}
		for _, e := range top.Edges {
			if e.RateBps != 1000 {
				t.Errorf("%s -> %s carries %v B/s, want the forwarded flow's 1000", name[e.Source], name[e.Target], e.RateBps)
			}
			out[name[e.Source]+" -> "+name[e.Target]] = e.Forwarded
		}
		return out
	}
	want := map[string]bool{"VPN clients -> gw-1": true, "gw-1 -> web": true, "Internet clients -> web": false}
	if got := edges(2); !maps.Equal(got, want) {
		t.Errorf("edges %v, want %v", got, want)
	}
}

// The architecture lens shows a network's services in columns: a group as
// one card with its data stores pulled out, a service on several hosts as
// one card, hosts only as gateways, one link per pair, and plumbing such as
// SSH and metrics marked hidden. OS units, tools and cards without links
// are left out.
func TestArchitectureLens(t *testing.T) {
	pool := testPool(t)
	st := topology.Structure{
		Hosts: []topology.Host{
			{Network: "lab", Name: "gw-1", Addrs: []string{"10.0.0.5"}},
			{Network: "lab", Name: "web-1", Addrs: []string{"10.0.0.11"}},
			{Network: "lab", Name: "db-1", Addrs: []string{"10.0.0.31"}},
		},
		Workloads: []topology.Workload{
			{Network: "lab", Host: "gw-1", Key: "systemd/gw-1/haproxy.service", Kind: "systemd", Name: "haproxy.service", Endpoints: []string{"lab/10.0.0.5/tcp/443"}},
			{Network: "lab", Host: "web-1", Key: "compose/shop/web", Kind: "compose", Group: "shop", Name: "web", Endpoints: []string{"lab/10.0.0.11/tcp/80"}},
			{Network: "lab", Host: "web-1", Key: "compose/shop/api", Kind: "compose", Group: "shop", Name: "api", Endpoints: []string{"lab/10.0.0.11/tcp/8080"}},
			{Network: "lab", Host: "db-1", Key: "compose/shop/db", Kind: "compose", Group: "shop", Name: "db", Image: "postgres:17", Endpoints: []string{"lab/10.0.0.31/tcp/5432"}},
			{Network: "lab", Host: "db-1", Key: "systemd/db-1/node_exporter.service", Kind: "systemd", Name: "node_exporter.service", Endpoints: []string{"lab/10.0.0.31/tcp/9100"}},
			// Named after a data store, but only a client of one.
			{Network: "lab", Host: "web-1", Key: "systemd/web-1/redis-client.service", Kind: "systemd", Name: "redis-client.service"},
			{Network: "lab", Host: "web-1", Key: "container/web-1/edge-proxy", Kind: "container", Name: "edge-proxy", Endpoints: []string{"lab/10.0.0.11/tcp/80"}},
			{Network: "lab", Host: "db-1", Key: "container/db-1/edge-proxy", Kind: "container", Name: "edge-proxy", Endpoints: []string{"lab/10.0.0.31/tcp/80"}},
			{Network: "lab", Host: "web-1", Key: "container/web-1/3f9a1c2b7d8e", Kind: "container", Name: "3f9a1c2b7d8e", Image: "ghcr.io/example/shop-worker:2.4"},
			{Network: "lab", Host: "web-1", Key: "systemd/web-1/systemd-resolved.service", Kind: "systemd", Name: "systemd-resolved.service"},
			{Network: "lab", Host: "db-1", Key: "process/db-1/docker", Kind: "process", Name: "docker"},
			{Network: "lab", Host: "db-1", Key: "systemd/db-1/backup.service", Kind: "systemd", Name: "backup.service"},
			// Scrapes an app port outside the plumbing ports.
			{Network: "lab", Host: "db-1", Key: "systemd/db-1/prometheus.service", Kind: "systemd", Name: "prometheus.service", Endpoints: []string{"lab/10.0.0.31/tcp/9090"}},
			{Network: "lab", Host: "db-1", Key: "systemd/db-1/epmd.service", Kind: "systemd", Name: "epmd.service", Endpoints: []string{"lab/10.0.0.31/tcp/4369"}},
			// Monitoring: a dashboard staff reach, the alerting it queries, and
			// an MCP proxy an app calls.
			{Network: "lab", Host: "db-1", Key: "systemd/db-1/grafana-server.service", Kind: "systemd", Name: "grafana-server.service", Endpoints: []string{"lab/10.0.0.31/tcp/3000"}},
			{Network: "lab", Host: "db-1", Key: "systemd/db-1/vmalert.service", Kind: "systemd", Name: "vmalert.service", Endpoints: []string{"lab/10.0.0.31/tcp/8880"}},
			{Network: "lab", Host: "db-1", Key: "container/db-1/vmauth-mcp", Kind: "container", Name: "vmauth-mcp", Image: "victoriametrics/vmauth:v1.159.0", Endpoints: []string{"lab/10.0.0.31/tcp/8082"}},
		},
		Conns: []topology.Conn{
			{Network: "lab", Host: "gw-1", Workload: "clients/vpn-clients", Proto: "tcp", Direction: "forwarded", Peer: "10.0.0.11", Port: 8080, Client: "vpn"},
			{Network: "lab", Host: "gw-1", Workload: "clients/vpn-clients", Proto: "tcp", Direction: "forwarded", Peer: "10.0.0.31", Port: 22, Client: "vpn"},
			{Network: "lab", Host: "gw-1", Workload: "systemd/gw-1/haproxy.service", Proto: "tcp", Direction: "inbound", Peer: "100.100.3.3", Port: 443, Client: "vpn"},
			{Network: "lab", Host: "web-1", Workload: "compose/shop/web", Proto: "tcp", Direction: "outbound", Peer: "compose/shop/api", PeerHost: "web-1", Port: 8080},
			{Network: "lab", Host: "web-1", Workload: "compose/shop/api", Proto: "tcp", Direction: "outbound", Peer: "10.0.0.31", Port: 5432},
			{Network: "lab", Host: "web-1", Workload: "compose/shop/web", Proto: "tcp", Direction: "outbound", Peer: "10.0.0.31", Port: 9100},
			{Network: "lab", Host: "web-1", Workload: "compose/shop/api", Proto: "tcp", Direction: "outbound", Peer: "public", Port: 443},
			{Network: "lab", Host: "web-1", Workload: "systemd/web-1/redis-client.service", Proto: "tcp", Direction: "outbound", Peer: "compose/shop/api", PeerHost: "web-1", Port: 8080},
			{Network: "lab", Host: "gw-1", Workload: "clients/vpn-clients", Proto: "tcp", Direction: "forwarded", Peer: "10.0.0.31", Port: 5432, Client: "vpn"},
			{Network: "lab", Host: "web-1", Workload: "container/web-1/edge-proxy", Proto: "tcp", Direction: "inbound", Peer: "public", Port: 80, Client: "internet"},
			{Network: "lab", Host: "db-1", Workload: "container/db-1/edge-proxy", Proto: "tcp", Direction: "inbound", Peer: "public", Port: 80, Client: "internet"},
			{Network: "lab", Host: "web-1", Workload: "container/web-1/3f9a1c2b7d8e", Proto: "tcp", Direction: "outbound", Peer: "compose/shop/api", PeerHost: "web-1", Port: 8080},
			{Network: "lab", Host: "web-1", Workload: "systemd/web-1/systemd-resolved.service", Proto: "udp", Direction: "outbound", Peer: "10.0.0.53", Port: 53},
			{Network: "lab", Host: "db-1", Workload: "process/db-1/docker", Proto: "tcp", Direction: "outbound", Peer: "public", Port: 443},
			{Network: "lab", Host: "db-1", Workload: "systemd/db-1/prometheus.service", Proto: "tcp", Direction: "outbound", Peer: "10.0.0.11", Port: 8080},
			{Network: "lab", Host: "web-1", Workload: "compose/shop/api", Proto: "tcp", Direction: "outbound", Peer: "10.0.0.31", Port: 4369},
			// A store known only by its address, behind the gateway.
			{Network: "lab", Host: "gw-1", Workload: "clients/vpn-clients", Proto: "tcp", Direction: "forwarded", Peer: "10.0.0.90", Port: 8200, Client: "vpn"},
			// The database also sees the staff the gateway forwards to it as
			// arriving directly, as when the two report at different moments.
			{Network: "lab", Host: "db-1", Workload: "compose/shop/db", Proto: "tcp", Direction: "inbound", Peer: "100.100.3.3", Port: 5432, Client: "vpn"},
			{Network: "lab", Host: "gw-1", Workload: "clients/vpn-clients", Proto: "tcp", Direction: "forwarded", Peer: "10.0.0.31", Port: 3000, Client: "vpn"},
			{Network: "lab", Host: "db-1", Workload: "systemd/db-1/grafana-server.service", Proto: "tcp", Direction: "outbound", Peer: "systemd/db-1/vmalert.service", PeerHost: "db-1", Port: 8880},
			{Network: "lab", Host: "web-1", Workload: "compose/shop/api", Proto: "tcp", Direction: "outbound", Peer: "10.0.0.31", Port: 8082},
		},
	}
	links, err := store.New(pool, store.Windows{ArchiveAfter: 24 * time.Hour, Retention: 24 * time.Hour}, nil).Apply(context.Background(), st, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	g := load(t, pool)
	snap := snapshot(g, links)
	before, err := Build(g, Evaluate(g, snap, 0), Request{Lens: LensArchitecture, Parent: g.Networks[0].ID})
	if err != nil {
		t.Fatal(err)
	}
	alertsBefore := map[string]int{}
	for _, n := range before.Nodes {
		alertsBefore[n.Name] = n.AlertCount
	}
	// An alert on the database host shows on the cards that run there.
	snap.Alerts = append(slices.Clone(snap.Alerts), live.Alert{ID: "disk", Name: "DiskFillingUp", Severity: "warning",
		Labels: map[string]string{"network": "lab", "host": "db-1"}})
	h := Evaluate(g, snap, 0)
	top, err := Build(g, h, Request{Lens: LensArchitecture, Parent: g.Networks[0].ID})
	if err != nil {
		t.Fatal(err)
	}
	name, roles, captions, plumbing := map[string]string{}, map[string]string{}, map[string]string{}, map[string]bool{}
	for _, n := range top.Nodes {
		if n.ParentID != nil || n.Collapsed {
			t.Errorf("%s has a parent or opens; cards here stand alone", n.Name)
		}
		if n.Type == "external" && n.Attributes["clients"] == "" {
			n.Name = "outside"
		}
		name[n.ID], roles[n.Name], captions[n.Name], plumbing[n.Name] = n.Name, n.Role, n.Attributes["caption"], n.Plumbing
	}
	wantRoles := map[string]string{"VPN clients": "entry", "Internet clients": "entry", "haproxy": "edge", "gw-1": "edge",
		"edge-proxy": "edge", "shop": "apps", "db": "data", "node_exporter": "apps", "outside": "external",
		"redis-client": "apps", "shop-worker": "apps", "prometheus": "apps", "secrets :8200": "data",
		"grafana-server": "apps", "vmalert": "apps", "vmauth-mcp": "apps"}
	if !maps.Equal(roles, wantRoles) {
		t.Errorf("roles %v, want %v", roles, wantRoles)
	}
	if captions["gw-1"] != "gateway" || captions["db"] != "database" || captions["shop"] != "app · 2 services" ||
		captions["edge-proxy"] != "proxy · ×2 hosts" || captions["secrets :8200"] != "10.0.0.90" || captions["prometheus"] != "monitoring" {
		t.Errorf("captions %v", captions)
	}
	if !plumbing["node_exporter"] || !plumbing["prometheus"] || !plumbing["vmalert"] || !plumbing["vmauth-mcp"] ||
		plumbing["shop"] || plumbing["edge-proxy"] || plumbing["grafana-server"] {
		t.Errorf("plumbing cards %v, want only node_exporter, prometheus, vmalert and vmauth-mcp", plumbing)
	}
	for _, n := range top.Nodes {
		if n.Name == "edge-proxy" && len(n.Members) != 2 {
			t.Errorf("edge-proxy stands for %v, want both hosts' containers", n.Members)
		}
		onDB := slices.Contains([]string{"db", "edge-proxy", "node_exporter", "prometheus", "grafana-server", "vmalert", "vmauth-mcp"}, n.Name)
		if added := n.AlertCount - alertsBefore[n.Name]; added != map[bool]int{true: 1}[onDB] || onDB && n.Status != StatusDegraded {
			t.Errorf("%s is %s with %d more alerts; only the cards on db-1 carry its alert", n.Name, n.Status, added)
		}
	}
	if shop := find(t, top, "group:lab/shop"); len(shop.Members) != 3 {
		t.Errorf("shop stands for %v, want itself, web and api", shop.Members)
	}
	got := map[string]string{}
	for _, e := range top.Edges {
		got[name[e.Source]+" -> "+name[e.Target]] = strings.Join(e.Hidden, ",")
	}
	want := map[string]string{
		"VPN clients -> gw-1": "", "gw-1 -> shop": "", "gw-1 -> db": "", "VPN clients -> haproxy": "",
		"shop -> db": "", "shop -> node_exporter": "monitoring", "shop -> outside": "",
		"redis-client -> shop": "", "Internet clients -> edge-proxy": "", "shop-worker -> shop": "",
		"prometheus -> shop": "monitoring", "gw-1 -> secrets :8200": "",
		"gw-1 -> grafana-server": "", "grafana-server -> vmalert": "monitoring", "shop -> vmauth-mcp": "monitoring",
	}
	if !maps.Equal(got, want) {
		t.Errorf("links %v, want %v", got, want)
	}

	// A role set on a card's node moves it to that column.
	g.Overrides["node:"+find(t, top, "group:lab/shop").Key] = map[string]any{"role": "edge"}
	top, _ = Build(g, h, Request{Lens: LensArchitecture, Parent: g.Networks[0].ID})
	if r := find(t, top, "group:lab/shop").Role; r != "edge" {
		t.Errorf("overridden shop role %q, want edge", r)
	}
}
