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
//
// A domain on a published range of its own organization is that range's
// service, so it joins the range's node, unless the range only fronts other
// endpoints (see fronts). On a proxy's range (see proxies) the domain groups
// with the proxy, which is all its addresses say.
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
		attrs := map[string]string{"domain": c.PeerDomain, "match": "dns", "names": c.PeerNames, "org": org}
		switch {
		case !inRange || rg.Likely:
		case fronts[[2]string{rg.Provider, rg.Service}]:
			attrs["served_by"] = rg.Provider + " " + rg.Service
		case providerOrg(rg.Provider) == org:
			rn, _ := rangeNode(ranges, c.Network, c.Peer)
			rn.attrs["org"], rn.attrs["names"] = org, c.PeerNames
			return rn, true
		case proxies[rg.Provider]:
			attrs["org"], attrs["proxied_by"] = rg.Provider, rg.Provider
		default:
			attrs["hosted_on"] = providerOrg(rg.Provider) // someone's own domain on a provider
		}
		return nodeRow{key: domainKey(c.Network, c.PeerDomain), typ: "external", parent: parent, name: c.PeerDomain, attrs: attrs}, true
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

func domainKey(network, domain string) string {
	return "external:" + network + "/domains/" + slug(domain)
}

// fronts are published services that carry other endpoints' traffic, such
// as a CDN: a domain on one is named by the domain, served by the service.
var fronts = map[[2]string]bool{{"AWS", "CloudFront"}: true, {"AWS", "Global Accelerator"}: true}

// proxies are providers whose ranges hold only their reverse proxy, which
// hides where a domain behind it is hosted.
var proxies = map[string]bool{"Cloudflare": true}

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
