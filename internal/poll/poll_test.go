package poll

import (
	"testing"

	"github.com/google/uuid"

	"github.com/priyashpatil/arcflow/internal/topology"
	"github.com/priyashpatil/arcflow/internal/topology/store"
	"github.com/priyashpatil/arcflow/internal/view"
)

func TestKeepSeries(t *testing.T) {
	quiet, busy, gone := uuid.New(), uuid.New(), uuid.New()
	link := func(edge uuid.UUID, host string) store.Link {
		return store.Link{EdgeID: edge, Conn: topology.Conn{Host: host}}
	}
	r := &runner{series: map[uuid.UUID][]store.Link{}}
	r.keep([]store.Link{link(quiet, "web-1"), link(busy, "web-1"), link(gone, "db-1")}, nil)

	// web-1 stops counting quiet; gone leaves the graph; busy moves to web-2.
	g := &view.Graph{EdgeByID: map[uuid.UUID]*view.GEdge{quiet: {}, busy: {}}}
	r.keep([]store.Link{link(busy, "web-2")}, g)

	for _, c := range []struct {
		edge uuid.UUID
		want string
	}{{quiet, "web-1"}, {busy, "web-2"}, {gone, ""}} {
		got := ""
		if ls := r.series[c.edge]; len(ls) == 1 {
			got = ls[0].Conn.Host
		} else if len(ls) > 1 {
			t.Fatalf("edge has %d links, want at most 1", len(ls))
		}
		if got != c.want {
			t.Errorf("series host %q, want %q", got, c.want)
		}
	}
}
