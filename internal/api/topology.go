package api

import (
	"cmp"
	"context"
	"errors"
	"net/http"
	"strconv"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"github.com/danielgtaylor/huma/v2/sse"
	"github.com/google/uuid"

	"github.com/priyashpatil/arcflow/internal/auth"
	"github.com/priyashpatil/arcflow/internal/poll"
	"github.com/priyashpatil/arcflow/internal/view"
)

// TopologyQuery picks one view: a lens, a parent, a depth, and nodes to
// open in place.
type TopologyQuery struct {
	Lens   string   `query:"lens" enum:"service,host,architecture" default:"service" doc:"architecture: a network's services in columns by role, one link per pair"`
	Parent string   `query:"parent" format:"uuid" doc:"Stored node whose children to show; omitted means the networks"`
	Depth  int      `query:"depth" minimum:"1" maximum:"3" default:"1"`
	Expand []string `query:"expand" maxItems:"100" doc:"Stored nodes to open in place as well, where they fit; unknown ones are ignored"`
}

type topologyInput struct {
	TopologyQuery
	At     time.Time `query:"at" doc:"A past moment, for the map as it was then"`
	Format string    `query:"format" enum:"json,text" default:"json" doc:"text: an indented outline, for agents"`
}

type topologyOutput struct {
	ContentType string `header:"Content-Type"`
	Body        *view.Topology
}

type framesInput struct {
	TopologyQuery
	From time.Time `query:"from" required:"true"`
	To   time.Time `query:"to" required:"true"`
	Step int       `query:"step" minimum:"1" maximum:"86400" doc:"Seconds between frames; by default a round step giving at least 60 frames"`
}

// Frames is a replay: the map's structure over the window, and per frame the
// status and traffic of its nodes and edges.
type Frames struct {
	Topology *view.Topology `json:"topology"`
	Frames   []Frame        `json:"frames"`
}

// Frame is the live state at one moment.
type Frame struct {
	At      time.Time       `json:"at"`
	HasData bool            `json:"has_data" doc:"An exporter reported at this moment; false when none did, such as before the first sample"`
	Nodes   []FrameNode     `json:"nodes"`
	Edges   []FrameEdge     `json:"edges"`
	Alerts  []view.MapAlert `json:"alerts"`
}

// FrameNode is a node's status in one frame, by view ID.
type FrameNode struct {
	ID     string `json:"id"`
	Status string `json:"status" enum:"healthy,degraded,down,stale"`
}

// FrameEdge is an edge's traffic in one frame, by view ID.
type FrameEdge struct {
	ID          string  `json:"id"`
	RateBps     float64 `json:"rate_bps"`
	Connections int     `json:"connections"`
	Status      string  `json:"status" enum:"healthy,stale"`
	HasData     bool    `json:"has_data" doc:"The exporter that counts this link's traffic reported at this moment"`
}

// Heartbeat keeps an event stream open and repeats the last revision sent.
type Heartbeat struct {
	Revision int64 `json:"revision"`
}

// MaxFrames caps a replay's frame count.
const MaxFrames = 300

func (s *Server) request(q TopologyQuery) (view.Request, error) {
	r := view.Request{Lens: q.Lens, Depth: q.Depth, DefaultDirection: s.cfg.DefaultDirection, IconBase: s.cfg.IconBase,
		Plumbing: s.cfg.Plumbing}
	if q.Parent != "" {
		id, err := uuid.Parse(q.Parent)
		if err != nil {
			return r, huma.Error404NotFound("no such parent node")
		}
		r.Parent = id
	}
	for _, s := range q.Expand {
		if id, err := uuid.Parse(s); err == nil {
			r.Expand = append(r.Expand, id)
		}
	}
	return r, nil
}

func build(st poll.State, req view.Request, rev int64) (*view.Topology, error) {
	if st.Graph == nil {
		return nil, huma.Error503ServiceUnavailable("topology not loaded yet")
	}
	t, err := view.Build(st.Graph, st.Health, req)
	if errors.Is(err, view.ErrNotFound) {
		return nil, huma.Error404NotFound("no such parent node")
	}
	if err != nil {
		return nil, huma.Error400BadRequest(err.Error())
	}
	t.Revision, t.Warming = rev, st.Warming
	return t, nil
}

// datasourceErr logs a metrics database failure and answers without its
// detail, which names the datasource's address.
func (s *Server) datasourceErr(err error) error {
	s.log.Warn("metrics database query", "err", err)
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return huma.Error504GatewayTimeout("metrics database timed out")
	}
	return huma.Error502BadGateway("metrics database query failed")
}

func (s *Server) registerTopology() {
	huma.Register(s.api, op(http.MethodGet, "/topology", "getTopology", auth.Viewer,
		"The map under a node", 400, 404, 429, 502, 503),
		func(ctx context.Context, in *topologyInput) (*topologyOutput, error) {
			req, err := s.request(in.TopologyQuery)
			if err != nil {
				return nil, err
			}
			st, rev := s.polls.Hub.Current()
			if in.At.After(time.Now()) {
				return nil, huma.Error400BadRequest("at must not be in the future")
			}
			if !in.At.IsZero() && in.At.Before(time.Now().Add(-s.cfg.Retention)) {
				return nil, huma.Error400BadRequest("at is older than the retention period")
			}
			if !in.At.IsZero() {
				release, err := s.querySlot()
				if err != nil {
					return nil, err
				}
				defer release()
				if st, err = s.polls.At(ctx, in.At); err != nil {
					return nil, s.datasourceErr(err)
				}
			}
			t, err := build(st, req, rev)
			if err != nil {
				return nil, err
			}
			out := &topologyOutput{Body: t}
			if in.Format == "text" {
				out.ContentType = "text/plain"
			}
			return out, nil
		})

	s.api.OpenAPI().Paths[Prefix+"/topology"].Get.Responses["200"].Content["text/plain"] = &huma.MediaType{
		Schema: &huma.Schema{Type: huma.TypeString, Description: "The view as an indented outline (format=text)"},
	}

	events := op(http.MethodGet, "/topology/events", "streamTopology", auth.Viewer,
		"Live events: a snapshot, then patches", 404, 429, 503)
	// A stream cannot answer with a problem once it starts, so the first
	// view and the stream limits are checked before it does. Malformed
	// queries fall through to input validation.
	events.Middlewares = huma.Middlewares{func(ctx huma.Context, next func(huma.Context)) {
		q := TopologyQuery{Lens: cmp.Or(ctx.Query("lens"), "service"), Parent: ctx.Query("parent"), Depth: 1}
		if d := ctx.Query("depth"); d != "" {
			q.Depth, _ = strconv.Atoi(d)
		}
		if _, err := uuid.Parse(q.Parent); (q.Parent == "" || err == nil) && q.Depth >= 1 && q.Depth <= 3 && (q.Lens == "service" || q.Lens == "host" || q.Lens == "architecture") {
			req, _ := s.request(q)
			st, rev := s.polls.Hub.Current()
			if _, err := build(st, req, rev); err != nil {
				var se huma.StatusError
				errors.As(err, &se)
				_ = huma.WriteErr(s.api, ctx, se.GetStatus(), se.Error())
				return
			}
		}
		release, err := s.streams.take(principal(ctx.Context()).Subject)
		if err != nil {
			_ = huma.WriteErr(s.api, ctx, http.StatusTooManyRequests, err.Error())
			return
		}
		defer release()
		next(ctx)
	}}
	sse.Register(s.api, events,
		map[string]any{"snapshot": view.Topology{}, "patch": view.Patch{}, "heartbeat": Heartbeat{}},
		func(ctx context.Context, in *TopologyQuery, send sse.Sender) {
			req, err := s.request(*in)
			if err != nil {
				return
			}
			notify, cancel := s.polls.Hub.Subscribe()
			defer cancel()
			expiry := time.NewTimer(time.Until(principal(ctx).Expiry))
			defer expiry.Stop()
			heartbeat := time.NewTicker(15 * time.Second)
			defer heartbeat.Stop()

			st, rev := s.polls.Hub.Current()
			last, err := build(st, req, rev)
			if err != nil || send.Data(last) != nil {
				return
			}
			for {
				select {
				case <-ctx.Done():
					return
				case <-expiry.C:
					return // the client reconnects with a fresh token
				case <-heartbeat.C:
					if send.Data(Heartbeat{Revision: last.Revision}) != nil {
						return
					}
				case <-notify:
					st, rev := s.polls.Hub.Current()
					cur, err := build(st, req, rev)
					if err != nil {
						return // the parent left the map
					}
					p, ok, empty := view.Diff(last, cur)
					switch {
					case !ok:
						err = send.Data(cur)
					case empty:
						continue
					default:
						p.Revision, p.PreviousRevision = cur.Revision, last.Revision
						err = send.Data(p)
					}
					if err != nil {
						return
					}
					last = cur
				}
			}
		})

	huma.Register(s.api, op(http.MethodGet, "/topology/frames", "getTopologyFrames", auth.Viewer,
		"Past snapshots over a window", 400, 404, 422, 429, 502, 503),
		func(ctx context.Context, in *framesInput) (*struct{ Body Frames }, error) {
			req, err := s.request(in.TopologyQuery)
			if err != nil {
				return nil, err
			}
			from, to := in.From.Truncate(time.Second), in.To.Truncate(time.Second)
			if !to.After(from) {
				return nil, huma.Error400BadRequest("to must be after from")
			}
			if from.Before(time.Now().Add(-s.cfg.Retention)) || to.Sub(from) > s.cfg.Retention {
				return nil, huma.Error400BadRequest("from is older than the retention period, or the window is longer than it")
			}
			step := time.Duration(in.Step) * time.Second
			if step == 0 {
				step = roundStep(to.Sub(from) / 59)
			}
			if int(to.Sub(from)/step)+1 > MaxFrames {
				return nil, huma.Error422UnprocessableEntity("more than 300 frames; ask for a smaller window or a larger step")
			}
			release, err := s.querySlot()
			if err != nil {
				return nil, err
			}
			defer release()
			g, healths, err := s.polls.Frames(ctx, from, to, step)
			if errors.Is(err, poll.ErrTooLarge) {
				return nil, huma.Error422UnprocessableEntity("too many series for this window; ask for a smaller window or a deeper parent")
			}
			if err != nil {
				return nil, s.datasourceErr(err)
			}
			out := &struct{ Body Frames }{}
			for i, h := range healths {
				t, err := build(poll.State{Graph: g, Health: h}, req, 0)
				if err != nil {
					return nil, err
				}
				f := Frame{At: h.Live.At, HasData: len(h.Live.Hosts) > 0, Nodes: make([]FrameNode, 0, len(t.Nodes)), Edges: make([]FrameEdge, 0, len(t.Edges)), Alerts: t.Alerts}
				for _, n := range t.Nodes {
					f.Nodes = append(f.Nodes, FrameNode{ID: n.ID, Status: n.Status})
				}
				for _, e := range t.Edges {
					f.Edges = append(f.Edges, FrameEdge{ID: e.ID, RateBps: e.RateBps, Connections: e.Connections, Status: e.Status, HasData: e.Reported})
				}
				out.Body.Frames = append(out.Body.Frames, f)
				if i == len(healths)-1 {
					out.Body.Topology = t
				}
			}
			return out, nil
		})
}

// roundSteps divide a minute, an hour, or a day, so a window ending on a
// whole minute has a frame at its end at the short steps. Each is at most
// five times the next, so a default stays under 300 frames.
var roundSteps = []time.Duration{
	24 * time.Hour, 6 * time.Hour, 2 * time.Hour, time.Hour, 30 * time.Minute, 15 * time.Minute, 10 * time.Minute, 5 * time.Minute, time.Minute,
	30 * time.Second, 15 * time.Second, 10 * time.Second, 5 * time.Second,
}

// roundStep is the largest round step no longer than d, at least a second.
func roundStep(d time.Duration) time.Duration {
	for _, s := range roundSteps {
		if s <= d {
			return s
		}
	}
	return time.Second
}
