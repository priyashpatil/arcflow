package main

import (
	"os"
	"regexp"
	"slices"
	"testing"
)

// The deploy and exporter guides list every server setting and exporter
// flag; these tests fail when the code and a guide disagree.

func TestDeployGuideListsEverySetting(t *testing.T) {
	src := read(t, "main.go")
	code := matches(`"(ARCFLOW_[A-Z_]*[A-Z])"`, src)
	for _, n := range matches(`envFile\("(ARCFLOW_[A-Z_]*[A-Z])"\)`, src) {
		code = append(code, n+"_FILE")
	}
	compare(t, "docs/deploy.md", code, matches("`(ARCFLOW_[A-Z_]*[A-Z])`", read(t, "../../docs/deploy.md")))
}

func TestExporterGuideListsEveryFlag(t *testing.T) {
	code := matches(`flag\.\w+\((?:&[\w.]+, )?"([a-z.-]+)"`, read(t, "../arcflow-exporter/main.go"))
	compare(t, "docs/exporter.md", code, matches("(?m)^\\| `--([a-z.-]+)`", read(t, "../../docs/exporter.md")))
}

func read(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func matches(pattern, s string) []string {
	var out []string
	for _, m := range regexp.MustCompile(pattern).FindAllStringSubmatch(s, -1) {
		out = append(out, m[1])
	}
	return out
}

func compare(t *testing.T, guide string, code, documented []string) {
	t.Helper()
	if len(code) == 0 {
		t.Fatal("found no names in the code; the pattern is stale")
	}
	slices.Sort(code)
	code = slices.Compact(code)
	for _, n := range code {
		if !slices.Contains(documented, n) {
			t.Errorf("%s does not list %s", guide, n)
		}
	}
	for _, n := range documented {
		if !slices.Contains(code, n) {
			t.Errorf("%s lists %s, which the code does not have", guide, n)
		}
	}
}
