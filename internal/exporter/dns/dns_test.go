package dns

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// fakeResolved serves the two Monitor calls the way resolved does: the dump
// holds a CNAME chain, and the subscription sends ready and then results.
func fakeResolved(t *testing.T, results chan string) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "rs") // t.TempDir is too long for a socket path on macOS
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	path := filepath.Join(dir, "monitor")
	l, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	go func() {
		conn, err := l.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		r := bufio.NewReader(conn)
		reply := func(s string) { conn.Write(append([]byte(s), 0)) }
		for {
			b, err := r.ReadBytes(0)
			if err != nil {
				return
			}
			var c struct {
				Method string `json:"method"`
				More   bool   `json:"more"`
			}
			json.Unmarshal(b[:len(b)-1], &c)
			switch c.Method {
			case "io.systemd.Resolve.Monitor.DumpCache":
				reply(`{"parameters":{"dump":[{"protocol":"dns","ifindex":2,"cache":[
					{"key":{"class":1,"type":5,"name":"api.github.com"},"rrs":[{"rr":{"key":{"class":1,"type":5,"name":"api.github.com"},"name":"lb-140-82-112-6.github.com"},"raw":""}],"until":1},
					{"key":{"class":1,"type":1,"name":"lb-140-82-112-6.github.com"},"rrs":[{"rr":{"key":{"class":1,"type":1,"name":"lb-140-82-112-6.github.com"},"address":[140,82,112,6]},"raw":""}],"until":1},
					{"key":{"class":1,"type":1,"name":"db.lan"},"rrs":[{"rr":{"key":{"class":1,"type":1,"name":"db.lan"},"address":[10,0,0,5]},"raw":""}],"until":1}]}]}}`)
			case "io.systemd.Resolve.Monitor.SubscribeQueryResults":
				if !c.More {
					reply(`{"error":"org.varlink.service.InvalidParameter","parameters":{"parameter":"more"}}`)
					return
				}
				reply(`{"parameters":{"ready":true},"continues":true}`)
				for s := range results {
					reply(s)
				}
				return
			}
		}
	}()
	return path
}

func TestWatchLearnsFromDumpAndResults(t *testing.T) {
	results := make(chan string, 4)
	path := fakeResolved(t, results)
	c := NewCache(16, time.Hour)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go Watch(ctx, path, c, slog.New(slog.NewTextHandler(io.Discard, nil)))

	results <- `{"parameters":{"state":"success","question":[{"class":1,"type":1,"name":"s3.eu-central-003.backblazeb2.com"}],
		"answer":[{"rr":{"key":{"class":1,"type":5,"name":"s3.eu-central-003.backblazeb2.com"},"name":"edge.backblazeb2.com"},"raw":""},
		          {"rr":{"key":{"class":1,"type":1,"name":"edge.backblazeb2.com"},"address":[45,11,36,254]},"raw":"","ifindex":2},
		          {"rr":{"key":{"class":1,"type":28,"name":"edge.backblazeb2.com"},"address":[42,1,4,248,0,0,0,0,0,0,0,0,0,0,0,1]},"raw":""}]},"continues":true}`
	results <- `{"parameters":{"state":"success","question":[{"class":1,"type":1,"name":"cdn.example.net.cdn.cloudflare.net"}],
		"collectedQuestions":[{"class":1,"type":1,"name":"cdn.example.net"}],
		"answer":[{"rr":{"key":{"class":1,"type":1,"name":"cdn.example.net.cdn.cloudflare.net"},"address":[104,16,180,112]},"raw":""}]},"continues":true}`
	results <- `{"parameters":{"state":"rcode-failure","rcode":3,"question":[{"class":1,"type":1,"name":"nope.example"}]},"continues":true}`

	want := map[string]string{
		"140.82.112.6":   "api.github.com", // dump, under the name asked for
		"45.11.36.254":   "s3.eu-central-003.backblazeb2.com",
		"2a01:4f8::1":    "s3.eu-central-003.backblazeb2.com",
		"104.16.180.112": "cdn.example.net", // resolved followed the CNAME itself
	}
	deadline := time.Now().Add(5 * time.Second)
	for a, name := range want {
		for {
			got, ok := c.Lookup(netip.MustParseAddr(a))
			if ok {
				if got != name {
					t.Errorf("%s: got %q, want %q", a, got, name)
				}
				break
			}
			if time.Now().After(deadline) {
				t.Fatalf("%s never learned", a)
			}
			time.Sleep(10 * time.Millisecond)
		}
	}
	if _, ok := c.Lookup(netip.MustParseAddr("10.0.0.5")); ok {
		t.Error("a private address was learned")
	}
}

func TestCacheKeepsUsedEntriesAndStaysBounded(t *testing.T) {
	now := time.Unix(0, 0)
	c := NewCache(2, time.Hour)
	c.now = func() time.Time { return now }
	a, b, d := netip.MustParseAddr("1.1.1.1"), netip.MustParseAddr("8.8.8.8"), netip.MustParseAddr("9.9.9.9")
	c.Learn("one.one.one.one", a)
	c.Learn("dns.google", b)
	now = now.Add(50 * time.Minute)
	c.Lookup(a) // in use: held past its first hour
	now = now.Add(50 * time.Minute)
	if _, ok := c.Lookup(a); !ok {
		t.Error("an entry in use expired")
	}
	if _, ok := c.Lookup(b); ok {
		t.Error("an unused entry outlived its grace")
	}
	c.Learn("dns.google", b)
	now = now.Add(time.Minute)
	c.Learn("dns.quad9.net", d) // full: the entry used longest ago goes
	if len(c.entries) != 2 {
		t.Fatalf("%d entries, want 2", len(c.entries))
	}
	if _, ok := c.Lookup(d); !ok {
		t.Error("the new entry was not kept")
	}
}

func TestDomain(t *testing.T) {
	for name, want := range map[string]string{
		"s3.ap-south-1.amazonaws.com":       "amazonaws.com",
		"d111111abcdef8.cloudfront.net":     "cloudfront.net",
		"s3.eu-central-003.backblazeb2.com": "backblazeb2.com",
		"objects.githubusercontent.com.":    "githubusercontent.com",
		"www.example.co.uk":                 "example.co.uk",
		"example.com":                       "example.com",
		"com":                               "",
		"db.internal":                       "",
		"printer.lan":                       "",
	} {
		if got := Domain(name); got != want {
			t.Errorf("Domain(%q) = %q, want %q", name, got, want)
		}
	}
}
