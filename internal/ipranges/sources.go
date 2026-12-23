package ipranges

import (
	"bufio"
	"bytes"
	"encoding/csv"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"net/netip"
	"slices"
	"strings"
)

// source is one provider's range file: its name in Config.Dir, its URL
// (none for Azure, whose file has no stable address), and its parser.
// Sources added first win ties between providers, so a tenant comes
// before the cloud it runs in.
type source struct {
	name, url string
	parse     func(b []byte, add func(netip.Prefix, Range)) error
}

var sources = []source{
	{"aws.json", "https://ip-ranges.amazonaws.com/ip-ranges.json", parseAWS},
	{"gcp.json", "https://www.gstatic.com/ipranges/cloud.json", googleParser("Google Cloud")},
	{"google.json", "https://www.gstatic.com/ipranges/goog.json", googleParser("Google")},
	{"oracle.json", "https://docs.oracle.com/en-us/iaas/tools/public_ip_ranges.json", parseOracle},
	{"github.json", "https://api.github.com/meta", parseGitHub}, // over Azure, whose ranges hold GitHub's
	{"azure.json", "", parseAzure},
	{"cloudflare-v4.txt", "https://www.cloudflare.com/ips-v4", listParser("Cloudflare")},
	{"cloudflare-v6.txt", "https://www.cloudflare.com/ips-v6", listParser("Cloudflare")},
	{"fastly.json", "https://api.fastly.com/public-ip-list", parseFastly},
	{"digitalocean.csv", "https://digitalocean.com/geo/google.csv", parseDigitalOcean},
}

// addPrefix adds s when it parses as a prefix; feeds sometimes hold other
// strings beside them.
func addPrefix(add func(netip.Prefix, Range), s string, r Range) {
	if p, err := netip.ParsePrefix(strings.TrimSpace(s)); err == nil {
		add(p, r)
	}
}

// awsServices are display names for AWS's service codes; others are shown
// as words, such as "Kinesis Video Streams". AMAZON is every AWS range.
var awsServices = map[string]string{
	"AMAZON": "", "EC2": "EC2", "EBS": "EBS", "EFS": "EFS", "S3": "S3", "API_GATEWAY": "API Gateway", "CLOUDFRONT": "CloudFront",
	"CLOUDFRONT_ORIGIN_FACING": "CloudFront", "DYNAMODB": "DynamoDB", "GLOBALACCELERATOR": "Global Accelerator",
	"ROUTE53": "Route 53", "ROUTE53_HEALTHCHECKS": "Route 53 health checks", "ROUTE53_RESOLVER": "Route 53 Resolver",
}

func parseAWS(b []byte, add func(netip.Prefix, Range)) error {
	var f struct {
		Prefixes []struct {
			Prefix  string `json:"ip_prefix"`
			Region  string `json:"region"`
			Service string `json:"service"`
		} `json:"prefixes"`
		IPv6 []struct {
			Prefix  string `json:"ipv6_prefix"`
			Region  string `json:"region"`
			Service string `json:"service"`
		} `json:"ipv6_prefixes"`
	}
	if err := json.Unmarshal(b, &f); err != nil {
		return err
	}
	type row struct{ prefix, region, service string }
	rows := make([]row, 0, len(f.Prefixes)+len(f.IPv6))
	for _, p := range f.Prefixes {
		rows = append(rows, row{p.Prefix, p.Region, p.Service})
	}
	for _, p := range f.IPv6 {
		rows = append(rows, row{p.Prefix, p.Region, p.Service})
	}
	// EC2 also lists prefixes that another service, such as S3, uses; the
	// other service names them better.
	named := map[string]bool{}
	for _, p := range rows {
		if p.service != "AMAZON" && p.service != "EC2" {
			named[p.prefix] = true
		}
	}
	r := func(service, region string) Range {
		s, ok := awsServices[service]
		if !ok {
			s = words(service)
		}
		if region == "GLOBAL" {
			region = ""
		}
		return Range{Provider: "AWS", Service: s, Region: region}
	}
	for _, p := range rows {
		if p.service != "EC2" || !named[p.prefix] {
			addPrefix(add, p.prefix, r(p.service, p.region))
		}
	}
	return nil
}

// words turns a code such as ROUTE53_HEALTHCHECKS into "Route53 Healthchecks".
func words(code string) string {
	parts := strings.Split(strings.ToLower(code), "_")
	for i, p := range parts {
		if p != "" {
			parts[i] = strings.ToUpper(p[:1]) + p[1:]
		}
	}
	return strings.Join(parts, " ")
}

// googleParser reads Google's cloud.json, whose scope is a region, and
// goog.json, which names nothing.
func googleParser(provider string) func([]byte, func(netip.Prefix, Range)) error {
	return func(b []byte, add func(netip.Prefix, Range)) error {
		var f struct {
			Prefixes []struct {
				V4    string `json:"ipv4Prefix"`
				V6    string `json:"ipv6Prefix"`
				Scope string `json:"scope"`
			} `json:"prefixes"`
		}
		if err := json.Unmarshal(b, &f); err != nil {
			return err
		}
		for _, p := range f.Prefixes {
			r := Range{Provider: provider, Region: p.Scope}
			if r.Region == "global" {
				r.Region = ""
			}
			addPrefix(add, p.V4+p.V6, r)
		}
		return nil
	}
}

func parseOracle(b []byte, add func(netip.Prefix, Range)) error {
	var f struct {
		Regions []struct {
			Region string `json:"region"`
			CIDRs  []struct {
				CIDR string   `json:"cidr"`
				Tags []string `json:"tags"`
			} `json:"cidrs"`
		} `json:"regions"`
	}
	if err := json.Unmarshal(b, &f); err != nil {
		return err
	}
	for _, rg := range f.Regions {
		for _, c := range rg.CIDRs {
			r := Range{Provider: "Oracle Cloud", Region: rg.Region}
			if slices.Contains(c.Tags, "OBJECT_STORAGE") {
				r.Service = "Object Storage"
			}
			addPrefix(add, c.CIDR, r)
		}
	}
	return nil
}

// parseAzure reads a ServiceTags_Public file, downloaded by hand from
// Microsoft. A tag without a system service, such as AzureCloud.westeurope,
// names only the region.
func parseAzure(b []byte, add func(netip.Prefix, Range)) error {
	var f struct {
		Values []struct {
			Properties struct {
				Region        string   `json:"region"`
				SystemService string   `json:"systemService"`
				Prefixes      []string `json:"addressPrefixes"`
			} `json:"properties"`
		} `json:"values"`
	}
	if err := json.Unmarshal(b, &f); err != nil {
		return err
	}
	for _, v := range f.Values {
		p := v.Properties
		r := Range{Provider: "Azure", Service: strings.TrimPrefix(p.SystemService, "Azure"), Region: p.Region}
		for _, s := range p.Prefixes {
			addPrefix(add, s, r)
		}
	}
	return nil
}

// githubServices are display names for the meta API's keys; a list key not
// here is shown as words.
var githubServices = map[string]string{
	"api": "API", "web": "Web", "git": "Git", "hooks": "Webhooks", "actions_macos": "Actions macOS",
	"github_enterprise_importer": "Enterprise Importer",
}

func parseGitHub(b []byte, add func(netip.Prefix, Range)) error {
	var f map[string]json.RawMessage
	if err := json.Unmarshal(b, &f); err != nil {
		return err
	}
	for _, k := range slices.Sorted(maps.Keys(f)) {
		var list []string
		if json.Unmarshal(f[k], &list) != nil {
			continue
		}
		s, ok := githubServices[k]
		if !ok {
			s = words(k)
		}
		for _, p := range list {
			addPrefix(add, p, Range{Provider: "GitHub", Service: s})
		}
	}
	return nil
}

func parseFastly(b []byte, add func(netip.Prefix, Range)) error {
	var f struct {
		V4 []string `json:"addresses"`
		V6 []string `json:"ipv6_addresses"`
	}
	if err := json.Unmarshal(b, &f); err != nil {
		return err
	}
	for _, p := range append(f.V4, f.V6...) {
		addPrefix(add, p, Range{Provider: "Fastly"})
	}
	return nil
}

// listParser reads one prefix per line.
func listParser(provider string) func([]byte, func(netip.Prefix, Range)) error {
	return func(b []byte, add func(netip.Prefix, Range)) error {
		sc := bufio.NewScanner(bytes.NewReader(b))
		for sc.Scan() {
			addPrefix(add, sc.Text(), Range{Provider: provider})
		}
		return sc.Err()
	}
}

// parseDigitalOcean reads its geofeed (RFC 8805: prefix, country, region,
// city, postal code); the city stands for the region.
func parseDigitalOcean(b []byte, add func(netip.Prefix, Range)) error {
	r := csv.NewReader(bytes.NewReader(b))
	r.FieldsPerRecord = -1
	r.Comment = '#'
	for {
		rec, err := r.Read()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
		region := ""
		if len(rec) > 3 {
			region = rec[3]
		}
		addPrefix(add, rec[0], Range{Provider: "DigitalOcean", Region: region})
	}
}
