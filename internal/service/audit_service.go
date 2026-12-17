package service

import (
	"net"
	"net/http"
	"net/netip"
	"sort"
	"strings"
	"time"

	"github.com/akatsukisky/sub-manager-go/internal/domain"
)

// AuditService handles client IP extraction, blocklist matching, access log
// recording, known-source tagging, and audit view aggregation.
type AuditService struct {
	repo *domain.AuditRepo
	geo  *GeoLookupService
}

func NewAuditService(repo *domain.AuditRepo, geo *GeoLookupService) *AuditService {
	return &AuditService{repo: repo, geo: geo}
}

// ExtractClientIP extracts the real client IP, prioritizing Cloudflare's
// CF-Connecting-IP header, then X-Forwarded-For, X-Real-IP, and RemoteAddr.
func ExtractClientIP(r *http.Request) string {
	candidates := []string{
		r.Header.Get("CF-Connecting-IP"),
		firstCSV(r.Header.Get("X-Forwarded-For")),
		r.Header.Get("X-Real-IP"),
		r.RemoteAddr,
	}
	for _, c := range candidates {
		if ip := normalizeIP(c); ip != "" {
			return ip
		}
	}
	return strings.TrimSpace(r.RemoteAddr)
}

// ExtractCountry extracts the ISO country code from Cloudflare's CF-IPCountry header.
func ExtractCountry(r *http.Request) string {
	cc := strings.ToUpper(strings.TrimSpace(r.Header.Get("CF-IPCountry")))
	if len(cc) > 8 {
		cc = cc[:8]
	}
	return cc
}

func firstCSV(v string) string {
	if idx := strings.IndexByte(v, ','); idx >= 0 {
		return v[:idx]
	}
	return v
}

func normalizeIP(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	if host, _, err := net.SplitHostPort(s); err == nil {
		s = host
	}
	s = strings.Trim(s, "[]")
	if addr, err := netip.ParseAddr(s); err == nil {
		return addr.Unmap().String()
	}
	return ""
}

// ValidateIPPattern validates a single IP address or CIDR prefix and returns
// its canonical string form.
func ValidateIPPattern(raw string) (string, bool) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return "", false
	}
	if strings.Contains(s, "/") {
		p, err := netip.ParsePrefix(s)
		if err != nil {
			return "", false
		}
		return p.Masked().String(), true
	}
	a, err := netip.ParseAddr(s)
	if err != nil {
		return "", false
	}
	return a.Unmap().String(), true
}

// MatchIPPattern reports whether ip matches pattern (either exact IP or CIDR).
func MatchIPPattern(ip, pattern string) bool {
	addr, err := netip.ParseAddr(strings.TrimSpace(ip))
	if err != nil {
		return false
	}
	addr = addr.Unmap()
	pat := strings.TrimSpace(pattern)
	if strings.Contains(pat, "/") {
		prefix, err := netip.ParsePrefix(pat)
		if err != nil {
			return false
		}
		return prefix.Contains(addr)
	}
	target, err := netip.ParseAddr(pat)
	if err != nil {
		return false
	}
	return addr == target.Unmap()
}

// CheckBlocked checks whether clientIP is blocked globally or for slug.
func (s *AuditService) CheckBlocked(clientIP, slug string) (bool, string) {
	blocks, err := s.repo.FindEnabledIPBlocks()
	if err != nil || len(blocks) == 0 {
		return false, ""
	}
	for _, b := range blocks {
		if b.Slug != "" && b.Slug != slug {
			continue
		}
		if MatchIPPattern(clientIP, b.Pattern) {
			reason := b.Pattern
			if b.Slug != "" {
				reason += " (" + b.Slug + ")"
			} else {
				reason += " (全局)"
			}
			if b.Note != "" {
				reason += ": " + b.Note
			}
			return true, reason
		}
	}
	return false, ""
}

// RecordAccess persists an access log row and triggers async geo lookup.
func (s *AuditService) RecordAccess(r *http.Request, slug, clientIP, country string, statusCode int, blocked bool, blockReason string) {
	ua := strings.TrimSpace(r.UserAgent())
	if len(ua) > 512 {
		ua = ua[:512]
	}
	entry := &domain.AccessLog{
		Slug:        slug,
		ClientIP:    clientIP,
		Country:     country,
		UserAgent:   ua,
		StatusCode:  statusCode,
		Blocked:     blocked,
		BlockReason: blockReason,
		Method:      r.Method,
		CreatedAt:   time.Now().UTC(),
	}
	_ = s.repo.InsertAccessLog(entry)
	if s.geo != nil {
		s.geo.EnsureAsync(clientIP, country)
	}
}

// MatchKnownSource finds the first enabled KnownSource matching a log entry.
func MatchKnownSource(sources []domain.KnownSource, ip, country, ua string, geo domain.IPGeo) *domain.KnownSource {
	locText := strings.ToLower(geo.DisplayLocation())
	uaLower := strings.ToLower(ua)
	ccUpper := strings.ToUpper(strings.TrimSpace(country))

	for i := range sources {
		src := &sources[i]
		if !src.Enabled {
			continue
		}
		switch src.MatchType {
		case domain.KnownSourceDDNS:
			for _, rip := range src.ResolvedIPList() {
				if MatchIPPattern(ip, rip) {
					return src
				}
			}
		case domain.KnownSourceIP:
			if MatchIPPattern(ip, src.MatchValue) {
				return src
			}
		case domain.KnownSourceRegionUA:
			if src.CountryFilter != "" && !strings.EqualFold(src.CountryFilter, ccUpper) {
				continue
			}
			if src.RegionFilter != "" && !strings.Contains(locText, strings.ToLower(src.RegionFilter)) {
				continue
			}
			if src.MatchValue != "" && !strings.Contains(uaLower, strings.ToLower(src.MatchValue)) {
				continue
			}
			// Require at least one non-empty condition so a blank rule doesn't match everything.
			if src.CountryFilter == "" && src.RegionFilter == "" && src.MatchValue == "" {
				continue
			}
			return src
		}
	}
	return nil
}

// EnrichedAccessLog combines a raw AccessLog with cached geo, known-source tag,
// and current block status for rendering.
type EnrichedAccessLog struct {
	domain.AccessLog
	Geo           domain.IPGeo
	Location      string
	IsHosting     bool
	KnownName     string
	KnownType     string
	IsBlockedNow  bool
}

// ClientFingerprint aggregates pulls by (Slug, Location/Country, UA).
type ClientFingerprint struct {
	Slug         string
	Location     string
	Geo          domain.IPGeo // most recent IP's geo (location shown for the group)
	Country      string
	UserAgent    string
	KnownName    string
	IsNew        bool // first seen within 48h and not matched by any KnownSource
	IsHosting    bool
	Count        int
	UniqueIPs    int
	SampleIP     string
	FirstSeenAt  time.Time
	LastSeenAt   time.Time
}

// IPProfileRelation summarizes cross-profile activity for a single IP.
type IPProfileRelation struct {
	IP           string
	Country      string
	Geo          domain.IPGeo
	Location     string
	IsHosting    bool
	KnownName    string
	IsBlockedNow bool     // blocked globally (every profile)
	BlockedSlugs []string // profiles this IP is blocked on individually
	TotalCount   int
	Slugs        []SlugCount
	UserAgents   []string
	FirstSeenAt  time.Time
	LastSeenAt   time.Time
}

type SlugCount struct {
	Slug  string
	Count int
}

// EnrichLogs attaches geo, known-source labels, and current block status to logs.
func (s *AuditService) EnrichLogs(logs []domain.AccessLog, geoMap map[string]domain.IPGeo, sources []domain.KnownSource, blocks []domain.IPBlock) []EnrichedAccessLog {
	out := make([]EnrichedAccessLog, 0, len(logs))
	for _, l := range logs {
		geo := geoMap[l.ClientIP]
		loc := geo.DisplayLocation()
		if loc == "" && l.Country != "" {
			loc = l.Country
		}
		if s.geo != nil && geo.IP == "" {
			s.geo.EnsureAsync(l.ClientIP, l.Country)
		}
		e := EnrichedAccessLog{
			AccessLog: l,
			Geo:       geo,
			Location:  loc,
			IsHosting: geo.IsHosting,
		}
		if matched := MatchKnownSource(sources, l.ClientIP, l.Country, l.UserAgent, geo); matched != nil {
			e.KnownName = matched.Name
			e.KnownType = matched.MatchType
		}
		for _, b := range blocks {
			if b.Enabled && (b.Slug == "" || b.Slug == l.Slug) && MatchIPPattern(l.ClientIP, b.Pattern) {
				e.IsBlockedNow = true
				break
			}
		}
		out = append(out, e)
	}
	return out
}

// BuildClientFingerprints groups all access logs into (Slug, network, UA)
// fingerprints and flags unrecognized combinations first seen within 48 hours.
// "Network" is IPGeo.NetworkKey: for cellular IPs it deliberately ignores the
// city (carrier NAT pools are province-wide, so a phone appears in a different
// city every hour), for broadband it keeps the city so a home's IPv4 and IPv6
// land together.
func BuildClientFingerprints(logs []domain.AccessLog, geoMap map[string]domain.IPGeo, sources []domain.KnownSource, now time.Time) []ClientFingerprint {
	type fpKey struct {
		slug string
		loc  string
		ua   string
	}
	type acc struct {
		fp  ClientFingerprint
		ips map[string]bool
	}
	grouped := make(map[fpKey]*acc)

	for _, l := range logs {
		geo := geoMap[l.ClientIP]
		loc := geo.DisplayLocation()
		if loc == "" {
			if l.Country != "" {
				loc = l.Country
			} else {
				loc = "未知地区"
			}
		}
		netKey := geo.NetworkKey()
		if netKey == "" {
			netKey = "?|" + loc
		}
		ua := l.UserAgent
		k := fpKey{slug: l.Slug, loc: netKey, ua: ua}
		a, ok := grouped[k]
		if !ok {
			a = &acc{
				fp: ClientFingerprint{
					Slug:        l.Slug,
					Location:    loc,
					Geo:         geo,
					Country:     l.Country,
					UserAgent:   ua,
					SampleIP:    l.ClientIP,
					FirstSeenAt: l.CreatedAt,
					LastSeenAt:  l.CreatedAt,
					IsHosting:   geo.IsHosting,
				},
				ips: make(map[string]bool),
			}
			grouped[k] = a
		}
		a.fp.Count++
		a.ips[l.ClientIP] = true
		if l.CreatedAt.Before(a.fp.FirstSeenAt) {
			a.fp.FirstSeenAt = l.CreatedAt
		}
		if l.CreatedAt.After(a.fp.LastSeenAt) {
			a.fp.LastSeenAt = l.CreatedAt
			a.fp.SampleIP = l.ClientIP
			a.fp.Geo = geo
			a.fp.Location = loc
			a.fp.Country = l.Country
			a.fp.IsHosting = geo.IsHosting
		}
		if a.fp.KnownName == "" {
			if m := MatchKnownSource(sources, l.ClientIP, l.Country, l.UserAgent, geo); m != nil {
				a.fp.KnownName = m.Name
			}
		}
	}

	cutoff := now.Add(-48 * time.Hour)
	out := make([]ClientFingerprint, 0, len(grouped))
	for _, a := range grouped {
		a.fp.UniqueIPs = len(a.ips)
		if a.fp.KnownName == "" && a.fp.FirstSeenAt.After(cutoff) {
			a.fp.IsNew = true
		}
		out = append(out, a.fp)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Slug != out[j].Slug {
			return out[i].Slug < out[j].Slug
		}
		return out[i].LastSeenAt.After(out[j].LastSeenAt)
	})
	return out
}

// BuildIPRelation builds the cross-profile summary card for a single IP.
func BuildIPRelation(ip string, logs []domain.AccessLog, geoMap map[string]domain.IPGeo, sources []domain.KnownSource, blocks []domain.IPBlock) *IPProfileRelation {
	if len(logs) == 0 {
		return nil
	}
	geo := geoMap[ip]
	rel := &IPProfileRelation{
		IP:          ip,
		Country:     logs[0].Country,
		Geo:         geo,
		Location:    geo.DisplayLocation(),
		IsHosting:   geo.IsHosting,
		TotalCount:  len(logs),
		FirstSeenAt: logs[0].CreatedAt,
		LastSeenAt:  logs[0].CreatedAt,
	}
	if rel.Location == "" && rel.Country != "" {
		rel.Location = rel.Country
	}

	slugCounts := make(map[string]int)
	uaSet := make(map[string]bool)
	for _, l := range logs {
		slugCounts[l.Slug]++
		if l.UserAgent != "" {
			uaSet[l.UserAgent] = true
		}
		if l.CreatedAt.Before(rel.FirstSeenAt) {
			rel.FirstSeenAt = l.CreatedAt
		}
		if l.CreatedAt.After(rel.LastSeenAt) {
			rel.LastSeenAt = l.CreatedAt
		}
		if rel.KnownName == "" {
			if m := MatchKnownSource(sources, l.ClientIP, l.Country, l.UserAgent, geo); m != nil {
				rel.KnownName = m.Name
			}
		}
	}
	for s, c := range slugCounts {
		rel.Slugs = append(rel.Slugs, SlugCount{Slug: s, Count: c})
	}
	sort.Slice(rel.Slugs, func(i, j int) bool { return rel.Slugs[i].Count > rel.Slugs[j].Count })
	for ua := range uaSet {
		rel.UserAgents = append(rel.UserAgents, ua)
	}
	sort.Strings(rel.UserAgents)

	for _, b := range blocks {
		if !b.Enabled || !MatchIPPattern(ip, b.Pattern) {
			continue
		}
		if b.Slug == "" {
			rel.IsBlockedNow = true
		} else {
			rel.BlockedSlugs = append(rel.BlockedSlugs, b.Slug)
		}
	}
	return rel
}
