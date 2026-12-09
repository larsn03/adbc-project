package main

import "testing"

func TestDashboardURL(t *testing.T) {
	for addr, want := range map[string]string{
		":8080":          "http://localhost:8080/",
		"127.0.0.1:8099": "http://127.0.0.1:8099/",
		"0.0.0.0:9000":   "http://localhost:9000/",
		"[::]:8080":      "http://localhost:8080/",
	} {
		if got := dashboardURL(addr); got != want {
			t.Errorf("dashboardURL(%q) = %q, want %q", addr, got, want)
		}
	}
}
