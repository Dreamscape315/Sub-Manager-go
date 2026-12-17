package web

import (
	"context"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/akatsukisky/sub-manager-go/internal/domain"
	"github.com/akatsukisky/sub-manager-go/internal/service"
)

const auditPageSize = 50

type auditPageData struct {
	PageData
	Tab          string // "logs", "clients", "rules"
	FilterSlug   string
	FilterIP     string
	FilterStatus string // "", "200", "404", "blocked"
	OnlyUnknown  bool
	Page         int
	TotalPages   int
	TotalCount   int
	Slugs        []string
	ProfileSlugs []string
	Logs         []service.EnrichedAccessLog
	IPRelation   *service.IPProfileRelation
	Fingerprints []service.ClientFingerprint
	KnownSources []domain.KnownSource
	IPBlocks     []domain.IPBlock

	// Presentation extras (see audit_view.go).
	Fold       bool // fold consecutive identical pulls into one row
	Rows       []auditLogRow
	Stats      auditStats
	FPGroups   []fingerprintGroup
	CurrentURL string // for redirect-back after a block action
	UnknownFPs int    // fingerprints with no known-source label
	NewFPs     int    // ... of which first seen within 48h
}

// AuditView handles GET /admin/audit.
func (d *Deps) AuditView(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	tab := q.Get("tab")
	if tab != "clients" && tab != "rules" {
		tab = "logs"
	}

	filterSlug := strings.TrimSpace(q.Get("slug"))
	filterIP := strings.TrimSpace(q.Get("ip"))
	filterStatus := strings.TrimSpace(q.Get("status"))
	onlyUnknown := q.Get("unknown") == "1"
	fold := q.Get("expand") != "1"

	page := 1
	if p, err := strconv.Atoi(q.Get("page")); err == nil && p > 0 {
		page = p
	}

	profiles, _ := d.Profiles.FindAllOrderByID()
	profileSlugs := make([]string, 0, len(profiles))
	slugSet := make(map[string]bool)
	for _, p := range profiles {
		profileSlugs = append(profileSlugs, p.Slug)
		slugSet[p.Slug] = true
	}
	logSlugs, _ := d.AuditRepo.ListDistinctSlugs()
	allSlugs := append([]string{}, profileSlugs...)
	for _, s := range logSlugs {
		if !slugSet[s] {
			allSlugs = append(allSlugs, s)
			slugSet[s] = true
		}
	}

	geoMap, _ := d.AuditRepo.GetAllIPGeoMap()
	sources, _ := d.AuditRepo.FindAllKnownSources()
	blocks, _ := d.AuditRepo.FindAllIPBlocks()

	data := auditPageData{
		PageData:     d.pageData(w, r, "拉取审计", "audit"),
		Tab:          tab,
		FilterSlug:   filterSlug,
		FilterIP:     filterIP,
		FilterStatus: filterStatus,
		OnlyUnknown:  onlyUnknown,
		Page:         page,
		Slugs:        allSlugs,
		ProfileSlugs: profileSlugs,
		KnownSources: sources,
		IPBlocks:     blocks,
		Fold:         fold,
		CurrentURL:   r.URL.RequestURI(),
	}

	switch tab {
	case "logs":
		filter := domain.AccessLogFilter{
			Slug:     filterSlug,
			ClientIP: filterIP,
			Limit:    auditPageSize,
			Offset:   (page - 1) * auditPageSize,
		}
		switch filterStatus {
		case "200":
			filter.StatusCode = 200
		case "404":
			filter.StatusCode = 404
		case "blocked":
			t := true
			filter.Blocked = &t
		}

		if onlyUnknown {
			// Load matching rows and filter by unknown source in Go so counts stay exact.
			allFilter := filter
			allFilter.Limit = 10000
			allFilter.Offset = 0
			rawLogs, _, err := d.AuditRepo.QueryAccessLogs(allFilter)
			if err != nil {
				http.Error(w, err.Error(), http.StatusInternalServerError)
				return
			}
			enriched := d.Audit.EnrichLogs(rawLogs, geoMap, sources, blocks)
			var filtered []service.EnrichedAccessLog
			for _, e := range enriched {
				if e.KnownName == "" {
					filtered = append(filtered, e)
				}
			}
			data.TotalCount = len(filtered)
			start := (page - 1) * auditPageSize
			if start < len(filtered) {
				end := start + auditPageSize
				if end > len(filtered) {
					end = len(filtered)
				}
				data.Logs = filtered[start:end]
			}
		} else {
			rawLogs, total, err := d.AuditRepo.QueryAccessLogs(filter)
			if err != nil {
				http.Error(w, err.Error(), http.StatusInternalServerError)
				return
			}
			data.TotalCount = total
			data.Logs = d.Audit.EnrichLogs(rawLogs, geoMap, sources, blocks)
		}

		data.Rows = foldLogRows(data.Logs, fold)

		if allLogs, err := d.AuditRepo.ListAllAccessLogs(); err == nil {
			cutoff := time.Now().Add(-24 * time.Hour)
			var recent []domain.AccessLog
			for _, l := range allLogs {
				if l.CreatedAt.After(cutoff) {
					recent = append(recent, l)
				}
			}
			data.Stats = buildAuditStats(d.Audit.EnrichLogs(recent, geoMap, sources, blocks))
		}

		if data.TotalCount > 0 {
			data.TotalPages = (data.TotalCount + auditPageSize - 1) / auditPageSize
		} else {
			data.TotalPages = 1
		}

		if filterIP != "" {
			if ipLogs, err := d.AuditRepo.ListAccessLogsByIP(filterIP); err == nil {
				data.IPRelation = service.BuildIPRelation(filterIP, ipLogs, geoMap, sources, blocks)
			}
		}

	case "clients":
		allLogs, err := d.AuditRepo.ListAllAccessLogs()
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		if filterSlug != "" {
			var filtered []domain.AccessLog
			for _, l := range allLogs {
				if l.Slug == filterSlug {
					filtered = append(filtered, l)
				}
			}
			allLogs = filtered
		}
		data.Fingerprints = service.BuildClientFingerprints(allLogs, geoMap, sources, time.Now().UTC())
		existing := make(map[string]bool, len(profileSlugs))
		for _, s := range profileSlugs {
			existing[s] = true
		}
		data.FPGroups = groupFingerprints(data.Fingerprints, existing)
		for _, fp := range data.Fingerprints {
			if fp.KnownName == "" {
				data.UnknownFPs++
				if fp.IsNew {
					data.NewFPs++
				}
			}
		}
	}

	render(w, "page:audit", data)
}

// AuditKnownSourceCreate handles POST /admin/audit/sources.
func (d *Deps) AuditKnownSourceCreate(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		flashErr(w, "表单解析失败")
		http.Redirect(w, r, "/admin/audit?tab=rules", http.StatusSeeOther)
		return
	}
	name := strings.TrimSpace(r.FormValue("name"))
	matchType := strings.TrimSpace(r.FormValue("matchType"))
	matchValue := strings.TrimSpace(r.FormValue("matchValue"))
	countryFilter := strings.ToUpper(strings.TrimSpace(r.FormValue("countryFilter")))
	regionFilter := strings.TrimSpace(r.FormValue("regionFilter"))
	note := strings.TrimSpace(r.FormValue("note"))

	if name == "" {
		flashErr(w, "名称不能为空")
		http.Redirect(w, r, "/admin/audit?tab=rules", http.StatusSeeOther)
		return
	}

	switch matchType {
	case domain.KnownSourceDDNS:
		if matchValue == "" {
			flashErr(w, "DDNS 域名不能为空")
			http.Redirect(w, r, "/admin/audit?tab=rules", http.StatusSeeOther)
			return
		}
		matchValue = strings.ToLower(matchValue)
	case domain.KnownSourceIP:
		canon, ok := service.ValidateIPPattern(matchValue)
		if !ok {
			flashErr(w, "IP 或网段格式不正确（例：1.2.3.4 或 1.2.3.0/24）")
			http.Redirect(w, r, "/admin/audit?tab=rules", http.StatusSeeOther)
			return
		}
		matchValue = canon
	case domain.KnownSourceRegionUA:
		if countryFilter == "" && regionFilter == "" && matchValue == "" {
			flashErr(w, "地区/UA 规则至少需要填写国家、地区或 UA 关键词中的一项")
			http.Redirect(w, r, "/admin/audit?tab=rules", http.StatusSeeOther)
			return
		}
	default:
		flashErr(w, "不支持的匹配类型")
		http.Redirect(w, r, "/admin/audit?tab=rules", http.StatusSeeOther)
		return
	}

	src := &domain.KnownSource{
		Name:          name,
		MatchType:     matchType,
		MatchValue:    matchValue,
		CountryFilter: countryFilter,
		RegionFilter:  regionFilter,
		Enabled:       true,
		Note:          note,
	}
	if err := d.AuditRepo.InsertKnownSource(src); err != nil {
		flashErr(w, "保存已知来源失败："+err.Error())
		http.Redirect(w, r, "/admin/audit?tab=rules", http.StatusSeeOther)
		return
	}

	if src.MatchType == domain.KnownSourceDDNS && d.DDNS != nil {
		if ips, err := d.DDNS.ResolveOne(r.Context(), src.ID); err == nil && len(ips) > 0 {
			flashOK(w, "已添加已知来源「"+src.Name+"」，当前解析 IP："+strings.Join(ips, ", "))
		} else {
			flashOK(w, "已添加已知来源「"+src.Name+"」（首次 DNS 解析暂未返回 IP，将定时重试）")
		}
	} else {
		flashOK(w, "已添加已知来源「"+src.Name+"」")
	}
	http.Redirect(w, r, "/admin/audit?tab=rules", http.StatusSeeOther)
}

// AuditKnownSourceResolve handles POST /admin/audit/sources/{id}/resolve.
func (d *Deps) AuditKnownSourceResolve(w http.ResponseWriter, r *http.Request) {
	id, ok := pathInt64(r, "id")
	if !ok {
		http.Redirect(w, r, "/admin/audit?tab=rules", http.StatusSeeOther)
		return
	}
	if d.DDNS == nil {
		flashErr(w, "DDNS 解析服务未启用")
		http.Redirect(w, r, "/admin/audit?tab=rules", http.StatusSeeOther)
		return
	}
	ips, err := d.DDNS.ResolveOne(context.Background(), id)
	if err != nil {
		flashErr(w, "DNS 解析失败："+err.Error())
	} else if len(ips) == 0 {
		flashErr(w, "未解析到任何 IP")
	} else {
		flashOK(w, "解析成功："+strings.Join(ips, ", "))
	}
	http.Redirect(w, r, "/admin/audit?tab=rules", http.StatusSeeOther)
}

// AuditKnownSourceToggle handles POST /admin/audit/sources/{id}/toggle.
func (d *Deps) AuditKnownSourceToggle(w http.ResponseWriter, r *http.Request) {
	if id, ok := pathInt64(r, "id"); ok {
		_ = d.AuditRepo.ToggleKnownSource(id)
	}
	http.Redirect(w, r, "/admin/audit?tab=rules", http.StatusSeeOther)
}

// AuditKnownSourceDelete handles POST /admin/audit/sources/{id}/delete.
func (d *Deps) AuditKnownSourceDelete(w http.ResponseWriter, r *http.Request) {
	if id, ok := pathInt64(r, "id"); ok {
		_ = d.AuditRepo.DeleteKnownSource(id)
		flashOK(w, "已删除已知来源")
	}
	http.Redirect(w, r, "/admin/audit?tab=rules", http.StatusSeeOther)
}

// AuditBlockCreate handles POST /admin/audit/blocks.
func (d *Deps) AuditBlockCreate(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		flashErr(w, "表单解析失败")
		http.Redirect(w, r, "/admin/audit?tab=rules", http.StatusSeeOther)
		return
	}
	patternRaw := strings.TrimSpace(r.FormValue("pattern"))
	slug := strings.TrimSpace(r.FormValue("slug"))
	note := strings.TrimSpace(r.FormValue("note"))
	redirectTo := safeAuditRedirect(r.FormValue("redirect"), "/admin/audit?tab=rules")

	canon, ok := service.ValidateIPPattern(patternRaw)
	if !ok {
		flashErr(w, "IP 或网段格式不正确（例：1.2.3.4 或 1.2.3.0/24）")
		http.Redirect(w, r, redirectTo, http.StatusSeeOther)
		return
	}

	block := &domain.IPBlock{
		Pattern: canon,
		Slug:    slug,
		Note:    note,
		Enabled: true,
	}
	if err := d.AuditRepo.UpsertIPBlock(block); err != nil {
		flashErr(w, "保存封禁规则失败："+err.Error())
		http.Redirect(w, r, redirectTo, http.StatusSeeOther)
		return
	}
	scope := "全局"
	if slug != "" {
		scope = "Profile: " + slug
	}
	flashOK(w, "已封禁 "+canon+"（"+scope+"）")
	http.Redirect(w, r, redirectTo, http.StatusSeeOther)
}

// AuditBlockToggle handles POST /admin/audit/blocks/{id}/toggle.
func (d *Deps) AuditBlockToggle(w http.ResponseWriter, r *http.Request) {
	if id, ok := pathInt64(r, "id"); ok {
		_ = d.AuditRepo.ToggleIPBlock(id)
	}
	http.Redirect(w, r, "/admin/audit?tab=rules", http.StatusSeeOther)
}

// AuditBlockDelete handles POST /admin/audit/blocks/{id}/delete.
func (d *Deps) AuditBlockDelete(w http.ResponseWriter, r *http.Request) {
	if id, ok := pathInt64(r, "id"); ok {
		_ = d.AuditRepo.DeleteIPBlock(id)
		flashOK(w, "已移除封禁规则")
	}
	http.Redirect(w, r, "/admin/audit?tab=rules", http.StatusSeeOther)
}

func safeAuditRedirect(raw, fallback string) string {
	s := strings.TrimSpace(raw)
	if strings.HasPrefix(s, "/admin/audit") {
		if u, err := url.Parse(s); err == nil && u.Host == "" {
			return s
		}
	}
	return fallback
}
