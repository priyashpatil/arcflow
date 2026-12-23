package topology

import (
	"context"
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
