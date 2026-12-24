package store

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/priyashpatil/arcflow/internal/db"
	"github.com/priyashpatil/arcflow/internal/ipranges"
	"github.com/priyashpatil/arcflow/internal/topology"
)

// testPool connects to ARCFLOW_TEST_DATABASE_URL, an empty database the
// test may wipe, or skips.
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

// A web host and a db host in network lab, a VPN peer in network ops, a
// switch scraped by snmp_exporter, and an unknown private peer, which is a
// device on the network too.
func structure() topology.Structure {
	return topology.Structure{
		Hosts: []topology.Host{
			{Network: "lab", Name: "web-1", Addrs: []string{"10.0.0.11"}, Attrs: map[string]string{"site": "blr"}},
			{Network: "lab", Name: "db-1", Addrs: []string{"10.0.0.31"}},
			{Network: "ops", Name: "vpn-1", Addrs: []string{"100.64.0.5"}},
		},
		Workloads: []topology.Workload{
			{Network: "lab", Host: "web-1", Key: "compose/shop/web", Kind: "compose", Group: "shop", Name: "web",
				Endpoints: []string{"lab/10.0.0.11/tcp/80"}},
			{Network: "lab", Host: "web-1", Key: "systemd/web-1/node_exporter.service", Kind: "systemd", Name: "node_exporter.service"},
			{Network: "lab", Host: "web-1", Key: "compose/shop/cache", Kind: "compose", Group: "shop", Name: "cache"},
			{Network: "lab", Host: "db-1", Key: "compose/shop/db", Kind: "compose", Group: "shop", Name: "db",
				Endpoints: []string{"lab/10.0.0.31/tcp/5432"}},
			{Network: "ops", Host: "vpn-1", Key: "systemd/vpn-1/backup.service", Kind: "systemd", Name: "backup.service"},
		},
		Conns: []topology.Conn{
			// web -> db by IP; web -> local cache by workload key.
			{Network: "lab", Host: "web-1", Workload: "compose/shop/web", Proto: "tcp", Direction: "outbound", Peer: "10.0.0.31", Port: 5432, Via: "eth0"},
			{Network: "lab", Host: "web-1", Workload: "compose/shop/web", Proto: "tcp", Direction: "outbound", Peer: "compose/shop/cache", PeerHost: "web-1", Port: 6379},
			// Internet -> web, seen only from the server side.
			{Network: "lab", Host: "web-1", Workload: "compose/shop/web", Proto: "tcp", Direction: "inbound", Peer: "public", Port: 80},
			// web -> switch (an up target) and -> an unknown private peer.
			{Network: "lab", Host: "web-1", Workload: "compose/shop/web", Proto: "udp", Direction: "outbound", Peer: "10.0.0.1", Port: 161},
			{Network: "lab", Host: "web-1", Workload: "compose/shop/web", Proto: "tcp", Direction: "outbound", Peer: "10.0.0.99", Port: 9000},
			// The VPN peer in another network backs up the db: unique across networks.
			{Network: "ops", Host: "vpn-1", Workload: "systemd/vpn-1/backup.service", Proto: "tcp", Direction: "outbound", Peer: "10.0.0.31", Port: 5432},
		},
		Targets: []topology.Target{{Address: "10.0.0.1", Job: "snmp", Instance: "10.0.0.1:161"}},
	}
}

func TestApplyLinksEveryPeerForm(t *testing.T) {
	pool := testPool(t)
	ctx := context.Background()
	s := New(pool, Windows{ArchiveAfter: 24 * time.Hour, Retention: 90 * 24 * time.Hour}, nil)
	now := time.Now().UTC().Truncate(time.Second)
	// Left from before: unknown private peers as externals of their own, one
	// not dialed in this poll, and a public /24 that the Internet now lists.
	legacy := map[string]nodeRow{
		"external:lab/10.0.0.99":      {key: "external:lab/10.0.0.99", typ: "external", name: "10.0.0.99", endpoints: []string{"lab/10.0.0.99"}},
		"external:lab/10.0.255.254":   {key: "external:lab/10.0.255.254", typ: "external", name: "10.0.255.254", endpoints: []string{"lab/10.0.255.254"}},
		"external:lab/159.69.66.0/24": {key: "external:lab/159.69.66.0/24", typ: "external", name: "159.69.66.0/24", endpoints: []string{"lab/159.69.66.0/24"}},
	}
	if err := upsertNodes(ctx, db.New(pool), legacy, now.Add(-time.Hour)); err != nil {
		t.Fatal(err)
	}

	links, err := s.Apply(ctx, structure(), now)
	if err != nil {
		t.Fatal(err)
	}
	if len(links) != 6 {
		t.Errorf("got %d links, want 6", len(links))
	}

	edgeKeys := func() []string {
		rows, err := pool.Query(ctx, `SELECT key FROM edges WHERE archived_at IS NULL ORDER BY key`)
		if err != nil {
			t.Fatal(err)
		}
		var keys []string
		for rows.Next() {
			var k string
			rows.Scan(&k)
			keys = append(keys, k)
		}
		return keys
	}
	want := []string{
		"edge:external:lab/public|workload:lab/compose/shop/web|tcp/80",
		"edge:workload:lab/compose/shop/web|device:lab/10.0.0.1|udp/161",
		"edge:workload:lab/compose/shop/web|device:lab/10.0.0.99|tcp/9000",
		"edge:workload:lab/compose/shop/web|workload:lab/compose/shop/cache|tcp/6379",
		"edge:workload:lab/compose/shop/web|workload:lab/compose/shop/db|tcp/5432",
		"edge:workload:ops/systemd/vpn-1/backup.service|workload:lab/compose/shop/db|tcp/5432",
	}
	if got := edgeKeys(); !slices.Equal(got, want) {
		t.Errorf("edges:\n got  %q\n want %q", got, want)
	}

	var left int
	pool.QueryRow(ctx, `SELECT count(*) FROM nodes WHERE key LIKE 'external:lab/1%' AND archived_at IS NULL`).Scan(&left)
	if left != 0 {
		t.Errorf("%d externals of their own left on the map, want them archived at once", left)
	}
	var resolver []string
	pool.QueryRow(ctx, `SELECT endpoints FROM nodes WHERE key = 'device:lab/10.0.255.254' AND archived_at IS NULL`).Scan(&resolver)
	if !slices.Equal(resolver, []string{"lab/10.0.255.254"}) {
		t.Errorf("private external not dialed this poll is device with %q, want its address", resolver)
	}

	var via []string
	pool.QueryRow(ctx, `SELECT eh.interfaces FROM edge_hosts eh JOIN edges e ON e.id = eh.edge_id
		WHERE e.key = 'edge:workload:lab/compose/shop/web|workload:lab/compose/shop/db|tcp/5432'`).Scan(&via)
	if !slices.Equal(via, []string{"eth0"}) {
		t.Errorf("link interfaces %q, want eth0", via)
	}

	var parent string
	pool.QueryRow(ctx, `SELECT p.key FROM nodes n JOIN nodes p ON p.id = n.parent_id
		WHERE n.key = 'workload:lab/systemd/web-1/node_exporter.service'`).Scan(&parent)
	if parent != "host:lab/web-1" {
		t.Errorf("ungrouped per-host workload under %q, want its host", parent)
	}

	// The unknown peer starts exporting: its address gains an owner, so the
	// device and its edge leave the map.
	st := structure()
	st.Hosts = append(st.Hosts, topology.Host{Network: "lab", Name: "minio-1", Addrs: []string{"10.0.0.99"}})
	st.Workloads = append(st.Workloads, topology.Workload{Network: "lab", Host: "minio-1", Key: "compose/store/minio",
		Kind: "compose", Group: "store", Name: "minio", Endpoints: []string{"lab/10.0.0.99/tcp/9000"}})
	if _, err := s.Apply(ctx, st, now.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	got := edgeKeys()
	if slices.Contains(got, "edge:workload:lab/compose/shop/web|device:lab/10.0.0.99|tcp/9000") ||
		!slices.Contains(got, "edge:workload:lab/compose/shop/web|workload:lab/compose/store/minio|tcp/9000") {
		t.Errorf("device not replaced by its new owner: %q", got)
	}

	// A steady poll writes nothing.
	var before, after int64
	pool.QueryRow(ctx, `SELECT n_tup_upd FROM pg_stat_user_tables WHERE relname = 'nodes'`).Scan(&before)
	if _, err := s.Apply(ctx, st, now.Add(2*time.Minute)); err != nil {
		t.Fatal(err)
	}
	time.Sleep(600 * time.Millisecond) // statistics are flushed asynchronously
	pool.QueryRow(ctx, `SELECT n_tup_upd FROM pg_stat_user_tables WHERE relname = 'nodes'`).Scan(&after)
	if after != before {
		t.Errorf("steady poll updated %d node rows", after-before)
	}

	// A device still talked to stays seen, so it is not archived.
	later := now.Add(10 * time.Minute)
	if _, err := s.Apply(ctx, st, later); err != nil {
		t.Fatal(err)
	}
	var seen time.Time
	pool.QueryRow(ctx, `SELECT last_seen_at FROM nodes WHERE key = 'device:lab/10.0.0.1'`).Scan(&seen)
	if !seen.Equal(later) {
		t.Errorf("device last seen %v, want %v", seen, later)
	}
}

func TestSharedAddressBelongsToNoHost(t *testing.T) {
	pool := testPool(t)
	ctx := context.Background()
	s := New(pool, Windows{ArchiveAfter: 24 * time.Hour, Retention: 90 * 24 * time.Hour}, nil)
	now := time.Now().UTC().Truncate(time.Second)
	st := topology.Structure{Hosts: []topology.Host{
		{Network: "lab", Name: "a", Addrs: []string{"10.0.0.1", "192.168.122.1"}},
		{Network: "lab", Name: "b", Addrs: []string{"10.0.0.2", "192.168.122.1"}},
	}}
	for i := range 2 {
		if _, err := s.Apply(ctx, st, now.Add(time.Duration(i)*time.Minute)); err != nil {
			t.Fatal(err)
		}
	}
	var eps []string
	pool.QueryRow(ctx, `SELECT array_agg(e ORDER BY e) FROM nodes, unnest(endpoints) e WHERE type = 'host'`).Scan(&eps)
	if want := []string{"lab/10.0.0.1", "lab/10.0.0.2"}; !slices.Equal(eps, want) {
		t.Errorf("host endpoints %q, want %q", eps, want)
	}
}

// Outside peers are named in order: by the domain they were dialed by (a
// domain on its own organization's range joins the range), by a published
// range, by a likely one, or else as the Internet, which lists them. A named
// peer leaves the Internet's list; replay resolves to the same edges.
func TestProviderExternals(t *testing.T) {
	pool := testPool(t)
	ctx := context.Background()
	win := Windows{ArchiveAfter: 24 * time.Hour, Retention: 90 * 24 * time.Hour}
	now := time.Now().UTC().Truncate(time.Second)
	conn := func(peer string, port int) topology.Conn {
		return topology.Conn{Network: "lab", Host: "web-1", Workload: "compose/shop/web", Proto: "tcp",
			Direction: "outbound", Peer: peer, Port: port}
	}
	st := topology.Structure{
		Hosts:     []topology.Host{{Network: "lab", Name: "web-1", Addrs: []string{"10.0.0.11"}}},
		Workloads: []topology.Workload{{Network: "lab", Host: "web-1", Key: "compose/shop/web", Kind: "compose", Name: "web"}},
		Conns:     []topology.Conn{conn("151.101.1.1", 443)},
	}
	if _, err := New(pool, win, nil).Apply(ctx, st, now); err != nil {
		t.Fatal(err)
	}

	dir := t.TempDir()
	for name, body := range map[string]string{
		"fastly.json": `{"addresses":["151.101.0.0/16"]}`,
		"aws.json": `{"prefixes":[{"ip_prefix":"52.219.64.0/22","region":"ap-south-1","service":"S3"},
			{"ip_prefix":"13.32.0.0/15","region":"GLOBAL","service":"CLOUDFRONT"}]}`,
		"github.json":       `{"api":["20.207.73.82/32"]}`,
		"cloudflare-v4.txt": "104.16.0.0/13\n",
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	// Left from before: a domain keyed by the range it was on, and one
	// grouped with the provider it was found on, not dialed since.
	legacy := map[string]nodeRow{"external:lab/domains/amazonaws.com/s3/ap-south-1": {key: "external:lab/domains/amazonaws.com/s3/ap-south-1",
		typ: "external", name: "AWS S3 ap-south-1", attrs: map[string]string{"domain": "amazonaws.com", "provider": "AWS"}},
		"external:lab/domains/example.org": {key: "external:lab/domains/example.org", typ: "external", name: "example.org",
			attrs: map[string]string{"domain": "example.org", "org": "Cloudflare"}}}
	if err := upsertNodes(ctx, db.New(pool), legacy, now); err != nil {
		t.Fatal(err)
	}
	s := New(pool, win, ipranges.New(ipranges.Config{Dir: dir}))
	named := func(peer, domain, names string) topology.Conn {
		c := conn(peer, 443)
		c.PeerDomain, c.PeerNames = domain, names
		return c
	}
	st.Conns = append(st.Conns, conn("151.101.2.2", 443), conn("52.219.64.0/24", 443), conn("198.51.100.0/24", 443), conn("20.207.73.0/24", 443),
		named("52.219.64.0/24", "amazonaws.com", "s3.ap-south-1.amazonaws.com"),
		named("public", "backblazeb2.com", "s3.eu-central-003.backblazeb2.com"),
		named("151.101.3.3", "example.com", "shop.example.com"),
		named("13.32.1.1", "amazonaws.com", "ip-ranges.amazonaws.com"),
		named("104.16.1.1", "example.net", "example.net"))
	for i := range 2 {
		if _, err := s.Apply(ctx, st, now.Add(time.Duration(i+1)*time.Minute)); err != nil {
			t.Fatal(err)
		}
	}

	rows, err := pool.Query(ctx, `SELECT DISTINCT n.key || ' ' || n.name || ' ' || COALESCE(n.attributes->>'org', '-') FROM edges e JOIN nodes n ON n.id = e.to_node_id
		WHERE e.archived_at IS NULL AND n.archived_at IS NULL ORDER BY 1`)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for rows.Next() {
		var v string
		rows.Scan(&v)
		got = append(got, v)
	}
	want := []string{
		"external:lab/domains/amazonaws.com amazonaws.com AWS",
		"external:lab/domains/backblazeb2.com backblazeb2.com Backblaze",
		"external:lab/domains/example.com example.com example.com",
		"external:lab/domains/example.net example.net Cloudflare",
		"external:lab/public Internet Internet",
		"external:lab/ranges/aws/s3/ap-south-1 AWS S3 ap-south-1 AWS",
		"external:lab/ranges/fastly/-/- Fastly Fastly",
		"external:lab/ranges/github/api/-/likely Likely GitHub API GitHub",
	}
	if !slices.Equal(got, want) {
		t.Errorf("peers:\n got  %q\n want %q", got, want)
	}
	var eps []string
	var names string
	pool.QueryRow(ctx, `SELECT endpoints FROM nodes WHERE key = 'external:lab/public'`).Scan(&eps)
	if want := []string{"lab/198.51.100.0/24"}; !slices.Equal(eps, want) {
		t.Errorf("the Internet lists %q, want %q", eps, want)
	}
	pool.QueryRow(ctx, `SELECT attributes->>'names' FROM nodes WHERE key = 'external:lab/domains/backblazeb2.com'`).Scan(&names)
	if names != "s3.eu-central-003.backblazeb2.com" {
		t.Errorf("domain names %q", names)
	}
	for key, want := range map[string]string{
		"external:lab/domains/example.com":      `{"hosted_on": "Fastly"}`,
		"external:lab/domains/amazonaws.com":    `{"served_by": "AWS CloudFront"}`,
		"external:lab/domains/example.net":      `{"proxied_by": "Cloudflare"}`,
		"external:lab/ranges/aws/s3/ap-south-1": `{"names": "s3.ap-south-1.amazonaws.com"}`,
	} {
		var has bool
		pool.QueryRow(ctx, `SELECT attributes @> $2::jsonb FROM nodes WHERE key = $1`, key, want).Scan(&has)
		if !has {
			t.Errorf("%s lacks %s", key, want)
		}
	}
	for _, key := range []string{"external:lab/domains/amazonaws.com/s3/ap-south-1", "external:lab/domains/example.org"} {
		var old bool
		pool.QueryRow(ctx, `SELECT archived_at IS NOT NULL FROM nodes WHERE key = $1`, key).Scan(&old)
		if !old {
			t.Errorf("%s left on the map, want it archived at once", key)
		}
	}

	links, err := s.Resolve(ctx, st.Conns)
	if err != nil {
		t.Fatal(err)
	}
	if len(links) != len(st.Conns) {
		t.Errorf("replay resolved %d of %d connections", len(links), len(st.Conns))
	}
}

// Clients from outside the network become one external per kind, linked to
// the services they enter at, directly or through a gateway that forwards
// them, and stay on the map though they own no address.
func TestClients(t *testing.T) {
	pool := testPool(t)
	ctx := context.Background()
	s := New(pool, Windows{ArchiveAfter: 24 * time.Hour, Retention: 90 * 24 * time.Hour}, nil)
	st := topology.Structure{
		Hosts: []topology.Host{
			{Network: "lab", Name: "gw-1", Addrs: []string{"10.0.0.5"}},
			{Network: "lab", Name: "app-1", Addrs: []string{"10.0.0.21"}},
		},
		Workloads: []topology.Workload{
			{Network: "lab", Host: "gw-1", Key: "systemd/gw-1/haproxy.service", Kind: "systemd", Name: "haproxy", Endpoints: []string{"lab/10.0.0.5/tcp/443"}},
			{Network: "lab", Host: "app-1", Key: "compose/app/web", Kind: "compose", Name: "web", Endpoints: []string{"lab/10.0.0.21/tcp/443"}},
		},
		Conns: []topology.Conn{
			{Network: "lab", Host: "gw-1", Workload: "systemd/gw-1/haproxy.service", Proto: "tcp", Direction: "inbound", Peer: "clients/vpn-clients", Port: 443, Client: "vpn"},
			{Network: "lab", Host: "gw-1", Workload: "clients/vpn-clients", Proto: "tcp", Direction: "forwarded", Peer: "10.0.0.21", Port: 443, Client: "vpn"},
			{Network: "lab", Host: "app-1", Workload: "compose/app/web", Proto: "tcp", Direction: "inbound", Peer: "public", Port: 443, Client: "internet"},
		},
	}
	now := time.Now().UTC().Truncate(time.Second)
	var links []Link
	for i := range 2 { // the second poll must keep the clients
		var err error
		if links, err = s.Apply(ctx, st, now.Add(time.Duration(i)*time.Minute)); err != nil {
			t.Fatal(err)
		}
	}
	rows, err := pool.Query(ctx, `SELECT e.key FROM edges e WHERE e.archived_at IS NULL ORDER BY e.key`)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for rows.Next() {
		var k string
		rows.Scan(&k)
		got = append(got, k)
	}
	want := []string{
		"edge:external:lab/clients/internet|workload:lab/compose/app/web|tcp/443",
		"edge:external:lab/clients/vpn|workload:lab/compose/app/web|tcp/443",
		"edge:external:lab/clients/vpn|workload:lab/systemd/gw-1/haproxy.service|tcp/443",
	}
	if !slices.Equal(got, want) {
		t.Errorf("edges:\n got  %q\n want %q", got, want)
	}
	var names []string
	r2, _ := pool.Query(ctx, `SELECT name FROM nodes WHERE key LIKE 'external:lab/clients/%' AND archived_at IS NULL ORDER BY name`)
	for r2.Next() {
		var n string
		r2.Scan(&n)
		names = append(names, n)
	}
	if !slices.Equal(names, []string{"Internet clients", "VPN clients"}) {
		t.Errorf("clients nodes %q", names)
	}
	var vpn uuid.UUID
	pool.QueryRow(ctx, `SELECT id FROM nodes WHERE key = 'external:lab/clients/vpn'`).Scan(&vpn)
	for _, l := range links {
		if l.Conn.Direction == "forwarded" && l.FromHost != vpn {
			t.Errorf("forwarded link from host %v, want the clients node %v", l.FromHost, vpn)
		}
	}
}
