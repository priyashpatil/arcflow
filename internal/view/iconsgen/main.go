// Command iconsgen writes the dashboard-icons SVG names at one upstream
// commit to a file, so the server guesses only icons that exist there.
// Usage: go run ./iconsgen <commit> <output file>; see icons.go.
package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"slices"
	"strings"
	"time"
)

func main() {
	if len(os.Args) != 3 {
		fmt.Fprintln(os.Stderr, "usage: iconsgen <commit> <output file>")
		os.Exit(2)
	}
	if err := run(os.Args[1], os.Args[2]); err != nil {
		fmt.Fprintln(os.Stderr, "iconsgen:", err)
		os.Exit(1)
	}
}

func run(commit, out string) error {
	url := "https://raw.githubusercontent.com/homarr-labs/dashboard-icons/" + commit + "/tree.json"
	fmt.Println("Reading the dashboard-icons file list at", commit)
	c := &http.Client{Timeout: time.Minute}
	resp, err := c.Get(url)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("%s: %s", url, resp.Status)
	}
	var tree struct {
		SVG []string `json:"svg"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&tree); err != nil {
		return fmt.Errorf("%s: %w", url, err)
	}
	var names []string
	for _, f := range tree.SVG {
		if n, ok := strings.CutSuffix(f, ".svg"); ok && n != "" && !strings.ContainsAny(n, "/\n") {
			names = append(names, n)
		}
	}
	if len(names) == 0 {
		return fmt.Errorf("%s lists no SVG icons", url)
	}
	slices.Sort(names)
	names = slices.Compact(names)
	body := "# dashboard-icons " + commit + "\n" + strings.Join(names, "\n") + "\n"
	if err := os.WriteFile(out, []byte(body), 0o644); err != nil {
		return err
	}
	fmt.Printf("Wrote %d icon names to %s\n", len(names), out)
	return nil
}
