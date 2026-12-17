package service

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/akatsukisky/sub-manager-go/internal/domain"
)

const geoCacheTTL = 7 * 24 * time.Hour

// GeoLookupService asynchronously resolves IP geolocation & ISP information
// using online APIs and caches results in SQLite.
// Routing:
//   - CN (China) IPs (both IPv4 and IPv6): ip.zxinc.org (accurate city + ISP in UTF-8), fallback ip-api.com
//   - Non-CN IPs: ip-api.com (accurate global city/ISP + hosting flag), fallback ip.zxinc.org
type GeoLookupService struct {
	repo   *domain.AuditRepo
	client *http.Client

	mu       sync.Mutex
	inFlight map[string]bool

	apiMu   sync.Mutex // spaces out ip-api.com calls (free tier: 45 req/min)
	apiLast time.Time
	queue   chan geoJob
	cancel  context.CancelFunc
	wg      sync.WaitGroup
}

type geoJob struct {
	ip      string
	country string
}

func NewGeoLookupService(repo *domain.AuditRepo) *GeoLookupService {
	return &GeoLookupService{
		repo:     repo,
		client:   &http.Client{Timeout: 8 * time.Second},
		inFlight: make(map[string]bool),
		queue:    make(chan geoJob, 256),
	}
}

func (s *GeoLookupService) Start(parent context.Context) {
	ctx, cancel := context.WithCancel(parent)
	s.cancel = cancel
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		for {
			select {
			case <-ctx.Done():
				return
			case job := <-s.queue:
				s.processJob(ctx, job)
			}
		}
	}()
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		s.backfillNetType(ctx)
	}()
}

// backfillNetType re-looks-up cached IPs from before network-type
// classification existed, so old rows get cellular/broadband + ASN too.
func (s *GeoLookupService) backfillNetType(ctx context.Context) {
	ips, err := s.repo.ListUnclassifiedGeoIPs()
	if err != nil || len(ips) == 0 {
		return
	}
	slog.Info("geo backfill: classifying cached IPs", "count", len(ips))
	for _, ip := range ips {
		s.mu.Lock()
		busy := s.inFlight[ip]
		if !busy {
			s.inFlight[ip] = true
		}
		s.mu.Unlock()
		if busy {
			continue
		}
		select {
		case <-ctx.Done():
			return
		case s.queue <- geoJob{ip: ip}:
		}
	}
}

func (s *GeoLookupService) Stop() {
	if s.cancel != nil {
		s.cancel()
	}
	s.wg.Wait()
}

// EnsureAsync schedules an asynchronous lookup if the IP is public and not
// freshly cached. Never blocks the HTTP response path.
func (s *GeoLookupService) EnsureAsync(ip, country string) {
	addr, err := netip.ParseAddr(strings.TrimSpace(ip))
	if err != nil || !isPublicAddr(addr) {
		return
	}
	normIP := addr.String()

	if cached, err := s.repo.GetIPGeo(normIP); err == nil && cached != nil {
		fresh := time.Since(cached.UpdatedAt) < geoCacheTTL
		if cached.NetType == "" && time.Since(cached.UpdatedAt) > time.Hour {
			fresh = false
		}
		if fresh {
			return
		}
	}

	s.mu.Lock()
	if s.inFlight[normIP] {
		s.mu.Unlock()
		return
	}
	s.inFlight[normIP] = true
	s.mu.Unlock()

	select {
	case s.queue <- geoJob{ip: normIP, country: strings.ToUpper(strings.TrimSpace(country))}:
	default:
		s.mu.Lock()
		delete(s.inFlight, normIP)
		s.mu.Unlock()
	}
}

func (s *GeoLookupService) processJob(ctx context.Context, job geoJob) {
	defer func() {
		s.mu.Lock()
		delete(s.inFlight, job.ip)
		s.mu.Unlock()
	}()

	geo, err := s.Lookup(ctx, job.ip, job.country)
	if err != nil {
		slog.Debug("geo lookup failed", "ip", job.ip, "err", err)
		return
	}
	if err := s.repo.UpsertIPGeo(geo); err != nil {
		slog.Warn("failed to persist ip geo cache", "ip", job.ip, "err", err)
	}
}

// Lookup performs a live online lookup for a single IP.
//
// ip-api.com is always asked (ASN, hosting flag and - for IPv4 - a reliable
// "mobile" flag). For Chinese IPs the location text comes from ip.zxinc.org,
// whose IPv6 entries also say whether the address is cellular
// ("无线基站网络") or fixed broadband ("公众宽带"). Measured on real logs
// (2026-12-17): ip-api's mobile flag is right for Chinese IPv4 but wrong for
// IPv6, and zxinc labels IPv6 but not IPv4 - so each covers the other's gap.
func (s *GeoLookupService) Lookup(ctx context.Context, ip, countryHint string) (domain.IPGeo, error) {
	v6 := domain.IsIPv6(ip)
	api, mobile, apiErr := s.lookupIPAPI(ctx, ip)
	china := strings.EqualFold(countryHint, "CN") || (apiErr == nil && api.Country == "中国")

	var zx domain.IPGeo
	var zxErr error = fmt.Errorf("not queried")
	if china {
		zx, zxErr = s.lookupZXInc(ctx, ip)
	}

	var g domain.IPGeo
	switch {
	case china && zxErr == nil && (zx.Region != "" || zx.ISP != ""):
		g = zx
	case apiErr == nil && api.Country != "":
		g = api
	case zxErr == nil && (zx.Region != "" || zx.ISP != ""):
		g = zx
	default:
		return domain.IPGeo{}, fmt.Errorf("all geo providers failed for %s (ip-api: %v, zxinc: %v)", ip, apiErr, zxErr)
	}
	if apiErr == nil {
		g.ASN = api.ASN
		g.IsHosting = api.IsHosting
	}

	switch {
	case g.IsHosting:
		g.NetType = domain.NetHosting
	case v6 && china && zxErr == nil && domain.NetTypeFromISPLabel(zx.ISP) != "":
		g.NetType = domain.NetTypeFromISPLabel(zx.ISP)
	case apiErr == nil && mobile && !v6:
		g.NetType = domain.NetCellular
	case v6 && !china && strings.Contains(strings.ToLower(g.ISP), "mobile"):
		// ip-api's mobile flag misses IPv6; for foreign carriers a "Mobile"
		// ISP name (e.g. Rakuten Mobile) is the better hint. Not used for
		// China, where "China Mobile" also sells fixed broadband.
		g.NetType = domain.NetCellular
	case apiErr == nil:
		g.NetType = domain.NetBroadband
	}
	g.IP = ip
	g.UpdatedAt = time.Now().UTC()
	return g, nil
}

// waitIPAPI spaces ip-api.com calls ~1.4s apart to stay under 45 req/min.
func (s *GeoLookupService) waitIPAPI(ctx context.Context) error {
	s.apiMu.Lock()
	defer s.apiMu.Unlock()
	if wait := 1400*time.Millisecond - time.Since(s.apiLast); wait > 0 {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(wait):
		}
	}
	s.apiLast = time.Now()
	return nil
}

func (s *GeoLookupService) lookupZXInc(ctx context.Context, ip string) (domain.IPGeo, error) {
	endpoint := "https://ip.zxinc.org/api.php?type=json&ip=" + url.QueryEscape(ip)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return domain.IPGeo{}, err
	}
	req.Header.Set("User-Agent", "Sub-Manager-Go/1.0")
	resp, err := s.client.Do(req)
	if err != nil {
		return domain.IPGeo{}, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return domain.IPGeo{}, fmt.Errorf("zxinc HTTP %d", resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 32*1024))
	if err != nil {
		return domain.IPGeo{}, err
	}

	var parsed struct {
		Code int `json:"code"`
		Data struct {
			Country  string `json:"country"`
			Local    string `json:"local"`
			Location string `json:"location"`
		} `json:"data"`
	}
	if err := json.Unmarshal(body, &parsed); err != nil {
		return domain.IPGeo{}, err
	}
	if parsed.Code != 0 {
		return domain.IPGeo{}, fmt.Errorf("zxinc code %d", parsed.Code)
	}

	country, region, city := splitZXIncCountry(parsed.Data.Country)
	isp := cleanZXIncISP(parsed.Data.Local)
	return domain.IPGeo{
		IP:        ip,
		Country:   country,
		Region:    region,
		City:      city,
		ISP:       isp,
		Source:    "zxinc",
		UpdatedAt: time.Now().UTC(),
	}, nil
}

// splitZXIncCountry parses strings like "中国–山东–泰安" or "中国\t山东\t济南" into parts.
func splitZXIncCountry(raw string) (country, region, city string) {
	cleaned := strings.ReplaceAll(raw, "–", "\t")
	cleaned = strings.ReplaceAll(cleaned, "—", "\t")
	parts := strings.FieldsFunc(cleaned, func(r rune) bool {
		return r == '\t' || r == ' '
	})
	if len(parts) >= 1 {
		country = parts[0]
	}
	if len(parts) >= 2 {
		region = parts[1]
	}
	if len(parts) >= 3 {
		city = parts[2]
	}
	return
}

func cleanZXIncISP(raw string) string {
	fields := strings.Fields(raw)
	s := strings.Join(fields, " ")
	if strings.EqualFold(s, "CZ88.NET") {
		return ""
	}
	return s
}

func (s *GeoLookupService) lookupIPAPI(ctx context.Context, ip string) (domain.IPGeo, bool, error) {
	if err := s.waitIPAPI(ctx); err != nil {
		return domain.IPGeo{}, false, err
	}
	endpoint := "http://ip-api.com/json/" + url.PathEscape(ip) + "?fields=status,country,regionName,city,isp,as,mobile,hosting&lang=zh-CN"
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return domain.IPGeo{}, false, err
	}
	req.Header.Set("User-Agent", "Sub-Manager-Go/1.0")
	resp, err := s.client.Do(req)
	if err != nil {
		return domain.IPGeo{}, false, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return domain.IPGeo{}, false, fmt.Errorf("ip-api HTTP %d", resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 32*1024))
	if err != nil {
		return domain.IPGeo{}, false, err
	}

	var parsed struct {
		Status     string `json:"status"`
		Country    string `json:"country"`
		RegionName string `json:"regionName"`
		City       string `json:"city"`
		ISP        string `json:"isp"`
		AS         string `json:"as"`
		Mobile     bool   `json:"mobile"`
		Hosting    bool   `json:"hosting"`
	}
	if err := json.Unmarshal(body, &parsed); err != nil {
		return domain.IPGeo{}, false, err
	}
	if parsed.Status != "success" {
		return domain.IPGeo{}, false, fmt.Errorf("ip-api status=%s", parsed.Status)
	}

	asn := strings.TrimSpace(parsed.AS)
	if sp := strings.IndexByte(asn, ' '); sp > 0 {
		asn = asn[:sp]
	}
	return domain.IPGeo{
		IP:        ip,
		ASN:       asn,
		Country:   strings.TrimSpace(parsed.Country),
		Region:    strings.TrimSpace(parsed.RegionName),
		City:      strings.TrimSpace(parsed.City),
		ISP:       strings.TrimSpace(parsed.ISP),
		IsHosting: parsed.Hosting,
		Source:    "ip-api",
		UpdatedAt: time.Now().UTC(),
	}, parsed.Mobile, nil
}

func isPublicAddr(addr netip.Addr) bool {
	if !addr.IsValid() || addr.IsLoopback() || addr.IsPrivate() ||
		addr.IsLinkLocalUnicast() || addr.IsLinkLocalMulticast() ||
		addr.IsMulticast() || addr.IsUnspecified() {
		return false
	}
	return true
}
