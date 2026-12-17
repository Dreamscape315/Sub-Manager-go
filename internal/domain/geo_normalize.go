package domain

import (
	"net/netip"
	"strings"
)

// Network access types stored in ip_geo_cache.net_type.
const (
	NetCellular  = "cellular"  // 4G/5G carrier NAT pool: city is meaningless, province + carrier is reliable
	NetBroadband = "broadband" // fixed line: city is usually stable
	NetHosting   = "hosting"   // datacenter / proxy / VPN exit
)

// NetTypeLabel is the Chinese label shown in the UI.
func (g IPGeo) NetTypeLabel() string {
	switch g.NetType {
	case NetCellular:
		return "蜂窝"
	case NetBroadband:
		return "宽带"
	case NetHosting:
		return "机房"
	}
	return ""
}

func (g IPGeo) IsCellular() bool { return g.NetType == NetCellular }

// IsChina reports whether the IP geolocates to mainland China.
func (g IPGeo) IsChina() bool { return g.Country == "中国" || strings.EqualFold(g.Country, "China") }

// provinceAliases maps full administrative names to their short form.
var provinceAliases = map[string]string{
	"内蒙古自治区": "内蒙古", "广西壮族自治区": "广西", "西藏自治区": "西藏",
	"宁夏回族自治区": "宁夏", "新疆维吾尔自治区": "新疆",
	"香港特别行政区": "香港", "澳门特别行政区": "澳门",
}

func shortAdminName(s string) string {
	s = strings.TrimSpace(s)
	if v, ok := provinceAliases[s]; ok {
		return v
	}
	for _, suf := range []string{"省", "市"} {
		if strings.HasSuffix(s, suf) && len([]rune(s)) > 2 {
			return strings.TrimSuffix(s, suf)
		}
	}
	return s
}

// Province is the region with Chinese administrative suffixes dropped
// ("山东省" -> "山东", "北京市" -> "北京").
func (g IPGeo) Province() string {
	if g.IsChina() {
		return shortAdminName(g.Region)
	}
	return strings.TrimSpace(g.Region)
}

// CityName is the city with "市" dropped, empty when it just repeats the province.
func (g IPGeo) CityName() string {
	c := strings.TrimSpace(g.City)
	if g.IsChina() {
		c = shortAdminName(c)
	}
	if c == "" || c == g.Province() || c == g.Region || c == g.Country {
		return ""
	}
	return c
}

// asnCarriers maps well-known Chinese carrier ASNs to a short carrier name.
var asnCarriers = map[string]string{
	"AS4837": "联通", "AS4808": "联通", "AS9929": "联通", "AS17621": "联通", "AS17622": "联通", "AS17623": "联通", "AS17816": "联通",
	"AS9808": "移动", "AS56040": "移动", "AS56041": "移动", "AS56042": "移动", "AS56044": "移动", "AS56046": "移动",
	"AS56047": "移动", "AS56048": "移动", "AS24400": "移动", "AS24444": "移动", "AS24445": "移动", "AS58453": "移动", "AS58807": "移动",
	"AS4134": "电信", "AS4809": "电信", "AS4812": "电信", "AS4811": "电信", "AS23764": "电信", "AS134774": "电信", "AS136190": "电信",
	"AS4538": "教育网",
	"AS7497": "科技网",
}

// CarrierName returns a short carrier name: the big three Chinese carriers are
// normalized ("中国联通 无线基站网络", "China Unicom ..." and AS4837 all become
// "联通"); anything else is the ISP string with access-type words removed.
func (g IPGeo) CarrierName() string {
	// China Broadnet (广电) 5G rides on China Mobile's network and ASN, so the
	// ISP text has to win over the ASN for it.
	if strings.Contains(g.ISP, "广电") || strings.Contains(g.ISP, "广播电视") {
		return "广电"
	}
	if asn := strings.ToUpper(strings.TrimSpace(g.ASN)); asn != "" {
		if c, ok := asnCarriers[asn]; ok {
			return c
		}
	}
	isp := strings.TrimSpace(g.ISP)
	lower := strings.ToLower(isp)
	switch {
	case strings.Contains(isp, "联通") || strings.Contains(lower, "unicom") || strings.Contains(lower, "china169"):
		return "联通"
	case strings.Contains(isp, "移动") || strings.Contains(lower, "china mobile"):
		return "移动"
	case strings.Contains(isp, "电信") || strings.Contains(lower, "chinanet") || strings.Contains(lower, "china telecom"):
		return "电信"
	case strings.Contains(isp, "广电"):
		return "广电"
	case strings.Contains(isp, "教育网") || strings.Contains(lower, "cernet"):
		return "教育网"
	}
	for _, w := range []string{"无线基站网络", "公众宽带", "数据中心"} {
		isp = strings.TrimSpace(strings.ReplaceAll(isp, w, ""))
	}
	return isp
}

// Place is the human location: for cellular IPs only the province (the city
// in IP databases is just where the NAT pool is registered); otherwise
// province/region + city. The country itself is shown separately by the UI.
func (g IPGeo) Place() string {
	prov := g.Province()
	if g.IsCellular() {
		return prov
	}
	if city := g.CityName(); city != "" {
		if prov == "" {
			return city
		}
		return prov + " " + city
	}
	return prov
}

// UnreliableCity is the database city hidden for cellular IPs (for a tooltip).
func (g IPGeo) UnreliableCity() string {
	if g.IsCellular() {
		return g.CityName()
	}
	return ""
}

// NetworkKey identifies "the same network" for client grouping:
//   - cellular: country + province + carrier (a phone keeps this while roaming cities)
//   - broadband: country + province + city + carrier (IPv4 and IPv6 of one home merge)
//   - hosting / foreign: country + region + carrier/ISP
//
// Empty when nothing is known yet.
func (g IPGeo) NetworkKey() string {
	if g.Country == "" && g.ISP == "" {
		return ""
	}
	parts := []string{g.Country, g.Province()}
	if g.NetType == NetBroadband {
		parts = append(parts, g.CityName())
	}
	parts = append(parts, g.CarrierName(), g.NetType)
	return strings.Join(parts, "|")
}

// netTypeFromZXIncLabel reads the access type zxinc embeds in its ISP text for
// IPv6 ("中国联通 无线基站网络" / "中国移动 公众宽带"). IPv4 entries carry no
// such label, so it returns "" for them.
func NetTypeFromISPLabel(isp string) string {
	switch {
	case strings.Contains(isp, "无线基站") || strings.Contains(isp, "移动网络"):
		return NetCellular
	case strings.Contains(isp, "宽带"):
		return NetBroadband
	case strings.Contains(isp, "数据中心") || strings.Contains(isp, "IDC"):
		return NetHosting
	}
	return ""
}

// IsIPv6 reports whether ip parses as an IPv6 (non-mapped) address.
func IsIPv6(ip string) bool {
	a, err := netip.ParseAddr(strings.TrimSpace(ip))
	return err == nil && a.Is6() && !a.Is4In6()
}
