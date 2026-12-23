package view

import (
	"context"
	"os"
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
	st := topology.Structure{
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
	links, err := store.New(pool, store.Windows{ArchiveAfter: 24 * time.Hour, Retention: 24 * time.Hour}).Apply(ctx, st, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	g, err := Load(ctx, db.New(pool), time.Now().Add(time.Second), 24*time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	return g, links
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
	h := Evaluate(g, snapshot(g, links))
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
	if web.IconURL == nil || *web.IconURL != "https://cdn/svg/nginx.svg" {
		t.Errorf("icon %v", web.IconURL)
	}
	if len(top.Alerts) != 1 || top.Alerts[0].Name != "Orphan" {
		t.Errorf("unplaced alerts %v", top.Alerts)
	}
	text := top.Text()
	for _, want := range []string{"-> db  tcp/5432  1 kB/s", "-> Internet  tcp/443", "-> db  tcp/5432,unix  2 kB/s", "backup.service (workload, stale, 1 inside)"} {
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
	top, err := Build(g, Evaluate(g, snapshot(g, links)), Request{Lens: LensHost, Depth: 3})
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
