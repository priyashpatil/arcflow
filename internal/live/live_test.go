package live

import (
	"context"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/priyashpatil/arcflow/internal/promql"
	"github.com/priyashpatil/arcflow/internal/topology"
	"github.com/priyashpatil/arcflow/internal/topology/store"
)

func TestSelectorOnlyNarrowsArcflowMetrics(t *testing.T) {
	const sel = `job="arcflow-exporter"`
	series := regexp.MustCompile(`arcflow_[a-z_]+(\{[^}]*\})?`)
	for name, q := range liveQueries(sel, "", rateWindow) {
		ms := series.FindAllStringSubmatch(q, -1)
		switch name {
		case "up", "alerts", "for_state":
			if len(ms) > 0 || strings.Contains(q, sel) {
				t.Errorf("%s: %s", name, q)
			}
			continue
		}
		if len(ms) == 0 {
			t.Errorf("%s has no ArcFlow metric: %s", name, q)
		}
		for _, m := range ms {
			if !strings.Contains(m[1], sel) {
				t.Errorf("%s: %s lacks the selector in %s", name, m[0], q)
			}
		}
	}
}

// Alerts labelled severity="none" are left out unless the alert selector
// matches on severity itself.
func TestAlertQueries(t *testing.T) {
	for _, tc := range []struct{ sel, alerts, forState string }{
		{``, `ALERTS{alertstate="firing", severity!="none"}`, `ALERTS_FOR_STATE{severity!="none"}`},
		{`team="net"`, `ALERTS{alertstate="firing", team="net", severity!="none"}`, `ALERTS_FOR_STATE{team="net", severity!="none"}`},
		{`severity=~"critical|none"`, `ALERTS{alertstate="firing", severity=~"critical|none"}`, `ALERTS_FOR_STATE{severity=~"critical|none"}`},
		{`team=~"a,severity=\"b\""`, `ALERTS{alertstate="firing", team=~"a,severity=\"b\"", severity!="none"}`, ""},
	} {
		q := liveQueries("", tc.sel, rateWindow)
		if q["alerts"] != tc.alerts || (tc.forState != "" && q["for_state"] != tc.forState) {
			t.Errorf("%s: %s, %s", tc.sel, q["alerts"], q["for_state"])
		}
	}
}

// rangeQuerier answers range queries with one series per query, as
// VictoriaMetrics does when vm is set (timestamps at multiples of step from
// the epoch, start rounded down) and as Prometheus does otherwise
// (timestamps from start).
type rangeQuerier struct {
	vm      bool
	labels  map[string]map[string]string // query name -> series labels
	queries []string
}

func (q *rangeQuerier) Query(context.Context, string, time.Time) ([]promql.Sample, error) {
	return nil, nil
}

func (q *rangeQuerier) QueryRange(_ context.Context, expr string, start, end time.Time, step time.Duration) ([]promql.Series, error) {
	q.queries = append(q.queries, expr)
	if q.vm {
		start = time.UnixMilli(start.UnixMilli() / step.Milliseconds() * step.Milliseconds())
	}
	name := ""
	for n, prefix := range map[string]string{"traffic": "sum by", "hosts": "count by", "alerts": "ALERTS{", "for_state": "ALERTS_FOR_STATE"} {
		if strings.HasPrefix(expr, prefix) {
			name = n
		}
	}
	l, ok := q.labels[name]
	if !ok {
		return nil, nil
	}
	s := promql.Series{Labels: l}
	for t := start; !t.After(end); t = t.Add(step) {
		v := 1000.0
		if name == "for_state" {
			v = 1_700_000_000
		}
		s.Points = append(s.Points, promql.Point{T: t, V: v})
	}
	return []promql.Series{s}, nil
}

func (q *rangeQuerier) Selector() string      { return "" }
func (q *rangeQuerier) AlertSelector() string { return "" }

// A replay from an unaligned start gets traffic, hosts, and alerts in every
// frame from both Prometheus and VictoriaMetrics, at step-aligned times, and
// its rate window spans the step.
func TestPollRangeAlignsToStep(t *testing.T) {
	conn := topology.Conn{Network: "lab", Host: "a", Workload: "web", Proto: "tcp", Direction: "outbound", Peer: "10.0.0.2", PeerHost: "b", Port: 443}
	edge := uuid.New()
	links := []store.Link{{Conn: conn, EdgeID: edge, FromHost: uuid.New()}}
	alert := map[string]string{"__name__": "ALERTS", "alertname": "Down", "alertstate": "firing", "severity": "critical"}
	forState := map[string]string{"__name__": "ALERTS_FOR_STATE", "alertname": "Down", "severity": "critical"}
	src := Source{ID: uuid.New(), Name: "vm"}
	start := time.Date(2026, 12, 23, 11, 53, 1, 0, time.UTC)
	end := start.Add(6 * time.Hour)
	const step = 366 * time.Second
	for _, vm := range []bool{true, false} {
		q := &rangeQuerier{vm: vm, labels: map[string]map[string]string{
			"traffic": {"network": "lab", "host": "a", "workload": "web", "proto": "tcp", "direction": "outbound",
				"peer": "10.0.0.2", "peer_host": "b", "port": "443"},
			"hosts":     {"network": "lab", "host": "a", "instance": "a:9100"},
			"alerts":    alert,
			"for_state": forState,
		}}
		snaps, err := PollRange(context.Background(), q, src, links, start, end, step)
		if err != nil {
			t.Fatal(err)
		}
		if want := int(end.Sub(Align(start, end, step))/step) + 1; len(snaps) != want || want < 58 {
			t.Fatalf("vm=%v: %d frames, want %d", vm, len(snaps), want)
		}
		for i, s := range snaps {
			if s.At.UnixMilli()%step.Milliseconds() != 0 || s.At.Before(start) || s.At.After(end) {
				t.Fatalf("vm=%v: frame %d at %s", vm, i, s.At)
			}
			if s.Pairs[Pair{edge, links[0].FromHost, uuid.Nil}].RateBps != 1000 || !s.Hosts["host:lab/a"] || len(s.Alerts) != 1 {
				t.Fatalf("vm=%v: frame %d at %s: %+v", vm, i, s.At, s)
			}
			a := s.Alerts[0]
			if a.DatasourceID != src.ID || a.Datasource != "vm" || a.ActiveSince == nil || a.ActiveSince.Unix() != 1_700_000_000 {
				t.Fatalf("vm=%v: alert %+v", vm, a)
			}
		}
		if !strings.Contains(strings.Join(q.queries, "\n"), "[366s]") {
			t.Errorf("rate window does not span the step: %v", q.queries)
		}
	}
}

func TestAlign(t *testing.T) {
	at := func(s string) time.Time { v, _ := time.Parse(time.DateTime, "2026-12-23 "+s); return v }
	for _, tc := range []struct {
		start, end string
		step       time.Duration
		want       string
	}{
		{"11:53:01", "12:53:01", time.Minute, "11:54:00"},
		{"11:53:00", "12:53:00", time.Minute, "11:53:00"},
		{"11:53:01", "11:53:30", time.Minute, "11:53:00"}, // the next would pass end
	} {
		if got := Align(at(tc.start), at(tc.end), tc.step); !got.Equal(at(tc.want)) {
			t.Errorf("Align(%s, %s, %s) = %s", tc.start, tc.end, tc.step, got.Format(time.TimeOnly))
		}
	}
}

// An alert's ID is stable and names its datasource; Merge takes an alert
// two datasources share once.
func TestAlertIDsAndMerge(t *testing.T) {
	ds1, ds2 := uuid.New(), uuid.New()
	l := map[string]string{"alertname": "Down", "severity": "critical", "instance": "a:9100"}
	if AlertID(ds1, l) != AlertID(ds1, map[string]string{"instance": "a:9100", "severity": "critical", "alertname": "Down"}) ||
		AlertID(ds1, l) == AlertID(ds2, l) || len(AlertID(ds1, l)) != 16 {
		t.Fatalf("ids %s %s", AlertID(ds1, l), AlertID(ds2, l))
	}
	res := map[string][]promql.Sample{"alerts": {{Labels: map[string]string{"__name__": "ALERTS", "alertstate": "firing",
		"alertname": "Down", "severity": "critical", "instance": "a:9100"}, Value: 1}}}
	a := decode(res, nil, Source{ds1, "one"}, time.Now())
	b := decode(res, nil, Source{ds2, "two"}, time.Now())
	if a.Alerts[0].ActiveSince != nil || a.Alerts[0].ID != AlertID(ds1, l) {
		t.Fatalf("decoded %+v", a.Alerts[0])
	}
	for _, m := range []Snapshot{Merge(a, b), Merge(b, a)} {
		want := min(a.Alerts[0].ID, b.Alerts[0].ID)
		if len(m.Alerts) != 1 || m.Alerts[0].ID != want {
			t.Errorf("merged %+v", m.Alerts)
		}
	}
}

// Annotations match by labels, exactly or, when one side carries extra
// labels, by the one alert that contains or is contained by the other.
func TestAnnotations(t *testing.T) {
	a := Alert{Name: "Down", Labels: map[string]string{"alertname": "Down", "instance": "a:9100"}}
	other := promql.ActiveAlert{Labels: map[string]string{"alertname": "Down", "instance": "b:9100"}, Annotations: map[string]string{"summary": "b"}}
	exact := promql.ActiveAlert{Labels: map[string]string{"alertname": "Down", "instance": "a:9100"}, Annotations: map[string]string{"summary": "a"}}
	extra := promql.ActiveAlert{Labels: map[string]string{"alertname": "Down", "instance": "a:9100", "cluster": "x"}, Annotations: map[string]string{"summary": "x"}}
	for _, tc := range []struct {
		list []promql.ActiveAlert
		want string
	}{
		{[]promql.ActiveAlert{other, exact, extra}, "a"},
		{[]promql.ActiveAlert{other, extra}, "x"},
		{[]promql.ActiveAlert{other}, ""},
	} {
		ann, ok := Annotations(a, tc.list)
		if ok != (tc.want != "") || ann["summary"] != tc.want {
			t.Errorf("%v: %v %v", tc.list, ann, ok)
		}
	}
}
