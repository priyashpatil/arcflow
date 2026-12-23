package main

import (
	"slices"
	"testing"
)

func TestIconOrigins(t *testing.T) {
	got, err := origins("https://cdn.jsdelivr.net/gh/x/svg", []string{"https://Icons.example.com/", "https:"})
	if want := []string{"https://cdn.jsdelivr.net", "https://icons.example.com", "https:"}; err != nil || !slices.Equal(got, want) {
		t.Errorf("origins = %v, %v; want %v", got, err, want)
	}
	if got, _ := origins("/icons", nil); len(got) != 0 {
		t.Errorf("a same-server icon base added %v", got)
	}
	if _, err := origins("", []string{"https://icons.example.com/svg"}); err == nil {
		t.Error("an origin with a path was accepted")
	}
}
