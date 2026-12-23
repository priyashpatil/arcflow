package view

import (
	_ "embed"
	"strings"
)

// The dashboard-icons SVG names at one upstream commit. To move to a newer
// commit, change it here and run go generate ./internal/view.
//
//go:generate go run ./iconsgen a3b1928ca23eb004d33577c7473474aeb0d58bef dashboard-icons.txt
//go:embed dashboard-icons.txt
var iconList string

// iconCommit is the commit the list was read at, from its first line.
var iconCommit, iconNames = parseIcons(iconList)

// DefaultIconBase serves the listed icons, pinned to the listed commit so no
// name the server guesses can disappear.
var DefaultIconBase = "https://cdn.jsdelivr.net/gh/homarr-labs/dashboard-icons@" + iconCommit + "/svg"

func parseIcons(s string) (string, map[string]bool) {
	head, rest, _ := strings.Cut(s, "\n")
	names := map[string]bool{}
	for _, n := range strings.Split(rest, "\n") {
		if n != "" {
			names[n] = true
		}
	}
	return strings.TrimPrefix(head, "# dashboard-icons "), names
}
