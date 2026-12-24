package store

import (
	"net/netip"
	"slices"
	"strings"

	"github.com/priyashpatil/arcflow/internal/ipranges"
	"github.com/priyashpatil/arcflow/internal/topology"
)

// maxNames is the most full names an external keeps for its panel.
const maxNames = 20

// outside names a peer no node owns, in order: by the domain it was dialed
// by, by a published range that holds it, by a range that likely does, or
// else, when it is public, as part of its network's Internet, which lists
// it. ok is false for a private peer, which keeps an external of its own.
func outside(ranges *ipranges.Ranges, c topology.Conn) (nodeRow, bool) {
	form := topology.PeerForm(c.Peer)
	var rg ipranges.Range
	var inRange bool
	if form == topology.PeerIP || form == topology.PeerNet {
		rg, inRange = ranges.Lookup(c.Peer)
	}
	parent := "network:" + c.Network
	if c.PeerDomain != "" {
		org := orgOf(c.PeerDomain)
		k, name := "external:"+c.Network+"/domains/"+slug(c.PeerDomain), c.PeerDomain
		attrs := map[string]string{"domain": c.PeerDomain, "match": "dns", "names": c.PeerNames}
		switch {
		case inRange && !rg.Likely && providerOrg(rg.Provider) == org:
			k += "/" + slug(rg.Service) + "/" + slug(rg.Region)
			name = rg.Label()
			attrs["provider"], attrs["service"], attrs["region"] = rg.Provider, rg.Service, rg.Region
		case inRange && !rg.Likely && !knownOrg(c.PeerDomain):
			org = providerOrg(rg.Provider) // the provider hosting someone's own domain
		}
		attrs["org"] = org
		return nodeRow{key: k, typ: "external", parent: parent, name: name, attrs: attrs}, true
	}
	if rn, ok := rangeNode(ranges, c.Network, c.Peer); ok && inRange {
		rn.attrs["org"] = providerOrg(rg.Provider)
		return rn, true
	}
	if form == topology.PeerPublic || public(c.Peer) {
		r := internet(c.Network)
		if form != topology.PeerPublic {
			r.endpoints = []string{c.Network + "/" + c.Peer}
		}
		return r, true
	}
	return nodeRow{}, false
}

// internet is a network's one external for public peers nothing names.
func internet(network string) nodeRow {
	return nodeRow{key: internetKey(network), typ: "external", parent: "network:" + network, name: "Internet",
		attrs: map[string]string{"org": "Internet"}}
}

func internetKey(network string) string { return "external:" + network + "/public" }

// public reports whether a peer address or network is on the internet at
// large, outside private, shared, and link-local space.
func public(peer string) bool {
	a, err := netip.ParseAddr(peer)
	if err != nil {
		p, err := netip.ParsePrefix(peer)
		if err != nil {
			return false
		}
		a = p.Addr()
	}
	a = a.Unmap()
	return a.IsGlobalUnicast() && !a.IsPrivate() && !cgnat.Contains(a)
}

var cgnat = netip.MustParsePrefix("100.64.0.0/10")

// merge adds r to rows, joining the endpoints and names of rows that share
// a key.
func merge(rows map[string]nodeRow, r nodeRow) {
	old, ok := rows[r.key]
	if !ok {
		rows[r.key] = r
		return
	}
	old.endpoints = append(old.endpoints, r.endpoints...)
	if r.attrs["names"] != "" {
		names := strings.Split(old.attrs["names"]+", "+r.attrs["names"], ", ")
		names = slices.Compact(slices.Sorted(slices.Values(slices.DeleteFunc(names, func(s string) bool { return s == "" }))))
		old.attrs["names"] = strings.Join(names[:min(len(names), maxNames)], ", ")
	}
	rows[r.key] = old
}

// orgOf names the organization behind a domain, so its services group
// together; a domain no entry names is its own organization.
func orgOf(domain string) string {
	if o, ok := orgs[domain]; ok {
		return o
	}
	return domain
}

func knownOrg(domain string) bool { _, ok := orgs[domain]; return ok }

// providerOrg names the organization behind a published range's provider.
func providerOrg(provider string) string {
	switch provider {
	case "Google Cloud":
		return "Google"
	case "Azure":
		return "Microsoft"
	case "Oracle Cloud":
		return "Oracle"
	}
	return provider
}

// orgs are the organizations behind well-known service domains. Values
// match the range providers' names (see providerOrg).
var orgs = map[string]string{
	"amazonaws.com": "AWS", "amazon.com": "AWS", "cloudfront.net": "AWS", "awsstatic.com": "AWS", "aws.dev": "AWS",
	"backblaze.com": "Backblaze", "backblazeb2.com": "Backblaze",
	"canonical.com": "Canonical", "ubuntu.com": "Canonical", "launchpad.net": "Canonical", "snapcraft.io": "Canonical",
	"github.com": "GitHub", "githubusercontent.com": "GitHub", "githubassets.com": "GitHub", "ghcr.io": "GitHub", "github.io": "GitHub",
	"google.com": "Google", "googleapis.com": "Google", "gstatic.com": "Google", "gvt1.com": "Google", "googleusercontent.com": "Google", "pkg.dev": "Google",
	"cloudflare.com": "Cloudflare", "cloudflare-dns.com": "Cloudflare", "cloudflarestorage.com": "Cloudflare", "workers.dev": "Cloudflare",
	"microsoft.com": "Microsoft", "azure.com": "Microsoft", "windows.net": "Microsoft", "azureedge.net": "Microsoft", "azurecr.io": "Microsoft",
	"oraclecloud.com": "Oracle",
	"fastly.net":      "Fastly", "fastly.com": "Fastly", "fastlylb.net": "Fastly",
	"digitalocean.com": "DigitalOcean", "digitaloceanspaces.com": "DigitalOcean",
	"akamai.net": "Akamai", "akamaiedge.net": "Akamai", "akamaized.net": "Akamai", "linode.com": "Akamai",
	"hetzner.com": "Hetzner", "hetzner.cloud": "Hetzner", "your-objectstorage.com": "Hetzner",
	"docker.io": "Docker", "docker.com": "Docker",
	"letsencrypt.org": "Let's Encrypt",
	"npmjs.org":       "npm", "npmjs.com": "npm",
	"pypi.org": "PyPI", "pythonhosted.org": "PyPI",
}
