package view

import (
	"fmt"
	"reflect"
	"strings"
)

// Text renders a view as an indented outline, one line per node with its
// outgoing links beneath it, for agents.
func (t *Topology) Text() string {
	var sb strings.Builder
	children := map[string][]Node{}
	byID := map[string]Node{}
	for _, n := range t.Nodes {
		byID[n.ID] = n
		p := ""
		if n.ParentID != nil {
			p = *n.ParentID
		}
		children[p] = append(children[p], n)
	}
	out := map[string][]Edge{}
	for _, e := range t.Edges {
		out[e.Source] = append(out[e.Source], e)
	}
	indent := 0
	if t.Parent != nil {
		fmt.Fprintf(&sb, "%s (%s)\n", t.Parent.Name, strings.SplitN(t.Parent.Key, ":", 2)[0])
		indent = 1
	}
	var walk func(id string, depth int)
	walk = func(id string, depth int) {
		for _, n := range children[id] {
			pad := strings.Repeat("  ", depth)
			detail := n.Type
			if n.Status != StatusHealthy {
				detail += ", " + n.Status
			}
			if n.Role != "" {
				detail += ", " + n.Role
			}
			if n.Collapsed {
				detail += fmt.Sprintf(", %d inside", n.ChildCount)
			}
			fmt.Fprintf(&sb, "%s%s (%s)\n", pad, n.Name, detail)
			for _, e := range out[n.ID] {
				via := ""
				if len(e.Via) > 0 {
					via = "  via " + strings.Join(e.Via, ",")
				}
				fmt.Fprintf(&sb, "%s  -> %s  %s%s  %s\n", pad, byID[e.Target].Name, strings.Join(e.Ports, ","), via, rate(e.RateBps))
			}
			walk(n.ID, depth+1)
		}
	}
	walk("", indent)
	for _, a := range t.Alerts {
		if a.NodeID == nil {
			fmt.Fprintf(&sb, "alert %s (%s) not on any node\n", a.Name, a.Severity)
		}
	}
	return sb.String()
}

func rate(bps float64) string {
	switch {
	case bps >= 1e6:
		return fmt.Sprintf("%.1f MB/s", bps/1e6)
	case bps >= 1e3:
		return fmt.Sprintf("%.0f kB/s", bps/1e3)
	default:
		return fmt.Sprintf("%.0f B/s", bps)
	}
}

// Patch is the change between two views of one subscription.
type Patch struct {
	Revision         int64         `json:"revision"`
	PreviousRevision int64         `json:"previous_revision"`
	Nodes            Changes[Node] `json:"nodes"`
	Edges            Changes[Edge] `json:"edges"`
}

// Changes lists upserted items and removed view IDs.
type Changes[T any] struct {
	Upsert []T      `json:"upsert"`
	Remove []string `json:"remove"`
}

// Diff returns the patch from old to new. ok is false when something a patch
// cannot carry changed (the path, depth, layout, truncation, or alerts), so
// the subscriber needs a new snapshot; empty reports no change at all.
func Diff(old, cur *Topology) (p Patch, ok, empty bool) {
	if !reflect.DeepEqual(old.Path, cur.Path) || old.Depth != cur.Depth || old.Layout != cur.Layout ||
		old.Truncated != cur.Truncated || old.Warming != cur.Warming || !reflect.DeepEqual(old.Alerts, cur.Alerts) {
		return p, false, false
	}
	p.Nodes = diff(old.Nodes, cur.Nodes, func(n Node) string { return n.ID })
	p.Edges = diff(old.Edges, cur.Edges, func(e Edge) string { return e.ID })
	empty = len(p.Nodes.Upsert)+len(p.Nodes.Remove)+len(p.Edges.Upsert)+len(p.Edges.Remove) == 0
	return p, true, empty
}

func diff[T any](old, cur []T, id func(T) string) Changes[T] {
	c := Changes[T]{Upsert: []T{}, Remove: []string{}}
	prev := map[string]T{}
	for _, x := range old {
		prev[id(x)] = x
	}
	seen := map[string]bool{}
	for _, x := range cur {
		seen[id(x)] = true
		if o, ok := prev[id(x)]; !ok || !reflect.DeepEqual(o, x) {
			c.Upsert = append(c.Upsert, x)
		}
	}
	for _, x := range old {
		if !seen[id(x)] {
			c.Remove = append(c.Remove, id(x))
		}
	}
	return c
}
