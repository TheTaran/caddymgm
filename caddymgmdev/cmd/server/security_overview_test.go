package main

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestSecurityTrendSpecForPeriod(t *testing.T) {
	tests := []struct {
		period    string
		canonical string
		window    time.Duration
		bucket    time.Duration
	}{
		{"", "1d", 24 * time.Hour, time.Hour},
		{"1h", "1h", time.Hour, 5 * time.Minute},
		{"6h", "6h", 6 * time.Hour, 15 * time.Minute},
		{"1d", "1d", 24 * time.Hour, time.Hour},
		{"7d", "7d", 7 * 24 * time.Hour, 6 * time.Hour},
		{"30d", "30d", 30 * 24 * time.Hour, 24 * time.Hour},
	}
	for _, test := range tests {
		period, spec, err := securityTrendSpecForPeriod(test.period)
		if err != nil || period != test.canonical || spec.window != test.window || spec.bucketDuration != test.bucket {
			t.Fatalf("period %q: got period=%q spec=%+v err=%v", test.period, period, spec, err)
		}
	}
	if _, _, err := securityTrendSpecForPeriod("2h"); err == nil {
		t.Fatal("expected an invalid period error")
	}
}

func TestSecurityTrendBucketsShowActualCoverage(t *testing.T) {
	now := time.Date(2026, time.January, 2, 12, 3, 15, 0, time.UTC)
	_, spec, err := securityTrendSpecForPeriod("1h")
	if err != nil {
		t.Fatal(err)
	}
	_, points := securityTrendBuckets(now, spec)
	if len(points) != 13 {
		t.Fatalf("got %d buckets, want 13", len(points))
	}
	if !points[0].Partial || points[0].CoverageStart != "2026-01-02T11:03:15Z" || points[0].CoverageEnd != "2026-01-02T11:05:00Z" {
		t.Fatalf("first bucket coverage = %+v", points[0])
	}
	if points[1].Partial {
		t.Fatalf("full bucket marked partial: %+v", points[1])
	}
	last := points[len(points)-1]
	if !last.Partial || last.CoverageStart != "2026-01-02T12:00:00Z" || last.CoverageEnd != "2026-01-02T12:03:15Z" {
		t.Fatalf("last bucket coverage = %+v", last)
	}
}

func TestSecurityTrendMatchesSummaryAndExcludesFutureAndLocalRequests(t *testing.T) {
	dir := t.TempDir()
	app := &App{
		configPath: filepath.Join(dir, "Caddyfile"), accessLogDir: dir, caddyLogDir: "/logs", webPort: "8080",
		settings: Settings{LogRetention: 100, HideLocalDashboardIPs: true, WebProtection: WebProtection{Enabled: true, BlockedIPs: []string{"198.51.100.3"}}},
	}
	site := Site{ID: "example.test", Address: "example.test", Mode: "proxy", Upstream: "http://app:3000", TLSMode: "off", Enabled: true, LogsEnabled: true}
	if err := app.save("", []Site{site}, ""); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	line := func(offset time.Duration, status int, ip string) string {
		return fmt.Sprintf("{\"ts\":%.6f,\"status\":%d,\"request\":{\"client_ip\":%q}}\n", float64(now.Add(offset).UnixNano())/1e9, status, ip)
	}
	logs := line(-10*time.Minute, 200, "203.0.113.10") + line(-5*time.Minute, 403, "198.51.100.3") + line(-5*time.Minute, 200, "10.0.0.5") + line(time.Minute, 200, "203.0.113.20") + line(-2*time.Hour, 200, "203.0.113.30")
	if err := os.WriteFile(accessLogPath(dir, site.ID), []byte(logs), 0o600); err != nil {
		t.Fatal(err)
	}
	result, err := app.securityOverview("1h", site.ID, true)
	if err != nil {
		t.Fatal(err)
	}
	requests, blocks := 0, 0
	for _, point := range result.Trends {
		requests += point.Requests
		blocks += point.Blocks
	}
	if result.Requests != 2 || requests != result.Requests || result.ManagedBlocks != 1 || blocks != result.ManagedBlocks {
		t.Fatalf("summary requests=%d blocks=%d; trend requests=%d blocks=%d", result.Requests, result.ManagedBlocks, requests, blocks)
	}
}
