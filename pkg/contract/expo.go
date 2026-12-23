package contract

import (
	"io"
	"slices"
	"strconv"
	"strings"
)

// Type is a Prometheus metric type in the text exposition format.
type Type string

const (
	Gauge   Type = "gauge"
	Counter Type = "counter"
)

// Labels is one series' label set.
type Labels map[string]string

// Writer collects samples and writes them in the Prometheus text exposition
// format, grouped by metric and sorted, so output is stable between scrapes.
type Writer struct {
	types   map[string]Type
	samples map[string][]sample
}

type sample struct {
	labels string
	value  float64
}

// NewWriter returns an empty Writer.
func NewWriter() *Writer {
	return &Writer{types: map[string]Type{}, samples: map[string][]sample{}}
}

// Add records one sample of metric name with the given labels.
func (w *Writer) Add(name string, t Type, labels Labels, value float64) {
	w.types[name] = t
	w.samples[name] = append(w.samples[name], sample{formatLabels(labels), value})
}

// Len reports how many samples were added.
func (w *Writer) Len() int {
	n := 0
	for _, s := range w.samples {
		n += len(s)
	}
	return n
}

// WriteTo writes every sample.
func (w *Writer) WriteTo(out io.Writer) (int64, error) {
	var b strings.Builder
	names := make([]string, 0, len(w.samples))
	for name := range w.samples {
		names = append(names, name)
	}
	slices.Sort(names)
	for _, name := range names {
		b.WriteString("# TYPE " + name + " " + string(w.types[name]) + "\n")
		ss := w.samples[name]
		slices.SortFunc(ss, func(a, b sample) int { return strings.Compare(a.labels, b.labels) })
		for _, s := range ss {
			b.WriteString(name)
			b.WriteString(s.labels)
			b.WriteByte(' ')
			b.WriteString(strconv.FormatFloat(s.value, 'g', -1, 64))
			b.WriteByte('\n')
		}
	}
	n, err := io.WriteString(out, b.String())
	return int64(n), err
}

func formatLabels(labels Labels) string {
	if len(labels) == 0 {
		return ""
	}
	keys := make([]string, 0, len(labels))
	for k := range labels {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	var b strings.Builder
	b.WriteByte('{')
	for i, k := range keys {
		if i > 0 {
			b.WriteByte(',')
		}
		b.WriteString(k)
		b.WriteString(`="`)
		b.WriteString(labelEscaper.Replace(strings.ToValidUTF8(labels[k], "")))
		b.WriteByte('"')
	}
	b.WriteByte('}')
	return b.String()
}

var labelEscaper = strings.NewReplacer(`\`, `\\`, `"`, `\"`, "\n", `\n`)
