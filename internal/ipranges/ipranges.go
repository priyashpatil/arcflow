// Package ipranges names public addresses by the provider whose published
// IP ranges hold them, such as "AWS S3 ap-south-1". The ranges come from
// the providers' own files, downloaded daily or read from a directory.
package ipranges

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// Range is what a published range says about its addresses. Service and
// Region are empty when the file doesn't say. Likely marks a network that
// no range holds but that holds ranges of only this provider, such as a /24
// around GitHub's single-address ranges.
type Range struct {
	Provider, Service, Region string
	Likely                    bool
}

// Label is the range as a node name: provider, service, and region.
func (r Range) Label() string {
	l := strings.Join(strings.Fields(r.Provider+" "+r.Service+" "+r.Region), " ")
	if r.Likely {
		l = "Likely " + l
	}
	return l
}

// score orders ranges of the same size: one naming a service says more than
// one naming only a region.
func (r Range) score() int {
	s := 0
	if r.Service != "" {
		s += 2
	}
	if r.Region != "" {
		s++
	}
	return s
}

// Table finds the published range holding an address.
type Table struct {
	byBits [129]map[netip.Prefix]Range
	// inside is what the ranges within each /24 (IPv4) or /48 (IPv6) share,
	// for the networks an exporter keeps; mixed marks one whose ranges are
	// from more than one provider.
	inside map[netip.Prefix]Range
	mixed  map[netip.Prefix]bool
	n      int
}

// peerBits is the network size of a peer kept by --peer.public-prefixes.
func peerBits(a netip.Addr) int {
	if a.Is4() {
		return 24
	}
	return 48
}

// add records a range. Of two for the same prefix, the more specific wins;
// two equally specific ones from one provider that disagree keep only what
// they share, and between providers the first added stays.
func (t *Table) add(p netip.Prefix, r Range) {
	p = p.Masked()
	if b := peerBits(p.Addr()); p.Bits() > b {
		t.addInside(netip.PrefixFrom(p.Addr(), b).Masked(), r)
	}
	m := t.byBits[p.Bits()]
	if m == nil {
		m = map[netip.Prefix]Range{}
		t.byBits[p.Bits()] = m
	}
	old, ok := m[p]
	switch {
	case !ok:
		t.n++
		m[p] = r
	case r.score() > old.score():
		m[p] = r
	case r.score() == old.score() && r != old && r.Provider == old.Provider:
		both := Range{Provider: r.Provider}
		if r.Region == old.Region {
			both.Region = r.Region
		}
		m[p] = both
	}
}

func (t *Table) addInside(n netip.Prefix, r Range) {
	if t.inside == nil {
		t.inside, t.mixed = map[netip.Prefix]Range{}, map[netip.Prefix]bool{}
	}
	old, ok := t.inside[n]
	switch {
	case t.mixed[n]:
	case !ok:
		t.inside[n] = r
	case old.Provider != r.Provider:
		t.mixed[n] = true
		delete(t.inside, n)
	default:
		if old.Service != r.Service {
			old.Service = ""
		}
		if old.Region != r.Region {
			old.Region = ""
		}
		t.inside[n] = old
	}
}

// Len is the number of prefixes in the table.
func (t *Table) Len() int { return t.n }

// Lookup returns the most specific range holding peer, an address or a
// network such as 52.219.4.0/24. A network matches a range that holds all of
// it, else, when it is a /24 or /48, a Likely range from the one provider
// whose ranges it holds.
func (t *Table) Lookup(peer string) (Range, bool) {
	var p netip.Prefix
	if a, err := netip.ParseAddr(peer); err == nil {
		a = a.Unmap()
		p = netip.PrefixFrom(a, a.BitLen())
	} else if p, err = netip.ParsePrefix(peer); err != nil {
		return Range{}, false
	}
	for bits := p.Bits(); bits >= 0; bits-- {
		if m := t.byBits[bits]; m != nil {
			if r, ok := m[netip.PrefixFrom(p.Addr(), bits).Masked()]; ok {
				return r, true
			}
		}
	}
	if p.Bits() == peerBits(p.Addr()) && p.Bits() < p.Addr().BitLen() {
		if r, ok := t.inside[p.Masked()]; ok {
			r.Likely = true
			return r, true
		}
	}
	return Range{}, false
}

// Config sets where ranges come from. With neither Download nor Dir there
// are none.
type Config struct {
	Download bool          // fetch each provider's file from its URL
	Dir      string        // files by source name, used over downloads; also caches downloads
	Every    time.Duration // how often to reload; 24 h
	Client   *http.Client
	Log      *slog.Logger
}

// Ranges holds the current table. Nothing is read until the first Ensure,
// so an install whose exporters keep no public addresses fetches nothing.
type Ranges struct {
	cfg    Config
	mu     sync.Mutex // one load at a time
	cur    atomic.Pointer[Table]
	last   map[string][]entry // the last good ranges per source
	failed atomic.Bool        // a source failed in the last load
}

type entry struct {
	p netip.Prefix
	r Range
}

const (
	maxFile = 32 << 20 // one range file; the largest, AWS's, is about 3 MB
	// firstLoad bounds the load a structure poll waits for.
	firstLoad = 20 * time.Second
	// retryAfter is how soon a failed source is tried again.
	retryAfter = time.Hour
)

// New returns ranges, or nil when there is nowhere to read them from.
func New(cfg Config) *Ranges {
	if !cfg.Download && cfg.Dir == "" {
		return nil
	}
	if cfg.Every == 0 {
		cfg.Every = 24 * time.Hour
	}
	if cfg.Client == nil {
		cfg.Client = &http.Client{Timeout: 15 * time.Second}
	}
	if cfg.Log == nil {
		cfg.Log = slog.New(slog.DiscardHandler)
	}
	return &Ranges{cfg: cfg, last: map[string][]entry{}}
}

// Lookup returns the range holding peer in the current table; nil ranges
// hold nothing.
func (r *Ranges) Lookup(peer string) (Range, bool) {
	if r == nil {
		return Range{}, false
	}
	t := r.cur.Load()
	if t == nil {
		return Range{}, false
	}
	return t.Lookup(peer)
}

// Ensure loads the ranges once, waiting at most firstLoad, so the first
// poll that needs them names peers as later polls will.
func (r *Ranges) Ensure(ctx context.Context) {
	if r == nil || r.cur.Load() != nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.cur.Load() == nil {
		ctx, cancel := context.WithTimeout(ctx, firstLoad)
		defer cancel()
		r.load(ctx)
	}
}

// Run reloads the ranges every interval once Ensure has loaded them, and
// within retryAfter when a source failed, until ctx ends.
func (r *Ranges) Run(ctx context.Context) {
	if r == nil {
		return
	}
	next := time.Now().Add(r.cfg.Every)
	for {
		wait := time.Minute
		if r.cur.Load() != nil {
			wait = time.Until(next)
			if r.failed.Load() {
				wait = min(wait, retryAfter)
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
		if r.cur.Load() == nil {
			continue
		}
		if !time.Now().Before(next) {
			next = time.Now().Add(r.cfg.Every)
		}
		r.Load(ctx)
	}
}

// Load reads every source once and swaps in the new table.
func (r *Ranges) Load(ctx context.Context) {
	if r == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.load(ctx)
}

type read struct {
	b          []byte
	from       string
	downloaded bool
	err        error
}

// load reads the sources at once; one that fails keeps the ranges it last
// had, or those in its cached download.
func (r *Ranges) load(ctx context.Context) {
	reads := make([]read, len(sources))
	var wg sync.WaitGroup
	for i, s := range sources {
		wg.Go(func() { reads[i] = r.read(ctx, s) })
	}
	wg.Wait()
	t := &Table{}
	failed := false
	for i, s := range sources {
		rd := reads[i]
		if rd.err == nil && rd.b != nil {
			var got []entry
			rd.err = s.parse(rd.b, func(p netip.Prefix, rg Range) { got = append(got, entry{p, rg}) })
			if rd.err == nil && len(got) == 0 {
				rd.err = errors.New("no ranges")
			}
			if rd.err == nil {
				r.last[s.name] = got
				if rd.downloaded {
					r.cache(s, rd.b)
				}
			}
		}
		if rd.err != nil {
			failed = true
			r.cfg.Log.Warn("IP ranges not loaded; keeping the last ones", "source", s.name, "from", rd.from, "err", rd.err)
			if _, ok := r.last[s.name]; !ok {
				r.fromCache(s)
			}
		}
		for _, e := range r.last[s.name] {
			t.add(e.p, e.r)
		}
	}
	r.failed.Store(failed)
	r.cur.Store(t)
	r.cfg.Log.Info("IP ranges loaded", "prefixes", t.Len())
}

// read returns a source's file from Dir when there is one, else its
// download, else nothing.
func (r *Ranges) read(ctx context.Context, s source) read {
	if r.cfg.Dir != "" {
		path := filepath.Join(r.cfg.Dir, s.name)
		f, err := os.Open(path)
		if err == nil {
			defer f.Close()
			b, err := readMax(f)
			return read{b: b, from: path, err: err}
		}
		if !errors.Is(err, fs.ErrNotExist) {
			return read{from: path, err: err}
		}
	}
	if !r.cfg.Download || s.url == "" {
		return read{}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, s.url, nil)
	if err != nil {
		return read{from: s.url, err: err}
	}
	resp, err := r.cfg.Client.Do(req)
	if err != nil {
		return read{from: s.url, err: err}
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return read{from: s.url, err: fmt.Errorf("HTTP %d", resp.StatusCode)}
	}
	b, err := readMax(resp.Body)
	return read{b: b, from: s.url, downloaded: true, err: err}
}

// cache keeps a good download in Dir, so a restart without a network still
// names peers as before.
func (r *Ranges) cache(s source, b []byte) {
	if r.cfg.Dir == "" {
		return
	}
	path := filepath.Join(r.cfg.Dir, s.name+".download")
	tmp := path + ".tmp"
	err := os.WriteFile(tmp, b, 0o644)
	if err == nil {
		err = os.Rename(tmp, path)
	}
	if err != nil {
		r.cfg.Log.Warn("IP ranges download not cached", "path", path, "err", err)
	}
}

// fromCache loads a source from its cached download, if there is one.
func (r *Ranges) fromCache(s source) {
	if r.cfg.Dir == "" {
		return
	}
	f, err := os.Open(filepath.Join(r.cfg.Dir, s.name+".download"))
	if err != nil {
		return
	}
	defer f.Close()
	b, err := readMax(f)
	var got []entry
	if err == nil {
		err = s.parse(b, func(p netip.Prefix, rg Range) { got = append(got, entry{p, rg}) })
	}
	if err == nil && len(got) > 0 {
		r.last[s.name] = got
	}
}

func readMax(rd io.Reader) ([]byte, error) {
	b, err := io.ReadAll(io.LimitReader(rd, maxFile+1))
	if err == nil && len(b) > maxFile {
		err = fmt.Errorf("larger than %d MB", maxFile>>20)
	}
	return b, err
}
