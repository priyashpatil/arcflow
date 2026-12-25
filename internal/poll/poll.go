// Package poll runs one scheduler per datasource: structure polls that
// write the topology, and live polls whose traffic, scrape health, and
// alerts stay in memory. It publishes the merged state to the live hub and
// answers replay queries.
package poll

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/priyashpatil/arcflow/internal/db"
	"github.com/priyashpatil/arcflow/internal/live"
	"github.com/priyashpatil/arcflow/internal/promql"
	"github.com/priyashpatil/arcflow/internal/secrets"
	"github.com/priyashpatil/arcflow/internal/topology"
	"github.com/priyashpatil/arcflow/internal/topology/store"
	"github.com/priyashpatil/arcflow/internal/view"
)

// State is what the hub publishes: the stored graph and its health.
type State struct {
	Graph  *view.Graph
	Health *view.Health
	// Warming is set until every datasource has a first live snapshot or
	// an error, as after the server starts.
	Warming bool
}

// Status is one datasource's poll health, kept in memory.
type Status struct {
	LastSuccess  *time.Time `json:"last_success"`
	LastError    *string    `json:"last_error"`
	LastErrorAt  *time.Time `json:"last_error_at"`
	Hosts        int        `json:"hosts"`
	Workloads    int        `json:"workloads"`
	Connections  int        `json:"connections"`
	SkippedHosts []string   `json:"skipped_hosts" doc:"Hosts whose exporter contract version this server cannot read"`
}

// Config holds the poll settings that come from the environment.
type Config struct {
	StructureEvery time.Duration
	ArchiveAfter   time.Duration
	RetireAfter    time.Duration // stale hosts unseen this long stop counting toward their parents
}

// Manager owns the per-datasource runners.
type Manager struct {
	q       *db.Queries
	store   *store.Store
	secrets *secrets.Store
	cfg     Config
	log     *slog.Logger
	Hub     *live.Hub[State]

	syncMu   sync.Mutex // one Sync at a time
	reloadMu sync.Mutex // one Reload at a time, so the newest load wins
	mu       sync.Mutex // guards runners and graph
	runners  map[uuid.UUID]*runner
	graph    *view.Graph
}

type runner struct {
	ds   db.Datasource
	stop context.CancelFunc
	done chan struct{}

	mu     sync.Mutex
	client *promql.Client // nil until its settings load
	links  []store.Link
	series map[uuid.UUID][]store.Link // edge -> the links last resolved for it
	snap   *live.Snapshot
	seen   map[string]time.Time // host key -> last live poll that reported it
	status Status
}

// New returns a manager; Run starts it.
func New(q *db.Queries, st *store.Store, sec *secrets.Store, cfg Config, log *slog.Logger) *Manager {
	return &Manager{q: q, store: st, secrets: sec, cfg: cfg, log: log, Hub: live.NewHub[State](), runners: map[uuid.UUID]*runner{}}
}

// Run loads the graph, starts a runner per enabled datasource, and blocks
// until ctx ends.
func (m *Manager) Run(ctx context.Context) {
	// The runners start first, so the first map published shows them warming.
	if err := m.Sync(ctx); err != nil {
		m.log.Error("load datasources", "err", err)
	}
	if err := m.Reload(ctx); err != nil {
		m.log.Error("load topology", "err", err)
	}
	<-ctx.Done()
	m.mu.Lock()
	for id, r := range m.runners {
		r.stop()
		<-r.done
		delete(m.runners, id)
	}
	m.mu.Unlock()
}

// Ready reports whether the graph has loaded.
func (m *Manager) Ready() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.graph != nil
}

// Sync starts, restarts, and stops runners to match the datasources table.
func (m *Manager) Sync(ctx context.Context) error {
	m.syncMu.Lock()
	defer m.syncMu.Unlock()
	all, err := m.q.AllDatasources(ctx)
	if err != nil {
		return err
	}
	want := map[uuid.UUID]db.Datasource{}
	for _, ds := range all {
		if ds.Enabled {
			want[ds.ID] = ds
		}
	}
	m.mu.Lock()
	var stopped []*runner
	for id, r := range m.runners {
		if ds, ok := want[id]; !ok || !ds.UpdatedAt.Equal(r.ds.UpdatedAt) {
			r.stop()
			stopped = append(stopped, r)
			delete(m.runners, id)
		}
	}
	m.mu.Unlock()
	for _, r := range stopped {
		<-r.done
	}
	for id, ds := range want {
		m.mu.Lock()
		_, running := m.runners[id]
		m.mu.Unlock()
		if running {
			continue
		}
		r := &runner{ds: ds, done: make(chan struct{}), seen: map[string]time.Time{}, series: map[uuid.UUID][]store.Link{}}
		rctx, cancel := context.WithCancel(context.WithoutCancel(ctx))
		r.stop = cancel
		go m.run(rctx, r)
		m.mu.Lock()
		m.runners[id] = r
		m.mu.Unlock()
	}
	m.publish()
	return nil
}

// ClientConfig builds a datasource's client settings, decrypting its
// secrets in memory.
func (m *Manager) ClientConfig(ctx context.Context, ds db.Datasource) (promql.Config, error) {
	cfg := promql.Config{URL: ds.Url, TLSSkipVerify: ds.TlsSkipVerify, Selector: ds.Selector}
	if ds.AlertSelector != nil {
		cfg.AlertSelector = *ds.AlertSelector
	}
	if ds.AlertsUrl != nil {
		cfg.AlertsURL = *ds.AlertsUrl
	}
	if err := json.Unmarshal(ds.Headers, &cfg.Headers); err != nil && len(ds.Headers) > 0 {
		return cfg, fmt.Errorf("headers: %w", err)
	}
	if ds.TlsCaPem != nil {
		cfg.TLSCAPEM = *ds.TlsCaPem
	}
	if ds.TlsClientCertPem != nil {
		cfg.TLSClientCertPEM = *ds.TlsClientCertPem
	}
	open := func(id uuid.NullUUID) (string, error) {
		if !id.Valid {
			return "", nil
		}
		sec, err := m.q.GetSecret(ctx, id.UUID)
		if err != nil {
			return "", fmt.Errorf("read secret: %w", err)
		}
		pt, err := m.secrets.Open(ctx, sec)
		return string(pt), err
	}
	secret, err := open(ds.AuthSecretID)
	if err != nil {
		return cfg, err
	}
	switch ds.AuthType {
	case "basic":
		cfg.Username, cfg.Password = *ds.BasicUsername, secret
	case "bearer":
		cfg.BearerToken = secret
	}
	cfg.TLSClientKeyPEM, err = open(ds.TlsClientKeySecretID)
	return cfg, err
}

// Status returns a datasource's poll status, if it has a runner.
func (m *Manager) Status(id uuid.UUID) (Status, bool) {
	m.mu.Lock()
	r := m.runners[id]
	m.mu.Unlock()
	if r == nil {
		return Status{}, false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.status, true
}

// connect builds the runner's client, retrying with backoff while its
// settings cannot load, such as when the key provider is not up yet.
func (m *Manager) connect(ctx context.Context, r *runner) bool {
	for wait := time.Second; ; wait = min(2*wait, time.Minute) {
		cfg, err := m.ClientConfig(ctx, r.ds)
		var c *promql.Client
		if err == nil {
			c, err = promql.New(cfg)
		}
		if err == nil {
			r.mu.Lock()
			r.client = c
			r.mu.Unlock()
			return true
		}
		r.fail(err)
		m.log.Error("datasource settings", "datasource", r.ds.Name, "err", err, "retry_in", wait)
		select {
		case <-ctx.Done():
			return false
		case <-time.After(wait):
		}
	}
}

func (m *Manager) run(ctx context.Context, r *runner) {
	defer close(r.done)
	if !m.connect(ctx, r) {
		return
	}
	interval := time.Duration(r.ds.PollIntervalSeconds) * time.Second
	structure := time.NewTicker(m.cfg.StructureEvery)
	defer structure.Stop()
	liveTick := time.NewTicker(interval)
	defer liveTick.Stop()
	m.structure(ctx, r)
	m.live(ctx, r, interval)
	for {
		select {
		case <-ctx.Done():
			return
		case <-structure.C:
			m.structure(ctx, r)
		case <-liveTick.C:
			m.live(ctx, r, interval)
		}
	}
}

func (m *Manager) structure(ctx context.Context, r *runner) {
	t := time.Now()
	st, err := topology.Poll(ctx, r.client, t)
	if err != nil {
		r.fail(err)
		return
	}
	links, err := m.store.Apply(ctx, st, t)
	if err != nil {
		if ctx.Err() == nil {
			r.fail(fmt.Errorf("write topology: %w", err))
		}
		return
	}
	r.mu.Lock()
	r.links = links
	r.status.Hosts, r.status.Workloads, r.status.Connections = len(st.Hosts), len(st.Workloads), len(st.Conns)
	r.status.SkippedHosts = append([]string{}, st.Skipped...)
	r.mu.Unlock()
	if err := m.Reload(ctx); err != nil && ctx.Err() == nil {
		m.log.Error("load topology", "err", err)
	}
	m.mu.Lock()
	g := m.graph
	m.mu.Unlock()
	r.mu.Lock()
	r.keep(links, g)
	r.mu.Unlock()
}

// keep records each edge's newest links and forgets edges that left the
// graph. A link's series resolve only while the host that counts it
// reports, so an edge whose counting host went quiet keeps the links last
// resolved for it, and its traffic history stays visible.
func (r *runner) keep(links []store.Link, g *view.Graph) {
	fresh := map[uuid.UUID][]store.Link{}
	for _, l := range links {
		fresh[l.EdgeID] = append(fresh[l.EdgeID], l)
	}
	for id := range r.series {
		if g == nil || g.EdgeByID[id] == nil {
			delete(r.series, id)
		}
	}
	maps.Copy(r.series, fresh)
}

func (m *Manager) live(ctx context.Context, r *runner, interval time.Duration) {
	t := time.Now()
	r.mu.Lock()
	links := r.links
	r.mu.Unlock()
	snap, err := live.Poll(ctx, r.client, r.source(), links, t)
	if err != nil {
		r.fail(err) // keeps the last snapshot; its hosts age out below
	}
	r.mu.Lock()
	if err == nil {
		for h := range snap.Hosts {
			r.seen[h] = t
		}
		r.snap = &snap
		r.status.LastSuccess = &t
	}
	// A host is stale after 3 live polls without data.
	if r.snap != nil {
		hosts := map[string]bool{}
		for h, at := range r.seen {
			if t.Sub(at) < 3*interval {
				hosts[h] = true
			}
		}
		r.snap.Hosts = hosts
	}
	r.mu.Unlock()
	m.publish()
}

func (r *runner) source() live.Source { return live.Source{ID: r.ds.ID, Name: r.ds.Name} }

func (r *runner) fail(err error) {
	if errors.Is(err, context.Canceled) {
		return
	}
	now, msg := time.Now(), err.Error()
	r.mu.Lock()
	r.status.LastError, r.status.LastErrorAt = &msg, &now
	r.mu.Unlock()
}

// Reload rereads the stored graph (after a structure poll or an override
// change) and publishes.
func (m *Manager) Reload(ctx context.Context) error {
	m.reloadMu.Lock()
	defer m.reloadMu.Unlock()
	g, err := view.Load(ctx, m.q, time.Now(), m.cfg.ArchiveAfter)
	if err != nil {
		return err
	}
	m.mu.Lock()
	m.graph = g
	m.mu.Unlock()
	m.publish()
	return nil
}

func (m *Manager) publish() {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.graph == nil {
		return
	}
	var snaps []live.Snapshot
	warming := false
	for _, r := range m.runners {
		r.mu.Lock()
		if r.snap != nil {
			snaps = append(snaps, *r.snap)
		}
		warming = warming || r.snap == nil && r.status.LastError == nil
		r.mu.Unlock()
	}
	m.Hub.Publish(State{Graph: m.graph, Health: view.Evaluate(m.graph, live.Merge(snaps...), m.cfg.RetireAfter), Warming: warming})
}

// Clients returns the running datasources' clients.
func (m *Manager) Clients() []*promql.Client {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []*promql.Client
	for _, r := range m.runners {
		r.mu.Lock()
		if r.client != nil {
			out = append(out, r.client)
		}
		r.mu.Unlock()
	}
	return out
}

type source struct {
	live.Source
	client *promql.Client
}

// sources returns the running datasources with their clients.
func (m *Manager) sources() []source {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []source
	for _, r := range m.runners {
		r.mu.Lock()
		if r.client != nil {
			out = append(out, source{r.source(), r.client})
		}
		r.mu.Unlock()
	}
	return out
}

// Alert returns a firing alert by ID, as of its datasource's last live
// poll, and that datasource's client.
func (m *Manager) Alert(id string) (live.Alert, *promql.Client, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, r := range m.runners {
		r.mu.Lock()
		if r.snap != nil && r.client != nil {
			for _, a := range r.snap.Alerts {
				if a.ID == id {
					r.mu.Unlock()
					return a, r.client, true
				}
			}
		}
		r.mu.Unlock()
	}
	return live.Alert{}, nil, false
}

// Firing returns each datasource's firing alerts, as of its last live poll,
// with its client.
func (m *Manager) Firing() []Firing {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []Firing
	for _, r := range m.runners {
		r.mu.Lock()
		if r.snap != nil && r.client != nil && len(r.snap.Alerts) > 0 {
			out = append(out, Firing{Alerts: r.snap.Alerts, Client: r.client})
		}
		r.mu.Unlock()
	}
	return out
}

// Firing is one datasource's firing alerts and its client.
type Firing struct {
	Alerts []live.Alert
	Client *promql.Client
}

// LinksOf returns the connection series that carry an edge, as last
// resolved.
func (m *Manager) LinksOf(edge uuid.UUID) []store.Link {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []store.Link
	for _, r := range m.runners {
		r.mu.Lock()
		out = append(out, r.series[edge]...)
		r.mu.Unlock()
	}
	return out
}

// At returns the stored graph and health as they were at t: structure from
// the rows seen within ArchiveAfter before t, as the live map has, presence, traffic, and alerts from instant
// queries at t.
func (m *Manager) At(ctx context.Context, t time.Time) (State, error) {
	g, err := view.Load(ctx, m.q, t, m.cfg.ArchiveAfter)
	if err != nil {
		return State{}, err
	}
	var snaps []live.Snapshot
	for _, src := range m.sources() {
		links, err := m.pastLinks(ctx, src.client, t)
		if err != nil {
			return State{}, err
		}
		s, err := live.Poll(ctx, src.client, src.Source, links, t)
		if err != nil {
			return State{}, err
		}
		snaps = append(snaps, s)
	}
	return State{Graph: g, Health: view.Evaluate(g, live.Merge(snaps...), m.cfg.RetireAfter)}, nil
}

// MaxFramePoints caps a replay's connection series times frames.
const MaxFramePoints = 200_000

// ErrTooLarge means a replay window needs too many points.
var ErrTooLarge = errors.New("replay window too large")

// Frames returns the graph over [from, to] and one health per step.
func (m *Manager) Frames(ctx context.Context, from, to time.Time, step time.Duration) (*view.Graph, []*view.Health, error) {
	g, err := view.Load(ctx, m.q, to, to.Sub(from)+m.cfg.ArchiveAfter)
	if err != nil {
		return nil, nil, err
	}
	start := live.Align(from, to, step)
	frames := int(to.Sub(start)/step) + 1
	var perSource [][]live.Snapshot
	for _, src := range m.sources() {
		links, err := m.pastLinks(ctx, src.client, from, to)
		if err != nil {
			return nil, nil, err
		}
		if len(links)*frames > MaxFramePoints {
			return nil, nil, ErrTooLarge
		}
		snaps, err := live.PollRange(ctx, src.client, src.Source, links, start, to, step)
		if err != nil {
			return nil, nil, err
		}
		perSource = append(perSource, snaps)
	}
	out := make([]*view.Health, frames)
	for i := range out {
		var at []live.Snapshot
		for _, s := range perSource {
			if i < len(s) {
				at = append(at, s[i])
			}
		}
		merged := live.Merge(at...)
		merged.At = start.Add(time.Duration(i) * step)
		out[i] = view.Evaluate(g, merged, m.cfg.RetireAfter)
	}
	return g, out, nil
}

// pastLinks resolves the connection series seen at the given times to the
// stored edges, without writing.
func (m *Manager) pastLinks(ctx context.Context, c *promql.Client, times ...time.Time) ([]store.Link, error) {
	var conns []topology.Conn
	seen := map[topology.Conn]bool{}
	for _, t := range times {
		st, err := topology.Poll(ctx, c, t)
		if err != nil {
			return nil, err
		}
		for _, cn := range st.Conns {
			if !seen[cn] {
				seen[cn] = true
				conns = append(conns, cn)
			}
		}
	}
	return m.store.Resolve(ctx, conns)
}

// IsNotFound reports a missing row.
func IsNotFound(err error) bool { return errors.Is(err, pgx.ErrNoRows) }
