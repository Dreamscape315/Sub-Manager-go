package service

import (
	"net/http"
	"path/filepath"
	"testing"
	"time"

	"github.com/akatsukisky/sub-manager-go/internal/domain"
)

func TestExtractClientIP(t *testing.T) {
	req, _ := http.NewRequest("GET", "/profile/sky", nil)
	req.RemoteAddr = "172.70.215.107:45123"
	req.Header.Set("X-Forwarded-For", "1.1.1.1, 172.70.215.107")
	req.Header.Set("CF-Connecting-IP", "27.201.229.9")

	if got := ExtractClientIP(req); got != "27.201.229.9" {
		t.Fatalf("want 27.201.229.9, got %q", got)
	}

	req.Header.Del("CF-Connecting-IP")
	if got := ExtractClientIP(req); got != "1.1.1.1" {
		t.Fatalf("want 1.1.1.1, got %q", got)
	}

	req.Header.Del("X-Forwarded-For")
	req.RemoteAddr = "[2408:8215:4b19:56a0::1]:54321"
	if got := ExtractClientIP(req); got != "2408:8215:4b19:56a0::1" {
		t.Fatalf("want IPv6, got %q", got)
	}
}

func TestMatchIPPattern(t *testing.T) {
	cases := []struct {
		ip      string
		pattern string
		want    bool
	}{
		{"27.201.229.9", "27.201.229.9", true},
		{"27.201.229.10", "27.201.229.9", false},
		{"141.11.146.95", "141.11.146.0/24", true},
		{"141.11.147.1", "141.11.146.0/24", false},
		{"2408:8215:4b19:56a0::1", "2408:8215:4b19::/48", true},
	}
	for _, tc := range cases {
		if got := MatchIPPattern(tc.ip, tc.pattern); got != tc.want {
			t.Errorf("MatchIPPattern(%q, %q) = %v, want %v", tc.ip, tc.pattern, got, tc.want)
		}
	}
}

func TestCheckBlockedScope(t *testing.T) {
	db, err := domain.Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	defer db.Close()

	repo := domain.NewAuditRepo(db)
	svc := NewAuditService(repo, nil)

	_ = repo.UpsertIPBlock(&domain.IPBlock{Pattern: "1.2.3.4", Slug: "flamingo", Note: "test", Enabled: true})
	_ = repo.UpsertIPBlock(&domain.IPBlock{Pattern: "10.20.30.0/24", Slug: "", Note: "global", Enabled: true})

	if blocked, _ := svc.CheckBlocked("1.2.3.4", "flamingo"); !blocked {
		t.Fatal("expected 1.2.3.4 blocked on flamingo")
	}
	if blocked, _ := svc.CheckBlocked("1.2.3.4", "sky"); blocked {
		t.Fatal("expected 1.2.3.4 NOT blocked on sky")
	}
	if blocked, _ := svc.CheckBlocked("10.20.30.99", "sky"); !blocked {
		t.Fatal("expected 10.20.30.99 globally blocked")
	}
}

func TestMatchKnownSourceAndFingerprints(t *testing.T) {
	sources := []domain.KnownSource{
		{ID: 1, Name: "国内家宽", MatchType: domain.KnownSourceDDNS, MatchValue: "home.example.com", ResolvedIPs: "27.201.229.9", Enabled: true},
		{ID: 2, Name: "我的手机", MatchType: domain.KnownSourceRegionUA, CountryFilter: "JP", MatchValue: "Stash/5.1", Enabled: true},
	}
	geoMap := map[string]domain.IPGeo{
		"27.201.229.9": {IP: "27.201.229.9", Country: "中国", Region: "山东", City: "泰安", ISP: "联通"},
		"9.9.9.9":      {IP: "9.9.9.9", Country: "美国", Region: "加州", City: "洛杉矶", ISP: "Unknown"},
	}

	now := time.Now().UTC()
	logs := []domain.AccessLog{
		{Slug: "sky", ClientIP: "27.201.229.9", Country: "CN", UserAgent: "clash.meta", StatusCode: 200, CreatedAt: now.Add(-1 * time.Hour)},
		{Slug: "sky", ClientIP: "9.9.9.9", Country: "US", UserAgent: "curl/8.0", StatusCode: 200, CreatedAt: now.Add(-10 * time.Minute)},
	}

	fps := BuildClientFingerprints(logs, geoMap, sources, now)
	if len(fps) != 2 {
		t.Fatalf("expected 2 fingerprints, got %d", len(fps))
	}
	// Sorted by LastSeenAt desc: unknown US curl first, known DDNS home second.
	if !fps[0].IsNew || fps[0].KnownName != "" {
		t.Fatalf("expected unknown recent fingerprint flagged IsNew, got %+v", fps[0])
	}
	if fps[1].IsNew || fps[1].KnownName != "国内家宽" {
		t.Fatalf("expected DDNS fingerprint tagged 国内家宽 and not IsNew, got %+v", fps[1])
	}
}

func TestSplitZXIncCountry(t *testing.T) {
	c, r, city := splitZXIncCountry("中国–山东–泰安")
	if c != "中国" || r != "山东" || city != "泰安" {
		t.Fatalf("unexpected split: %q %q %q", c, r, city)
	}
}
