package web

import (
	"testing"
	"time"

	"github.com/akatsukisky/sub-manager-go/internal/domain"
	"github.com/akatsukisky/sub-manager-go/internal/service"
)

func TestParseUA(t *testing.T) {
	cases := []struct{ ua, name, ver, kind string }{
		{"Stash/5.1.0 Clash/1.11.0", "Stash", "5.1.0", "client"},
		{"clash-verge/v2.5.10", "Clash Verge", "2.5.10", "client"},
		{"clash.meta", "Clash Meta", "", "client"},
		{"Clash", "Clash", "", "client"},
		{"Quantumultx", "Quantumult X", "", "client"},
		{"curl/8.7.1", "curl", "8.7.1", "tool"},
		{"TelegramBot (like TwitterBot)", "Telegram 链接预览", "", "bot"},
		{"Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 Chrome/131.0 Safari/537.36", "Chrome 浏览器", "", "browser"},
		{"", "空 UA", "", "empty"},
		{"SomeTool/1.2 extra", "SomeTool", "1.2", "other"},
	}
	for _, c := range cases {
		got := parseUA(c.ua)
		if got.Name != c.name || got.Version != c.ver || got.Kind != c.kind {
			t.Errorf("parseUA(%q) = %+v, want name=%q ver=%q kind=%q", c.ua, got, c.name, c.ver, c.kind)
		}
	}
}

func TestSplitLocation(t *testing.T) {
	got := splitLocation("中国 山东 泰安 · 联通", "CN")
	if got.Place != "山东 泰安" || got.ISP != "联通" {
		t.Errorf("got %+v", got)
	}
	got = splitLocation("JP", "")
	if got.Place != "JP" || got.ISP != "" {
		t.Errorf("got %+v", got)
	}
}

func TestFoldLogRows(t *testing.T) {
	t0 := time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC)
	mk := func(slug, ip string, min int) service.EnrichedAccessLog {
		return service.EnrichedAccessLog{AccessLog: domain.AccessLog{
			Slug: slug, ClientIP: ip, UserAgent: "clash.meta", StatusCode: 200,
			CreatedAt: t0.Add(time.Duration(min) * time.Minute)}}
	}
	// Newest first, as the repo returns them.
	logs := []service.EnrichedAccessLog{mk("sky", "1.1.1.1", 120), mk("sky", "1.1.1.1", 60), mk("nicui", "1.1.1.1", 30), mk("sky", "1.1.1.1", 0)}

	rows := foldLogRows(logs, true)
	if len(rows) != 3 || rows[0].Count != 2 || !rows[0].FirstAt.Equal(t0.Add(60*time.Minute)) {
		t.Fatalf("fold: got %d rows, first=%+v", len(rows), rows[0])
	}
	if rows := foldLogRows(logs, false); len(rows) != 4 {
		t.Fatalf("no fold: got %d rows", len(rows))
	}
}
