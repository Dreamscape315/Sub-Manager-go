package domain

import "testing"

func TestGeoNormalize(t *testing.T) {
	cases := []struct {
		name                       string
		g                          IPGeo
		place, carrier, city, line string
	}{
		{
			name:  "IPv6 cellular from zxinc",
			g:     IPGeo{Country: "中国", Region: "山东省", City: "聊城市", ISP: "中国联通 无线基站网络", NetType: NetCellular, ASN: "AS4837"},
			place: "山东", carrier: "联通", city: "聊城", line: "中国 山东 · 联通 · 蜂窝",
		},
		{
			name:  "IPv4 cellular from zxinc + ip-api mobile",
			g:     IPGeo{Country: "中国", Region: "山东", City: "青岛", ISP: "联通", NetType: NetCellular, ASN: "AS4837"},
			place: "山东", carrier: "联通", city: "青岛", line: "中国 山东 · 联通 · 蜂窝",
		},
		{
			name:  "broadband keeps city",
			g:     IPGeo{Country: "中国", Region: "山东省", City: "泰安市", ISP: "中国联通 公众宽带", NetType: NetBroadband},
			place: "山东 泰安", carrier: "联通", city: "", line: "中国 山东 泰安 · 联通 · 宽带",
		},
		{
			name:  "mobile carrier by ASN",
			g:     IPGeo{Country: "中国", Region: "山东", City: "东营", ISP: "移动", NetType: NetCellular, ASN: "AS24444"},
			place: "山东", carrier: "移动", city: "东营", line: "中国 山东 · 移动 · 蜂窝",
		},
		{
			name:  "broadnet over mobile ASN",
			g:     IPGeo{Country: "中国", Region: "山东省", City: "济宁市", ISP: "中国广播电视网络有限公司 无线基站网络", NetType: NetCellular, ASN: "AS24444"},
			place: "山东", carrier: "广电", city: "济宁", line: "中国 山东 · 广电 · 蜂窝",
		},
		{
			name:  "foreign ISP untouched",
			g:     IPGeo{Country: "日本", Region: "东京都", City: "Minato", ISP: "SoftBank Corp.", NetType: NetBroadband},
			place: "东京都 Minato", carrier: "SoftBank Corp.", city: "", line: "日本 东京都 Minato · SoftBank Corp. · 宽带",
		},
		{
			name:  "autonomous region short name",
			g:     IPGeo{Country: "中国", Region: "广西壮族自治区", City: "南宁市", ISP: "中国电信", NetType: NetBroadband},
			place: "广西 南宁", carrier: "电信", city: "", line: "中国 广西 南宁 · 电信 · 宽带",
		},
	}
	for _, c := range cases {
		if got := c.g.Place(); got != c.place {
			t.Errorf("%s: Place = %q, want %q", c.name, got, c.place)
		}
		if got := c.g.CarrierName(); got != c.carrier {
			t.Errorf("%s: CarrierName = %q, want %q", c.name, got, c.carrier)
		}
		if got := c.g.UnreliableCity(); got != c.city {
			t.Errorf("%s: UnreliableCity = %q, want %q", c.name, got, c.city)
		}
		if got := c.g.DisplayLocation(); got != c.line {
			t.Errorf("%s: DisplayLocation = %q, want %q", c.name, got, c.line)
		}
	}
}

func TestNetworkKeyMergesCellularAcrossCities(t *testing.T) {
	a := IPGeo{Country: "中国", Region: "山东", City: "青岛", ISP: "联通", NetType: NetCellular, ASN: "AS4837"}
	b := IPGeo{Country: "中国", Region: "山东省", City: "聊城市", ISP: "中国联通 无线基站网络", NetType: NetCellular, ASN: "AS4837"}
	if a.NetworkKey() != b.NetworkKey() {
		t.Errorf("cellular keys differ: %q vs %q", a.NetworkKey(), b.NetworkKey())
	}
	v4 := IPGeo{Country: "中国", Region: "山东", City: "泰安", ISP: "联通", NetType: NetBroadband}
	v6 := IPGeo{Country: "中国", Region: "山东省", City: "泰安市", ISP: "中国联通 公众宽带", NetType: NetBroadband}
	if v4.NetworkKey() != v6.NetworkKey() {
		t.Errorf("broadband v4/v6 keys differ: %q vs %q", v4.NetworkKey(), v6.NetworkKey())
	}
	other := IPGeo{Country: "中国", Region: "山东", City: "济宁", ISP: "联通", NetType: NetBroadband}
	if v4.NetworkKey() == other.NetworkKey() {
		t.Errorf("different broadband cities should not merge")
	}
}

func TestNetTypeFromISPLabel(t *testing.T) {
	for in, want := range map[string]string{
		"中国联通 无线基站网络": NetCellular,
		"中国移动 公众宽带":   NetBroadband,
		"联通":          "",
	} {
		if got := NetTypeFromISPLabel(in); got != want {
			t.Errorf("NetTypeFromISPLabel(%q) = %q, want %q", in, got, want)
		}
	}
}
