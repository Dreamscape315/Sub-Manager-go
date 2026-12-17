package web

import (
	"html/template"
	"net/url"
	"strings"
	"time"

	"github.com/akatsukisky/sub-manager-go/internal/service"
)

// Presentation-only helpers for the audit page: UA parsing, location
// splitting, consecutive-row merging and summary stats. Nothing here touches
// persistence or changes what gets recorded.

// UAInfo is a human-friendly reading of a raw User-Agent string.
type UAInfo struct {
	Name    string
	Version string
	Icon    string // tabler icon class suffix, e.g. "brand-apple"
	Kind    string // "client", "browser", "tool", "bot", "empty", "other"
	Raw     string
}

type uaRule struct {
	match   func(lower string) bool
	name    string
	icon    string
	kind    string
	verFrom string // token (lowercase) after which the version follows; "" = none
}

func hasPrefix(p string) func(string) bool {
	return func(s string) bool { return strings.HasPrefix(s, p) }
}
func contains(p string) func(string) bool {
	return func(s string) bool { return strings.Contains(s, p) }
}

var uaRules = []uaRule{
	{contains("telegrambot"), "Telegram 链接预览", "brand-telegram", "bot", ""},
	{hasPrefix("stash/"), "Stash", "brand-apple", "client", "stash/"},
	{contains("clash-verge/"), "Clash Verge", "device-desktop", "client", "clash-verge/"},
	{contains("clashmetaforandroid"), "Clash Meta Android", "brand-android", "client", "clashmetaforandroid/"},
	{contains("flclash"), "FlClash", "device-desktop", "client", "flclash/"},
	{contains("mihomo"), "mihomo", "router", "client", "mihomo/"},
	{contains("clash.meta"), "Clash Meta", "router", "client", ""},
	{contains("quantumult"), "Quantumult X", "brand-apple", "client", ""},
	{contains("shadowrocket"), "Shadowrocket", "brand-apple", "client", "shadowrocket/"},
	{contains("surge"), "Surge", "brand-apple", "client", "surge/"},
	{contains("loon"), "Loon", "brand-apple", "client", "loon/"},
	{contains("sing-box"), "sing-box", "box", "client", "sing-box/"},
	{func(s string) bool { return s == "clash" || strings.HasPrefix(s, "clash/") }, "Clash", "router", "client", "clash/"},
	{hasPrefix("curl/"), "curl", "terminal-2", "tool", "curl/"},
	{hasPrefix("wget/"), "wget", "terminal-2", "tool", "wget/"},
	{contains("python-requests"), "Python requests", "terminal-2", "tool", "python-requests/"},
	{contains("go-http-client"), "Go HTTP", "terminal-2", "tool", ""},
	{contains("edg/"), "Edge 浏览器", "world-www", "browser", ""},
	{contains("firefox/"), "Firefox 浏览器", "world-www", "browser", ""},
	{contains("chrome/"), "Chrome 浏览器", "world-www", "browser", ""},
	{contains("safari/"), "Safari 浏览器", "world-www", "browser", ""},
	{hasPrefix("mozilla/"), "浏览器", "world-www", "browser", ""},
}

func parseUA(raw string) UAInfo {
	ua := strings.TrimSpace(raw)
	if ua == "" {
		return UAInfo{Name: "空 UA", Icon: "help-circle", Kind: "empty"}
	}
	lower := strings.ToLower(ua)
	for _, r := range uaRules {
		if !r.match(lower) {
			continue
		}
		info := UAInfo{Name: r.name, Icon: r.icon, Kind: r.kind, Raw: ua}
		if r.verFrom != "" {
			info.Version = versionAfter(ua, lower, r.verFrom)
		}
		return info
	}
	// Unknown: show the first product token.
	name := ua
	if i := strings.IndexAny(name, "/ ("); i > 0 {
		name = name[:i]
	}
	if len(name) > 24 {
		name = name[:24] + "…"
	}
	return UAInfo{Name: name, Version: versionAfter(ua, lower, strings.ToLower(name)+"/"), Icon: "app-window", Kind: "other", Raw: ua}
}

func versionAfter(ua, lower, token string) string {
	i := strings.Index(lower, token)
	if i < 0 {
		return ""
	}
	rest := ua[i+len(token):]
	end := strings.IndexAny(rest, " ;()")
	if end >= 0 {
		rest = rest[:end]
	}
	rest = strings.TrimPrefix(strings.TrimPrefix(rest, "v"), "V")
	if len(rest) > 16 {
		rest = rest[:16]
	}
	return rest
}

// LocParts splits the service's "国家 省 市 · 运营商" string into a place
// (country name dropped when a country code is shown separately) and an ISP.
type LocParts struct {
	Place string
	ISP   string
}

func splitLocation(loc, countryCode string) LocParts {
	loc = strings.TrimSpace(loc)
	if loc == "" {
		return LocParts{}
	}
	place, isp := loc, ""
	if i := strings.Index(loc, " · "); i >= 0 {
		place, isp = loc[:i], loc[i+len(" · "):]
	}
	if countryCode != "" {
		if fields := strings.Fields(place); len(fields) > 1 {
			place = strings.Join(fields[1:], " ")
		}
	}
	return LocParts{Place: place, ISP: isp}
}

// auditLogRow is one rendered row: consecutive identical pulls (same profile,
// IP, UA and outcome) are folded together so hourly auto-updates don't flood
// the table.
type auditLogRow struct {
	service.EnrichedAccessLog
	Count   int
	FirstAt time.Time // oldest pull in the folded run (CreatedAt is the newest)
}

func foldLogRows(logs []service.EnrichedAccessLog, fold bool) []auditLogRow {
	rows := make([]auditLogRow, 0, len(logs))
	for _, l := range logs {
		if fold && len(rows) > 0 {
			last := &rows[len(rows)-1]
			if last.Slug == l.Slug && last.ClientIP == l.ClientIP && last.UserAgent == l.UserAgent &&
				last.StatusCode == l.StatusCode && last.Blocked == l.Blocked {
				last.Count++
				last.FirstAt = l.CreatedAt
				continue
			}
		}
		rows = append(rows, auditLogRow{EnrichedAccessLog: l, Count: 1, FirstAt: l.CreatedAt})
	}
	return rows
}

// auditStats summarizes the last 24 hours for the strip above the log table.
type auditStats struct {
	Pulls     int
	UniqueIPs int
	Unknown   int
	Failed    int // 404 + blocked
}

func buildAuditStats(logs []service.EnrichedAccessLog) auditStats {
	var s auditStats
	ips := make(map[string]bool)
	for _, l := range logs {
		s.Pulls++
		ips[l.ClientIP] = true
		if l.KnownName == "" {
			s.Unknown++
		}
		if l.Blocked || l.StatusCode != 200 {
			s.Failed++
		}
	}
	s.UniqueIPs = len(ips)
	return s
}

// fingerprintGroup groups client fingerprints under their profile.
type fingerprintGroup struct {
	Slug    string
	Missing bool // slug isn't an existing profile (stale subscription URL, scanner, typo)
	Pulls   int
	Items   []service.ClientFingerprint
}

func groupFingerprints(fps []service.ClientFingerprint, existing map[string]bool) []fingerprintGroup {
	var groups []fingerprintGroup
	idx := make(map[string]int)
	for _, fp := range fps {
		i, ok := idx[fp.Slug]
		if !ok {
			groups = append(groups, fingerprintGroup{Slug: fp.Slug, Missing: !existing[fp.Slug]})
			i = len(groups) - 1
			idx[fp.Slug] = i
		}
		groups[i].Pulls += fp.Count
		groups[i].Items = append(groups[i].Items, fp)
	}
	// Existing profiles first, then stale/unknown slugs; keep the incoming order otherwise.
	ordered := make([]fingerprintGroup, 0, len(groups))
	for _, g := range groups {
		if !g.Missing {
			ordered = append(ordered, g)
		}
	}
	for _, g := range groups {
		if g.Missing {
			ordered = append(ordered, g)
		}
	}
	return ordered
}

// auditQuery builds a safe query string for links that keep the current filters.
func auditQuery(pairs ...string) template.URL {
	v := url.Values{}
	for i := 0; i+1 < len(pairs); i += 2 {
		if pairs[i+1] != "" {
			v.Set(pairs[i], pairs[i+1])
		}
	}
	return template.URL(v.Encode())
}

var knownSourceTypeLabels = map[string]string{
	"DDNS":      "DDNS",
	"IP":        "IP / 网段",
	"REGION_UA": "地区 + UA",
}

func knownSourceTypeLabel(t string) string {
	if l, ok := knownSourceTypeLabels[t]; ok {
		return l
	}
	return t
}
