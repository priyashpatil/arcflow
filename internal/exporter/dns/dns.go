// Package dns learns which names the host resolved to which public
// addresses, from systemd-resolved's varlink Monitor, so outbound peers can
// carry the domain they were dialed by.
package dns

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/netip"
	"strings"
	"sync"
	"time"

	"golang.org/x/net/publicsuffix"
)

// DefaultSocket is resolved's Monitor socket.
const DefaultSocket = "/run/systemd/resolve/io.systemd.Resolve.Monitor"

// Cache maps public addresses to the name last resolved to them. An entry
// lives for grace after it was last learned or looked up, so a peer stays
// named while it is in use, whatever its record's TTL.
type Cache struct {
	mu      sync.Mutex
	entries map[netip.Addr]entry
	max     int
	grace   time.Duration
	now     func() time.Time
}

type entry struct {
	name string
	seen time.Time
}

// NewCache returns a cache of at most max addresses.
func NewCache(max int, grace time.Duration) *Cache {
	return &Cache{entries: map[netip.Addr]entry{}, max: max, grace: grace, now: time.Now}
}

// Public reports whether a belongs to the internet at large: not private,
// link-local, loopback, or carrier-grade NAT.
func Public(a netip.Addr) bool {
	a = a.Unmap()
	return a.IsGlobalUnicast() && !a.IsPrivate() && !cgnat.Contains(a)
}

var cgnat = netip.MustParsePrefix("100.64.0.0/10")

// Learn records that name resolved to addrs; non-public addresses are left
// out. When full, the entry used longest ago makes room.
func (c *Cache) Learn(name string, addrs ...netip.Addr) {
	name = strings.TrimSuffix(strings.ToLower(name), ".")
	if name == "" {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	now := c.now()
	for _, a := range addrs {
		if a = a.Unmap(); !Public(a) {
			continue
		}
		if _, ok := c.entries[a]; !ok && len(c.entries) >= c.max {
			c.evict(now)
		}
		c.entries[a] = entry{name, now}
	}
}

// evict drops expired entries, or else the oldest one.
func (c *Cache) evict(now time.Time) {
	var oldest netip.Addr
	var at time.Time
	for a, e := range c.entries {
		if now.Sub(e.seen) > c.grace {
			delete(c.entries, a)
			continue
		}
		if at.IsZero() || e.seen.Before(at) {
			oldest, at = a, e.seen
		}
	}
	if len(c.entries) >= c.max {
		delete(c.entries, oldest)
	}
}

// Lookup returns the name a resolved to, and keeps it for another grace.
func (c *Cache) Lookup(a netip.Addr) (string, bool) {
	a = a.Unmap()
	c.mu.Lock()
	defer c.mu.Unlock()
	e, ok := c.entries[a]
	now := c.now()
	if !ok || now.Sub(e.seen) > c.grace {
		delete(c.entries, a)
		return "", false
	}
	c.entries[a] = entry{e.name, now}
	return e.name, true
}

// Domain returns a name's registered domain under the ICANN public
// suffixes, such as amazonaws.com for s3.ap-south-1.amazonaws.com, or ""
// for a name under no public suffix, such as one on a private zone.
// Suffixes companies list for their own customers, such as cloudfront.net,
// would give one domain per customer, so they count as names.
func Domain(name string) string {
	name = strings.TrimSuffix(strings.ToLower(name), ".")
	ps, icann := publicsuffix.PublicSuffix(name)
	for !icann {
		i := strings.IndexByte(ps, '.')
		if i < 0 {
			return ""
		}
		ps, icann = publicsuffix.PublicSuffix(ps[i+1:])
	}
	if len(name) <= len(ps)+1 {
		return ""
	}
	rest := name[:len(name)-len(ps)-1]
	return rest[strings.LastIndexByte(rest, '.')+1:] + "." + ps
}

// Watch fills c from the Monitor socket at path until ctx ends: it seeds
// from the cache dump, then follows every query result. It reconnects after
// a failure, logging the first failure and each recovery once.
func Watch(ctx context.Context, path string, c *Cache, log *slog.Logger) {
	const maxWait = 5 * time.Minute
	wait, failing := 10*time.Second, false
	for {
		err := session(ctx, path, c, func() {
			if failing {
				log.Info("DNS names flowing again", "socket", path)
			}
			failing, wait = false, 10*time.Second
		})
		if ctx.Err() != nil {
			return
		}
		if !failing {
			log.Warn("No DNS names: cannot follow systemd-resolved's Monitor; outside peers stay unnamed until it works. resolved shares it only with root, or by a polkit rule from systemd 257; docs/exporter-dns.md sets up either",
				"socket", path, "err", err)
			failing = true
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
		wait = min(wait*2, maxWait)
	}
}

// session runs one connection; up is called once the subscription is live.
func session(ctx context.Context, path string, c *Cache, up func()) error {
	var d net.Dialer
	conn, err := d.DialContext(ctx, "unix", path)
	if err != nil {
		return err
	}
	defer conn.Close()
	stop := context.AfterFunc(ctx, func() { conn.Close() })
	defer stop()
	r := bufio.NewReader(conn)

	// Seeding is best effort: an older resolved may lack the dump.
	if err := send(conn, call{Method: "io.systemd.Resolve.Monitor.DumpCache"}); err != nil {
		return err
	}
	var dump struct {
		Dump []struct {
			Cache []cacheEntry `json:"cache"`
		} `json:"dump"`
	}
	if err := receive(r, &dump); err != nil && !errors.As(err, new(replyError)) {
		return err
	}
	var entries []cacheEntry
	for _, s := range dump.Dump {
		entries = append(entries, s.Cache...)
	}
	learnDump(c, entries)

	if err := send(conn, call{Method: "io.systemd.Resolve.Monitor.SubscribeQueryResults", More: true}); err != nil {
		return err
	}
	for first := true; ; first = false {
		var res queryResult
		if err := receive(r, &res); err != nil {
			return err
		}
		if first {
			up()
		}
		if res.State != "success" || len(res.Question) == 0 {
			continue
		}
		var addrs []netip.Addr
		for _, a := range res.Answer {
			if ip, ok := a.RR.addr(); ok {
				addrs = append(addrs, ip)
			}
		}
		// When resolved follows a CNAME itself, question is the target and
		// collectedQuestions starts with the name asked for.
		asked := res.Question[0].Name
		if len(res.Collected) > 0 {
			asked = res.Collected[0].Name
		}
		c.Learn(asked, addrs...)
	}
}

type call struct {
	Method string `json:"method"`
	More   bool   `json:"more,omitempty"`
}

type replyError string

func (e replyError) Error() string { return "resolved answered " + string(e) }

func send(conn net.Conn, c call) error {
	b, _ := json.Marshal(c)
	_, err := conn.Write(append(b, 0))
	return err
}

// receive reads one NUL-terminated varlink reply into params.
func receive(r *bufio.Reader, params any) error {
	b, err := r.ReadBytes(0)
	if err != nil {
		if errors.Is(err, net.ErrClosed) || len(b) == 0 {
			return fmt.Errorf("connection closed: %w", err)
		}
		return err
	}
	var reply struct {
		Error      string          `json:"error"`
		Parameters json.RawMessage `json:"parameters"`
	}
	if err := json.Unmarshal(b[:len(b)-1], &reply); err != nil {
		return fmt.Errorf("read reply: %w", err)
	}
	if reply.Error != "" {
		return replyError(reply.Error)
	}
	if len(reply.Parameters) == 0 {
		return nil
	}
	return json.Unmarshal(reply.Parameters, params)
}

// DNS record types.
const (
	typeA     = 1
	typeCNAME = 5
	typeAAAA  = 28
)

type resourceKey struct {
	Type int    `json:"type"`
	Name string `json:"name"`
}

// record is a resource record as resolved writes it: addresses as byte
// arrays, CNAME targets as name.
type record struct {
	Key     resourceKey `json:"key"`
	Address []byte      `json:"-"`
	Name    string      `json:"name"`
}

func (r *record) UnmarshalJSON(b []byte) error {
	var raw struct {
		Key     resourceKey `json:"key"`
		Address []int       `json:"address"`
		Name    string      `json:"name"`
	}
	if err := json.Unmarshal(b, &raw); err != nil {
		return err
	}
	r.Key, r.Name = raw.Key, raw.Name
	for _, v := range raw.Address {
		r.Address = append(r.Address, byte(v))
	}
	return nil
}

func (r *record) addr() (netip.Addr, bool) {
	if r == nil || (r.Key.Type != typeA && r.Key.Type != typeAAAA) {
		return netip.Addr{}, false
	}
	return netip.AddrFromSlice(r.Address)
}

type queryResult struct {
	State     string        `json:"state"`
	Question  []resourceKey `json:"question"`
	Collected []resourceKey `json:"collectedQuestions"`
	Answer    []struct {
		RR *record `json:"rr"`
	} `json:"answer"`
}

type cacheEntry struct {
	RRs []struct {
		RR *record `json:"rr"`
	} `json:"rrs"`
}

// learnDump learns the cached addresses under the name first asked for,
// following CNAMEs back from the record that holds the address.
func learnDump(c *Cache, entries []cacheEntry) {
	asked := map[string]string{} // CNAME target -> name that points at it
	for _, e := range entries {
		for _, r := range e.RRs {
			if r.RR != nil && r.RR.Key.Type == typeCNAME {
				asked[strings.ToLower(r.RR.Name)] = strings.ToLower(r.RR.Key.Name)
			}
		}
	}
	for _, e := range entries {
		for _, r := range e.RRs {
			ip, ok := r.RR.addr()
			if !ok {
				continue
			}
			name := strings.ToLower(r.RR.Key.Name)
			for range 8 {
				from, ok := asked[name]
				if !ok {
					break
				}
				name = from
			}
			c.Learn(name, ip)
		}
	}
}
