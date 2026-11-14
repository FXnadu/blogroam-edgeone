package rss

import (
	"context"
	"errors"
	"net/netip"
	"net/url"
	"testing"
)

// ssrf_test.go 覆盖 T-2.10 / X-04 S-01 的三层校验（不发真实网络请求）。

type fakeResolver struct {
	ips   []netip.Addr
	err   error
	calls int
}

func (f *fakeResolver) LookupNetIP(ctx context.Context, network, host string) ([]netip.Addr, error) {
	f.calls++
	return f.ips, f.err
}

func TestGuardCheckRawURL(t *testing.T) {
	g := NewGuard()
	cases := []struct {
		name, in, rule string
	}{
		{"环回", "http://127.0.0.1/x", RuleLoopback},
		{"环回v6", "http://[::1]/x", RuleLoopback},
		{"私网A", "http://10.1.2.3/x", RulePrivate},
		{"私网B", "http://172.16.0.9/x", RulePrivate},
		{"私网C", "http://192.168.1.1/x", RulePrivate},
		{"链路本地(含云元数据)", "http://169.254.169.254/latest/meta-data/", RuleLinkLocal},
		{"CGNAT(阿里云元数据)", "http://100.100.100.200/latest/meta-data/", RuleCGNAT},
		{"未指定", "http://0.0.0.0/x", RuleUnspecified},
		{"组播", "http://224.0.0.1/x", RuleMulticast},
		{"特殊段", "http://198.18.0.5/x", RuleSpecial},
		{"ULA(含 AWS IMDSv6)", "http://[fd00:ec2::254]/x", RulePrivate},
		{"协议", "ftp://example.com/x", RuleScheme},
		{"协议大小写", "gopher://example.com/x", RuleScheme},
		{"端口", "http://example.com:8080/x", RulePort},
		{"userinfo", "http://user:pass@example.com/x", RuleUserinfo},
		{"元数据主机名", "http://metadata.google.internal/x", RuleHostname},
	}
	for _, c := range cases {
		_, err := g.CheckRawURL(c.in)
		if err == nil {
			t.Errorf("%s: %q 应被拒绝", c.name, c.in)
			continue
		}
		var b *BlockedError
		if !errors.As(err, &b) {
			t.Errorf("%s: %q 应为 BlockedError，得到 %T: %v", c.name, c.in, err, err)
			continue
		}
		if b.Rule != c.rule {
			t.Errorf("%s: %q 命中 %s，want %s", c.name, c.in, b.Rule, c.rule)
		}
	}
	// 非法端口字符串在 url.Parse 就被拒（普通 error，仍计源失败）。
	if _, err := g.CheckRawURL("http://example.com:abc/x"); err == nil {
		t.Error("非法端口应报错")
	}
	// 放行用例（含公网 IP 字面量，避免测试依赖 DNS）
	for _, ok := range []string{
		"https://example.com/blog/atom.xml",
		"http://1.1.1.1/dns-query",
		"https://example.com:443/x",
		"http://example.com:80/x",
	} {
		if _, err := g.CheckRawURL(ok); err != nil {
			t.Errorf("%q 不应被拒绝: %v", ok, err)
		}
	}
}

func TestGuardDNSResolution(t *testing.T) {
	u, err := url.Parse("https://example.com/feed.xml")
	if err != nil {
		t.Fatal(err)
	}

	// 域名解析为公网 → 放行
	fr := &fakeResolver{ips: []netip.Addr{netip.MustParseAddr("93.184.216.34")}}
	g := NewGuard(WithResolver(fr))
	if err := g.CheckURL(u); err != nil {
		t.Errorf("公网解析不应拒绝: %v", err)
	}
	if fr.calls != 1 {
		t.Errorf("应触发一次解析，实际 %d", fr.calls)
	}

	// 混合记录（公网 + 私网）→ 整体拒绝（DNS rebinding 变体）
	fr2 := &fakeResolver{ips: []netip.Addr{
		netip.MustParseAddr("93.184.216.34"),
		netip.MustParseAddr("10.0.0.7"),
	}}
	g2 := NewGuard(WithResolver(fr2))
	err = g2.CheckURL(u)
	var b *BlockedError
	if !errors.As(err, &b) || b.Rule != RulePrivate {
		t.Errorf("混合记录应拒绝 ssrf_private，得到 %v", err)
	}

	// 解析失败 → 普通 error（E-09-02 归源故障，不是 SSRF 拒绝）
	fr3 := &fakeResolver{err: errors.New("dns: no such host")}
	g3 := NewGuard(WithResolver(fr3))
	_, err = g3.CheckRawURL("https://no-such-host.invalid/feed")
	if err == nil {
		t.Fatal("解析失败应报错")
	}
	if errors.As(err, &b) {
		t.Errorf("DNS 失败不应归类为 BlockedError: %v", err)
	}
}

func TestGuardDialContextRejectsLoopback(t *testing.T) {
	g := NewGuard() // 不开测试逃生口
	conn, err := g.DialContext(context.Background(), "tcp", "127.0.0.1:80")
	if conn != nil || err == nil {
		t.Fatal("拨号环回应被拒绝")
	}
	var b *BlockedError
	if !errors.As(err, &b) || b.Rule != RuleLoopback {
		t.Errorf("拨号环回应命中 ssrf_loopback，得到 %v", err)
	}
}

func TestGuardDialContextRebinding(t *testing.T) {
	// 拨号期二次校验：解析结果里混入私网地址 → 拒绝拨号。
	fr := &fakeResolver{ips: []netip.Addr{
		netip.MustParseAddr("1.2.3.4"),
		netip.MustParseAddr("169.254.169.254"),
	}}
	g := NewGuard(WithResolver(fr))
	_, err := g.DialContext(context.Background(), "tcp", "rebind.example.com:443")
	var b *BlockedError
	if !errors.As(err, &b) || b.Rule != RuleLinkLocal {
		t.Errorf("rebinding 拨号应命中 ssrf_link_local，得到 %v", err)
	}
}

func TestGuardCheckHostLiteral(t *testing.T) {
	g := NewGuard()
	if err := g.CheckHostLiteral("example.com"); err != nil {
		t.Errorf("域名不做字面量拦截: %v", err)
	}
	if err := g.CheckHostLiteral("192.168.0.1"); err == nil {
		t.Error("私网字面量应拒绝")
	}
	if err := g.CheckHostLiteral("[::1]"); err == nil {
		t.Error("v6 环回字面量应拒绝")
	}
	if err := g.CheckHostLiteral("1.2.3.4"); err != nil {
		t.Errorf("公网字面量应放行: %v", err)
	}
}

func TestGuardTestEscapeHatch(t *testing.T) {
	// WithLoopbackAllowed 只放行环回，不放行私网/元数据。
	g := NewGuard(WithLoopbackAllowed(true))
	if _, err := g.CheckRawURL("http://127.0.0.1:9/x"); err != nil {
		t.Errorf("测试逃生口应放行环回: %v", err)
	}
	for _, bad := range []string{
		"http://10.0.0.1/x",
		"http://169.254.169.254/x",
		"http://[fd00::1]/x",
	} {
		if _, err := g.CheckRawURL(bad); err == nil {
			t.Errorf("逃生口不应放行 %q", bad)
		}
	}
}
