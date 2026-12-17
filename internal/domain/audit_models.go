package domain

import (
	"strings"
	"time"
)

// AccessLog records a single client pull against /profile/{slug}.
type AccessLog struct {
	ID          int64
	Slug        string
	ClientIP    string
	Country     string
	UserAgent   string
	StatusCode  int
	Blocked     bool
	BlockReason string
	Method      string
	CreatedAt   time.Time
}

// AccessLogFilter controls filtering and pagination on GET /admin/audit.
type AccessLogFilter struct {
	Slug       string
	ClientIP   string
	StatusCode int  // 0 = any
	Blocked    *bool
	Limit      int
	Offset     int
}

// IPGeo caches online geolocation and ISP lookup results for an IP address.
type IPGeo struct {
	IP        string
	Country   string
	Region    string
	City      string
	ISP       string
	IsHosting bool
	Source    string
	UpdatedAt time.Time
}

// DisplayLocation formats a concise human-readable location + ISP string.
func (g IPGeo) DisplayLocation() string {
	var locParts []string
	if g.Country != "" {
		locParts = append(locParts, g.Country)
	}
	if g.Region != "" && g.Region != g.Country {
		locParts = append(locParts, g.Region)
	}
	if g.City != "" && g.City != g.Region && g.City != g.Country {
		locParts = append(locParts, g.City)
	}
	loc := strings.Join(locParts, " ")
	if g.ISP != "" {
		if loc != "" {
			return loc + " · " + g.ISP
		}
		return g.ISP
	}
	return loc
}

// KnownSourceType enumerates supported matching strategies for known sources.
const (
	KnownSourceDDNS      = "DDNS"
	KnownSourceIP        = "IP"
	KnownSourceRegionUA  = "REGION_UA"
)

// KnownSource tags recognized client sources (e.g. home DDNS, own VPS IP, or region+UA combo).
type KnownSource struct {
	ID             int64
	Name           string
	MatchType      string // DDNS, IP, REGION_UA
	MatchValue     string // hostname for DDNS, IP/CIDR for IP, UA substring for REGION_UA
	CountryFilter  string // optional ISO country code (e.g. CN, JP) for REGION_UA
	RegionFilter   string // optional substring matched against location/ISP for REGION_UA
	ResolvedIPs    string // comma-separated resolved IPs for DDNS
	LastResolvedAt time.Time
	Enabled        bool
	Note           string
	CreatedAt      time.Time
}

// ResolvedIPList returns non-empty trimmed IPs parsed from ResolvedIPs.
func (k KnownSource) ResolvedIPList() []string {
	if strings.TrimSpace(k.ResolvedIPs) == "" {
		return nil
	}
	parts := strings.Split(k.ResolvedIPs, ",")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if t := strings.TrimSpace(p); t != "" {
			out = append(out, t)
		}
	}
	return out
}

// IPBlock represents a single IP or CIDR blocklist entry, scoped globally (Slug == "")
// or to a specific profile slug.
type IPBlock struct {
	ID        int64
	Pattern   string // single IP or CIDR
	Slug      string // empty = global
	Note      string
	Enabled   bool
	CreatedAt time.Time
}
