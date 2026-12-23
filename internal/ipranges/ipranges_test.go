package ipranges

import (
	"context"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

// feeds serves range files by URL, and fails for URLs it lacks.
type feeds struct {
	mu    sync.Mutex
	files map[string]string
	got   []string
}

func (f *feeds) RoundTrip(r *http.Request) (*http.Response, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.got = append(f.got, r.URL.String())
	body, ok := f.files[r.URL.String()]
	code := http.StatusOK
	if !ok {
		code = http.StatusServiceUnavailable
	}
	return &http.Response{StatusCode: code, Body: io.NopCloser(strings.NewReader(body)), Header: http.Header{}}, nil
}

const (
	awsFeed = `{"prefixes":[
		{"ip_prefix":"52.219.0.0/16","region":"ap-south-1","service":"AMAZON"},
		{"ip_prefix":"52.219.64.0/22","region":"ap-south-1","service":"AMAZON"},
		{"ip_prefix":"52.219.64.0/22","region":"ap-south-1","service":"EC2"},
		{"ip_prefix":"52.219.64.0/22","region":"ap-south-1","service":"S3"},
		{"ip_prefix":"13.32.0.0/15","region":"GLOBAL","service":"CLOUDFRONT"},
		{"ip_prefix":"198.18.0.5/32","region":"us-east-1","service":"AMAZON"}],
		"ipv6_prefixes":[{"ipv6_prefix":"2600:1f18::/36","region":"us-east-1","service":"EC2"}]}`
	googFeed  = `{"prefixes":[{"ipv4Prefix":"34.0.0.0/9"},{"ipv6Prefix":"2600:1900::/28"}]}`
	cloudFeed = `{"prefixes":[{"ipv4Prefix":"34.35.0.0/16","service":"Google Cloud","scope":"africa-south1"}]}`
	ghFeed    = `{"verifiable_password_authentication":false,"ssh_keys":["ssh-ed25519 AAAA"],
		"web":["140.82.112.0/20","20.207.73.85/32"],"api":["140.82.112.0/20","20.207.73.82/32"],"actions":["4.148.0.0/16"],
		"git":["198.18.0.9/32"],"domains":{"website":["*.github.com"]}}`
	azureFeed = `{"values":[
		{"name":"AzureCloud.westeurope","properties":{"region":"westeurope","systemService":"","addressPrefixes":["20.50.0.0/16"]}},
		{"name":"Storage.WestEurope","properties":{"region":"westeurope","systemService":"AzureStorage","addressPrefixes":["20.50.0.0/18"]}}]}`
)

func load(t *testing.T, cfg Config) *Ranges {
	t.Helper()
	r := New(cfg)
	r.Load(context.Background())
	return r
}

// Each feed's format is read, and an address takes the most specific range
// holding it: the longest prefix, then a service over a region, then what
// tied ranges of one provider share.
func TestLookup(t *testing.T) {
	f := &feeds{files: map[string]string{
		"https://ip-ranges.amazonaws.com/ip-ranges.json": awsFeed,
		"https://www.gstatic.com/ipranges/goog.json":     googFeed,
		"https://www.gstatic.com/ipranges/cloud.json":    cloudFeed,
		"https://api.github.com/meta":                    ghFeed,
		"https://docs.oracle.com/en-us/iaas/tools/public_ip_ranges.json": `{"regions":[{"region":"us-phoenix-1","cidrs":[
			{"cidr":"134.70.0.0/17","tags":["OCI","OBJECT_STORAGE"]},{"cidr":"129.146.0.0/16","tags":["OCI"]}]}]}`,
		"https://www.cloudflare.com/ips-v4":       "173.245.48.0/20\n104.16.0.0/13\n",
		"https://www.cloudflare.com/ips-v6":       "2400:cb00::/32\n",
		"https://api.fastly.com/public-ip-list":   `{"addresses":["151.101.0.0/16"],"ipv6_addresses":["2a04:4e40::/32"]}`,
		"https://digitalocean.com/geo/google.csv": "5.101.96.0/21,NL,NL-NH,Amsterdam,1098 XH\n",
	}}
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "azure.json"), []byte(azureFeed), 0o600); err != nil {
		t.Fatal(err)
	}
	r := load(t, Config{Download: true, Dir: dir, Client: &http.Client{Transport: f}})
	for peer, want := range map[string]string{
		"52.219.64.10":      "AWS S3 ap-south-1",
		"52.219.64.0/24":    "AWS S3 ap-south-1",
		"52.219.0.0/15":     "",
		"52.219.200.1":      "AWS ap-south-1",
		"13.33.1.1":         "AWS CloudFront",
		"2600:1f18:1::1":    "AWS EC2 us-east-1",
		"::ffff:52.219.1.1": "AWS ap-south-1",
		"34.35.1.1":         "Google Cloud africa-south1",
		"34.1.1.1":          "Google",
		"140.82.113.4":      "GitHub",
		"4.148.1.1":         "GitHub Actions",
		"134.70.1.1":        "Oracle Cloud Object Storage us-phoenix-1",
		"129.146.1.1":       "Oracle Cloud us-phoenix-1",
		"20.50.1.1":         "Azure Storage westeurope",
		"20.50.100.1":       "Azure westeurope",
		"104.17.1.1":        "Cloudflare",
		"2400:cb00:1::/48":  "Cloudflare",
		"151.101.65.1":      "Fastly",
		"5.101.97.1":        "DigitalOcean Amsterdam",
		"20.207.73.0/24":    "Likely GitHub",
		"20.207.73.82":      "GitHub API",
		"20.207.74.0/24":    "",
		"198.18.0.0/24":     "",
		"1.1.1.1":           "",
		"10.0.0.1":          "",
		"compose/shop/api":  "",
	} {
		rg, ok := r.Lookup(peer)
		if got := rg.Label(); got != want || ok != (want != "") {
			t.Errorf("Lookup(%q) = %q, %v; want %q", peer, got, ok, want)
		}
	}
	for _, u := range f.got {
		if strings.Contains(u, "azure") {
			t.Errorf("downloaded %s", u)
		}
	}
}

// A file in the directory replaces that source's download, and a good
// download is cached there; with only a directory nothing is downloaded; a
// source that fails keeps the ranges it last had, or its cached download
// after a restart; with neither there are no ranges.
func TestSources(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "fastly.json"), []byte(`{"addresses":["198.51.100.0/24"]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	f := &feeds{files: map[string]string{
		"https://api.fastly.com/public-ip-list": `{"addresses":["151.101.0.0/16"]}`,
		"https://www.cloudflare.com/ips-v4":     "104.16.0.0/13\n",
	}}
	r := load(t, Config{Download: true, Dir: dir, Client: &http.Client{Transport: f}})
	if _, ok := r.Lookup("151.101.1.1"); ok {
		t.Error("the download was used over the file")
	}
	if rg, _ := r.Lookup("198.51.100.7"); rg.Label() != "Fastly" {
		t.Errorf("file range: %q", rg.Label())
	}

	f.files["https://www.cloudflare.com/ips-v4"] = "not a range"
	r.Load(context.Background())
	if rg, _ := r.Lookup("104.17.1.1"); rg.Label() != "Cloudflare" {
		t.Errorf("after a bad download: %q", rg.Label())
	}
	delete(f.files, "https://www.cloudflare.com/ips-v4")
	r.Load(context.Background())
	if rg, _ := r.Lookup("104.17.1.1"); rg.Label() != "Cloudflare" {
		t.Errorf("after a failed download: %q", rg.Label())
	}

	if _, err := os.Stat(filepath.Join(dir, "cloudflare-v4.txt.download")); err != nil {
		t.Fatalf("download not cached: %v", err)
	}
	restarted := New(Config{Download: true, Dir: dir, Client: &http.Client{Transport: &feeds{}}})
	if _, ok := restarted.Lookup("104.17.1.1"); ok {
		t.Error("matched before the first load")
	}
	restarted.Ensure(context.Background())
	if rg, _ := restarted.Lookup("104.17.1.1"); rg.Label() != "Cloudflare" {
		t.Errorf("after a restart without a network: %q", rg.Label())
	}

	f.got = nil
	files := load(t, Config{Dir: dir, Client: &http.Client{Transport: f}})
	if len(f.got) != 0 {
		t.Errorf("downloaded with only a directory: %v", f.got)
	}
	if rg, _ := files.Lookup("198.51.100.7"); rg.Label() != "Fastly" {
		t.Errorf("directory only: %q", rg.Label())
	}

	off := New(Config{})
	off.Load(context.Background())
	if _, ok := off.Lookup("198.51.100.7"); ok || off != nil {
		t.Error("off matched")
	}
}
