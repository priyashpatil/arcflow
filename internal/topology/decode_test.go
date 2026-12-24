package topology

import (
	"context"
	"maps"
	"net/netip"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/priyashpatil/arcflow/internal/promql"
	"github.com/priyashpatil/arcflow/pkg/contract"
)

// fake answers each query from a canned result and records the queries.
type fake struct {
	sel     string
	res     map[string][]promql.Sample // by metric name in the query
	queries []string
}

func (f *fake) Selector() string { return f.sel }

func (f *fake) Query(_ context.Context, expr string, _ time.Time) ([]promql.Sample, error) {
	f.queries = append(f.queries, expr)
	for m, s := range f.res {
		if strings.HasPrefix(expr, m) {
			return s, nil
		}
	}
	return nil, nil
}

// arcflowSeries finds each arcflow_* metric in a query with what follows it.
var arcflowSeries = regexp.MustCompile(`arcflow_[a-z_]+(\{[^}]*\})?`)

func TestSelectorOnlyNarrowsArcflowMetrics(t *testing.T) {
	const sel = `job="arcflow-exporter"`
	f := &fake{sel: sel}
	if _, err := Poll(context.Background(), f, time.Now()); err != nil {
		t.Fatal(err)
	}
	for _, q := range f.queries {
		if q == "up" {
			continue
		}
		ms := arcflowSeries.FindAllStringSubmatch(q, -1)
		if len(ms) == 0 {
			t.Errorf("query without an ArcFlow metric: %s", q)
		}
		for _, m := range ms {
			if !strings.Contains(m[1], sel) {
				t.Errorf("%s lacks the selector in %s", m[0], q)
			}
		}
	}
	if !slices.Contains(f.queries, "up") {
		t.Errorf("up query changed: %q", f.queries)
	}
	if got := Series(contract.Listener, sel, `netns="host"`); got != `arcflow_listener{netns="host",job="arcflow-exporter"}` {
		t.Errorf("Series = %s", got)
	}
	if got := Series(contract.ExporterInfo, ""); got != contract.ExporterInfo {
		t.Errorf("Series without selector = %s", got)
	}
}

func TestPollOverTheCapFails(t *testing.T) {
	info := func(n int) []promql.Sample {
		out := make([]promql.Sample, n)
		for i := range out {
			out[i] = promql.Sample{Labels: map[string]string{contract.LabelNetwork: "n", contract.LabelHost: "h" + strconv.Itoa(i),
				contract.LabelContract: contract.Version}, Value: 1}
		}
		return out
	}
	f := &fake{res: map[string][]promql.Sample{contract.ExporterInfo: info(MaxHosts)}}
	if _, err := Poll(context.Background(), f, time.Now()); err != nil {
		t.Fatalf("at the cap: %v", err)
	}
	f.res[contract.ExporterInfo] = info(MaxHosts + 1)
	if _, err := Poll(context.Background(), f, time.Now()); err == nil || !strings.Contains(err.Error(), "hosts") {
		t.Fatalf("over the host cap: %v", err)
	}

	f.res[contract.ExporterInfo] = info(1)
	wl := make([]promql.Sample, MaxWorkloads+1)
	for i := range wl {
		wl[i] = promql.Sample{Labels: map[string]string{contract.LabelNetwork: "n", contract.LabelHost: "h0",
			contract.LabelWorkload: "w" + strconv.Itoa(i)}, Value: 1}
	}
	f.res[contract.WorkloadInfo] = wl
	if _, err := Poll(context.Background(), f, time.Now()); err == nil || !strings.Contains(err.Error(), "workloads") {
		t.Fatalf("over the workload cap: %v", err)
	}
}

// An outbound connection to a host's address carries that address's
// interface, unless several hosts share the address.
func TestConnViaInterface(t *testing.T) {
	s := func(l ...string) promql.Sample {
		m := map[string]string{}
		for i := 0; i+1 < len(l); i += 2 {
			m[l[i]] = l[i+1]
		}
		return promql.Sample{Labels: m, Value: 1}
	}
	info := func(h string) promql.Sample {
		return s(contract.LabelNetwork, "n", contract.LabelHost, h, contract.LabelContract, contract.Version, "instance", h+":9810")
	}
	addr := func(h, a, iface string) promql.Sample {
		return s(contract.LabelNetwork, "n", contract.LabelHost, h, contract.LabelAddress, a, contract.LabelInterface, iface)
	}
	conn := func(peer string) promql.Sample {
		return s(contract.LabelNetwork, "n", contract.LabelHost, "a", contract.LabelWorkload, "w", contract.LabelProto, "tcp",
			contract.LabelDirection, contract.DirectionOutbound, contract.LabelPeer, peer, contract.LabelPort, "443")
	}
	f := &fake{res: map[string][]promql.Sample{
		contract.ExporterInfo: {info("a"), info("b")},
		contract.HostAddress: {addr("a", "10.0.0.1", "eth0"), addr("b", "10.0.0.2", "eth0"), addr("b", "100.64.0.2", "wg0"),
			addr("a", "172.17.0.1", "docker0"), addr("b", "172.17.0.1", "docker0")},
		contract.WorkloadInfo:                    {s(contract.LabelNetwork, "n", contract.LabelHost, "a", contract.LabelWorkload, "w")},
		"max by (network, host, workload, proto": {conn("100.64.0.2"), conn("10.0.0.2"), conn("172.17.0.1"), conn("8.8.8.8")},
	}}
	st, err := Poll(context.Background(), f, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for _, c := range st.Conns {
		got[c.Peer] = c.Via
	}
	want := map[string]string{"100.64.0.2": "wg0", "10.0.0.2": "eth0", "172.17.0.1": "", "8.8.8.8": ""}
	if !maps.Equal(got, want) {
		t.Errorf("via = %v, want %v", got, want)
	}
}

// A connection to a named public peer carries its domain and the full names
// published for that peer and domain.
func TestConnPeerDomain(t *testing.T) {
	s := func(l ...string) promql.Sample {
		m := map[string]string{contract.LabelNetwork: "n", contract.LabelHost: "a"}
		for i := 0; i+1 < len(l); i += 2 {
			m[l[i]] = l[i+1]
		}
		return promql.Sample{Labels: m, Value: 1}
	}
	name := func(n string) promql.Sample {
		return s(contract.LabelPeer, "public", contract.LabelPeerDomain, "amazonaws.com", contract.LabelName, n)
	}
	f := &fake{res: map[string][]promql.Sample{
		contract.ExporterInfo: {s(contract.LabelContract, contract.Version, "instance", "a:9810")},
		contract.WorkloadInfo: {s(contract.LabelWorkload, "w")},
		"max by (network, host, workload, proto": {s(contract.LabelWorkload, "w", contract.LabelProto, "tcp",
			contract.LabelDirection, contract.DirectionOutbound, contract.LabelPeer, "public", contract.LabelPeerDomain, "amazonaws.com", contract.LabelPort, "443")},
		"max by (network, peer, peer_domain, name)": {name("sts.amazonaws.com"), name("s3.ap-south-1.amazonaws.com")},
	}}
	st, err := Poll(context.Background(), f, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if len(st.Conns) != 1 || st.Conns[0].PeerDomain != "amazonaws.com" || st.Conns[0].PeerNames != "s3.ap-south-1.amazonaws.com, sts.amazonaws.com" {
		t.Errorf("conns = %+v", st.Conns)
	}
}

// Hosts on a subnet that traffic between them runs over share a zone. A
// subnet they share but never talk over, such as a provider's public range
// or an anchor range, makes none, and neither does an address without a
// reported prefix.
func TestZones(t *testing.T) {
	s := func(l ...string) promql.Sample {
		m := map[string]string{contract.LabelNetwork: "n"}
		for i := 0; i+1 < len(l); i += 2 {
			m[l[i]] = l[i+1]
		}
		return promql.Sample{Labels: m, Value: 1}
	}
	info := func(h string) promql.Sample {
		return s(contract.LabelHost, h, contract.LabelContract, contract.Version, "instance", h+":9810")
	}
	addr := func(h, iface, cidr string) promql.Sample {
		p := netip.MustParsePrefix(cidr)
		return s(contract.LabelHost, h, contract.LabelInterface, iface, contract.LabelAddress, p.Addr().String(),
			contract.LabelPrefix, p.Masked().String())
	}
	conn := func(from, peer string) promql.Sample {
		return s(contract.LabelHost, from, contract.LabelWorkload, "w", contract.LabelProto, "tcp",
			contract.LabelDirection, contract.DirectionOutbound, contract.LabelPeer, peer, contract.LabelPort, "5432")
	}
	f := &fake{res: map[string][]promql.Sample{
		contract.ExporterInfo: {info("a"), info("b"), info("c"), info("d"), info("e"), info("f"), info("g")},
		contract.HostAddress: {
			addr("a", "eth0", "203.0.113.11/20"), addr("a", "eth0", "10.47.0.5/16"), addr("a", "eth1", "10.10.0.11/20"),
			addr("b", "eth0", "203.0.113.21/20"), addr("b", "eth0", "10.47.0.6/16"), addr("b", "eth1", "10.10.0.21/20"),
			addr("c", "eth0", "203.0.113.31/20"), addr("c", "eth1", "10.10.0.31/20"),
			addr("d", "eth0", "198.51.100.4/24"),
			addr("f", "eth0", "203.0.113.41/20"), addr("g", "eth0", "203.0.113.51/20"),
			s(contract.LabelHost, "e", contract.LabelInterface, "eth0", contract.LabelAddress, "192.168.5.2"),
		},
		contract.WorkloadInfo:                    {s(contract.LabelHost, "a", contract.LabelWorkload, "w"), s(contract.LabelHost, "e", contract.LabelWorkload, "w")},
		"max by (network, host, workload, proto": {conn("a", "10.10.0.21"), conn("a", "8.8.8.8"), conn("e", "10.10.0.31")},
	}}
	st, err := Poll(context.Background(), f, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for _, h := range st.Hosts {
		got[h.Name] = h.Attrs["zone"]
	}
	want := map[string]string{"a": "10.10.0.0/20", "b": "10.10.0.0/20", "c": "10.10.0.0/20", "d": "", "e": "", "f": "", "g": ""}
	if !maps.Equal(got, want) {
		t.Errorf("zones = %v, want %v", got, want)
	}
}

// Inbound series from outside the network carry the kind of client they
// come from, and a gateway's forwarded series counts only where the
// destination does not report the same clients itself.
func TestClients(t *testing.T) {
	s := func(l ...string) promql.Sample {
		m := map[string]string{contract.LabelNetwork: "n"}
		for i := 0; i+1 < len(l); i += 2 {
			m[l[i]] = l[i+1]
		}
		return promql.Sample{Labels: m, Value: 1}
	}
	info := func(h string) promql.Sample {
		return s(contract.LabelHost, h, contract.LabelContract, contract.Version, "instance", h+":9810")
	}
	addr := func(h, a, prefix, iface string) promql.Sample {
		return s(contract.LabelHost, h, contract.LabelAddress, a, contract.LabelPrefix, prefix, contract.LabelInterface, iface)
	}
	conn := func(h, w, dir, peer, port string) promql.Sample {
		return s(contract.LabelHost, h, contract.LabelWorkload, w, contract.LabelProto, "tcp",
			contract.LabelDirection, dir, contract.LabelPeer, peer, contract.LabelPort, port)
	}
	in, fwd := contract.DirectionInbound, contract.DirectionForwarded
	f := &fake{res: map[string][]promql.Sample{
		contract.ExporterInfo: {info("gw"), info("app"), info("db")},
		contract.HostAddress: {addr("gw", "10.0.0.5", "10.0.0.0/24", "eth1"), addr("app", "10.0.0.21", "10.0.0.0/24", "eth0"),
			addr("app", "10.8.0.1", "10.8.0.0/24", "wg0"), addr("db", "10.0.0.31", "10.0.0.0/24", "eth0")},
		contract.WorkloadInfo: {s(contract.LabelHost, "gw", contract.LabelWorkload, "proxy"),
			s(contract.LabelHost, "app", contract.LabelWorkload, "app"), s(contract.LabelHost, "db", contract.LabelWorkload, "db")},
		"max by (network, host, workload, proto": {
			conn("gw", "proxy", in, "clients/vpn-clients", "443"),
			conn("gw", "proxy", in, "clients/partners", "443"),
			conn("app", "app", in, "public", "443"),
			conn("app", "app", in, "100.92.3.3", "8443"),
			conn("app", "app", in, "10.8.0.7", "22"),
			conn("app", "app", in, "10.0.0.99", "80"),
			// Forwarded to app, which reports the VPN clients on 8443 itself,
			// and to db, which does not.
			conn("gw", "clients/vpn-clients", fwd, "10.0.0.21", "8443"),
			conn("gw", "clients/vpn-clients", fwd, "10.0.0.31", "5432"),
		},
	}}
	st, err := Poll(context.Background(), f, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for _, c := range st.Conns {
		got[c.Direction+" "+c.Peer+":"+strconv.Itoa(c.Port)] = c.Client
	}
	want := map[string]string{
		"inbound clients/vpn-clients:443": "vpn", "inbound clients/partners:443": "partners",
		"inbound public:443": "internet", "inbound 100.92.3.3:8443": "vpn", "inbound 10.8.0.7:22": "vpn",
		"inbound 10.0.0.99:80": "", "forwarded 10.0.0.31:5432": "vpn",
	}
	if !maps.Equal(got, want) {
		t.Errorf("clients = %v\nwant %v", got, want)
	}
}
