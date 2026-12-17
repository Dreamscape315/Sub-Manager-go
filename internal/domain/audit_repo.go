package domain

import (
	"database/sql"
	"strings"
	"time"
)

type AuditRepo struct{ db *sql.DB }

func NewAuditRepo(db *sql.DB) *AuditRepo { return &AuditRepo{db: db} }

func parseTimeRFC3339(s sql.NullString) time.Time {
	if !s.Valid || s.String == "" {
		return time.Time{}
	}
	if t, err := time.Parse(time.RFC3339Nano, s.String); err == nil {
		return t
	}
	if t, err := time.Parse(time.RFC3339, s.String); err == nil {
		return t
	}
	return time.Time{}
}

// --- AccessLog ---

func (r *AuditRepo) InsertAccessLog(l *AccessLog) error {
	if l.CreatedAt.IsZero() {
		l.CreatedAt = time.Now().UTC()
	}
	if l.Method == "" {
		l.Method = "GET"
	}
	res, err := r.db.Exec(`INSERT INTO access_log
		(slug, client_ip, country, user_agent, status_code, blocked, block_reason, method, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		l.Slug, l.ClientIP, l.Country, l.UserAgent, l.StatusCode,
		boolToInt(l.Blocked), l.BlockReason, l.Method, l.CreatedAt.UTC().Format(time.RFC3339Nano))
	if err != nil {
		return err
	}
	if id, err := res.LastInsertId(); err == nil {
		l.ID = id
	}
	return nil
}

func scanAccessLog(row interface{ Scan(...any) error }) (AccessLog, error) {
	var l AccessLog
	var blocked int
	var createdAt sql.NullString
	err := row.Scan(&l.ID, &l.Slug, &l.ClientIP, &l.Country, &l.UserAgent,
		&l.StatusCode, &blocked, &l.BlockReason, &l.Method, &createdAt)
	if err != nil {
		return AccessLog{}, err
	}
	l.Blocked = blocked != 0
	l.CreatedAt = parseTimeRFC3339(createdAt)
	return l, nil
}

func buildAccessLogWhere(f AccessLogFilter) (string, []any) {
	var conds []string
	var args []any
	if s := strings.TrimSpace(f.Slug); s != "" {
		conds = append(conds, "slug = ?")
		args = append(args, s)
	}
	if ip := strings.TrimSpace(f.ClientIP); ip != "" {
		conds = append(conds, "client_ip = ?")
		args = append(args, ip)
	}
	if f.StatusCode > 0 {
		conds = append(conds, "status_code = ?")
		args = append(args, f.StatusCode)
	}
	if f.Blocked != nil {
		conds = append(conds, "blocked = ?")
		args = append(args, boolToInt(*f.Blocked))
	}
	if len(conds) == 0 {
		return "", nil
	}
	return " WHERE " + strings.Join(conds, " AND "), args
}

func (r *AuditRepo) QueryAccessLogs(f AccessLogFilter) ([]AccessLog, int, error) {
	where, args := buildAccessLogWhere(f)

	var total int
	if err := r.db.QueryRow(`SELECT COUNT(*) FROM access_log`+where, args...).Scan(&total); err != nil {
		return nil, 0, err
	}

	limit := f.Limit
	if limit <= 0 {
		limit = 100
	}
	offset := f.Offset
	if offset < 0 {
		offset = 0
	}

	query := `SELECT id, slug, client_ip, country, user_agent, status_code, blocked, block_reason, method, created_at
		FROM access_log` + where + ` ORDER BY id DESC LIMIT ? OFFSET ?`
	qArgs := append(append([]any{}, args...), limit, offset)

	rows, err := r.db.Query(query, qArgs...)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()

	var out []AccessLog
	for rows.Next() {
		l, err := scanAccessLog(rows)
		if err != nil {
			return nil, 0, err
		}
		out = append(out, l)
	}
	return out, total, rows.Err()
}

func (r *AuditRepo) ListAccessLogsByIP(ip string) ([]AccessLog, error) {
	rows, err := r.db.Query(`SELECT id, slug, client_ip, country, user_agent, status_code, blocked, block_reason, method, created_at
		FROM access_log WHERE client_ip = ? ORDER BY id DESC`, ip)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []AccessLog
	for rows.Next() {
		l, err := scanAccessLog(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, l)
	}
	return out, rows.Err()
}

func (r *AuditRepo) ListAllAccessLogs() ([]AccessLog, error) {
	rows, err := r.db.Query(`SELECT id, slug, client_ip, country, user_agent, status_code, blocked, block_reason, method, created_at
		FROM access_log ORDER BY id DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []AccessLog
	for rows.Next() {
		l, err := scanAccessLog(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, l)
	}
	return out, rows.Err()
}

func (r *AuditRepo) ListDistinctSlugs() ([]string, error) {
	rows, err := r.db.Query(`SELECT DISTINCT slug FROM access_log ORDER BY slug ASC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			return nil, err
		}
		out = append(out, s)
	}
	return out, rows.Err()
}

// --- IPGeo ---

func (r *AuditRepo) GetIPGeo(ip string) (*IPGeo, error) {
	var g IPGeo
	var isHosting int
	var updatedAt sql.NullString
	err := r.db.QueryRow(`SELECT ip, country, region, city, isp, is_hosting, net_type, asn, source, updated_at
		FROM ip_geo_cache WHERE ip = ?`, ip).
		Scan(&g.IP, &g.Country, &g.Region, &g.City, &g.ISP, &isHosting, &g.NetType, &g.ASN, &g.Source, &updatedAt)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	g.IsHosting = isHosting != 0
	g.UpdatedAt = parseTimeRFC3339(updatedAt)
	return &g, nil
}

func (r *AuditRepo) GetAllIPGeoMap() (map[string]IPGeo, error) {
	rows, err := r.db.Query(`SELECT ip, country, region, city, isp, is_hosting, net_type, asn, source, updated_at FROM ip_geo_cache`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make(map[string]IPGeo)
	for rows.Next() {
		var g IPGeo
		var isHosting int
		var updatedAt sql.NullString
		if err := rows.Scan(&g.IP, &g.Country, &g.Region, &g.City, &g.ISP, &isHosting, &g.NetType, &g.ASN, &g.Source, &updatedAt); err != nil {
			return nil, err
		}
		g.IsHosting = isHosting != 0
		g.UpdatedAt = parseTimeRFC3339(updatedAt)
		out[g.IP] = g
	}
	return out, rows.Err()
}

func (r *AuditRepo) UpsertIPGeo(g IPGeo) error {
	if g.UpdatedAt.IsZero() {
		g.UpdatedAt = time.Now().UTC()
	}
	_, err := r.db.Exec(`INSERT INTO ip_geo_cache (ip, country, region, city, isp, is_hosting, net_type, asn, source, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(ip) DO UPDATE SET
			country = excluded.country,
			region = excluded.region,
			city = excluded.city,
			isp = excluded.isp,
			is_hosting = excluded.is_hosting,
			net_type = excluded.net_type,
			asn = excluded.asn,
			source = excluded.source,
			updated_at = excluded.updated_at`,
		g.IP, g.Country, g.Region, g.City, g.ISP, boolToInt(g.IsHosting), g.NetType, g.ASN, g.Source,
		g.UpdatedAt.UTC().Format(time.RFC3339Nano))
	return err
}

// ListUnclassifiedGeoIPs returns cached IPs that predate network-type
// classification (net_type = ”), for a one-off background re-lookup.
func (r *AuditRepo) ListUnclassifiedGeoIPs() ([]string, error) {
	rows, err := r.db.Query(`SELECT ip FROM ip_geo_cache WHERE net_type = '' ORDER BY updated_at DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var ip string
		if err := rows.Scan(&ip); err != nil {
			return nil, err
		}
		out = append(out, ip)
	}
	return out, rows.Err()
}

// --- KnownSource ---

func scanKnownSource(row interface{ Scan(...any) error }) (KnownSource, error) {
	var k KnownSource
	var enabled int
	var lastResolved, createdAt sql.NullString
	err := row.Scan(&k.ID, &k.Name, &k.MatchType, &k.MatchValue, &k.CountryFilter, &k.RegionFilter,
		&k.ResolvedIPs, &lastResolved, &enabled, &k.Note, &createdAt)
	if err != nil {
		return KnownSource{}, err
	}
	k.Enabled = enabled != 0
	k.LastResolvedAt = parseTimeRFC3339(lastResolved)
	k.CreatedAt = parseTimeRFC3339(createdAt)
	return k, nil
}

const knownSourceColumns = `id, name, match_type, match_value, country_filter, region_filter,
	resolved_ips, last_resolved_at, enabled, note, created_at`

func (r *AuditRepo) FindAllKnownSources() ([]KnownSource, error) {
	rows, err := r.db.Query(`SELECT ` + knownSourceColumns + ` FROM known_source ORDER BY id ASC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []KnownSource
	for rows.Next() {
		k, err := scanKnownSource(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, k)
	}
	return out, rows.Err()
}

func (r *AuditRepo) FindKnownSourceByID(id int64) (*KnownSource, error) {
	row := r.db.QueryRow(`SELECT `+knownSourceColumns+` FROM known_source WHERE id = ?`, id)
	k, err := scanKnownSource(row)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &k, nil
}

func (r *AuditRepo) InsertKnownSource(k *KnownSource) error {
	if k.CreatedAt.IsZero() {
		k.CreatedAt = time.Now().UTC()
	}
	res, err := r.db.Exec(`INSERT INTO known_source
		(name, match_type, match_value, country_filter, region_filter, resolved_ips, enabled, note, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		k.Name, k.MatchType, k.MatchValue, k.CountryFilter, k.RegionFilter,
		k.ResolvedIPs, boolToInt(k.Enabled), k.Note, k.CreatedAt.UTC().Format(time.RFC3339Nano))
	if err != nil {
		return err
	}
	if id, err := res.LastInsertId(); err == nil {
		k.ID = id
	}
	return nil
}

func (r *AuditRepo) UpdateKnownSourceResolved(id int64, resolvedIPs string, at time.Time) error {
	_, err := r.db.Exec(`UPDATE known_source SET resolved_ips = ?, last_resolved_at = ? WHERE id = ?`,
		resolvedIPs, at.UTC().Format(time.RFC3339Nano), id)
	return err
}

func (r *AuditRepo) ToggleKnownSource(id int64) error {
	_, err := r.db.Exec(`UPDATE known_source SET enabled = CASE WHEN enabled = 0 THEN 1 ELSE 0 END WHERE id = ?`, id)
	return err
}

func (r *AuditRepo) DeleteKnownSource(id int64) error {
	_, err := r.db.Exec(`DELETE FROM known_source WHERE id = ?`, id)
	return err
}

// --- IPBlock ---

func scanIPBlock(row interface{ Scan(...any) error }) (IPBlock, error) {
	var b IPBlock
	var enabled int
	var createdAt sql.NullString
	err := row.Scan(&b.ID, &b.Pattern, &b.Slug, &b.Note, &enabled, &createdAt)
	if err != nil {
		return IPBlock{}, err
	}
	b.Enabled = enabled != 0
	b.CreatedAt = parseTimeRFC3339(createdAt)
	return b, nil
}

func (r *AuditRepo) FindAllIPBlocks() ([]IPBlock, error) {
	rows, err := r.db.Query(`SELECT id, pattern, slug, note, enabled, created_at FROM ip_block ORDER BY id DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []IPBlock
	for rows.Next() {
		b, err := scanIPBlock(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, b)
	}
	return out, rows.Err()
}

func (r *AuditRepo) FindEnabledIPBlocks() ([]IPBlock, error) {
	rows, err := r.db.Query(`SELECT id, pattern, slug, note, enabled, created_at FROM ip_block WHERE enabled = 1 ORDER BY id DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []IPBlock
	for rows.Next() {
		b, err := scanIPBlock(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, b)
	}
	return out, rows.Err()
}

func (r *AuditRepo) UpsertIPBlock(b *IPBlock) error {
	if b.CreatedAt.IsZero() {
		b.CreatedAt = time.Now().UTC()
	}
	_, err := r.db.Exec(`INSERT INTO ip_block (pattern, slug, note, enabled, created_at)
		VALUES (?, ?, ?, ?, ?)
		ON CONFLICT(pattern, slug) DO UPDATE SET
			enabled = excluded.enabled,
			note = CASE WHEN excluded.note != '' THEN excluded.note ELSE ip_block.note END`,
		b.Pattern, b.Slug, b.Note, boolToInt(b.Enabled), b.CreatedAt.UTC().Format(time.RFC3339Nano))
	return err
}

func (r *AuditRepo) ToggleIPBlock(id int64) error {
	_, err := r.db.Exec(`UPDATE ip_block SET enabled = CASE WHEN enabled = 0 THEN 1 ELSE 0 END WHERE id = ?`, id)
	return err
}

func (r *AuditRepo) DeleteIPBlock(id int64) error {
	_, err := r.db.Exec(`DELETE FROM ip_block WHERE id = ?`, id)
	return err
}
