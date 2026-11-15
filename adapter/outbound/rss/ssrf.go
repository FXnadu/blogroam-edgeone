package rss

import (
	"context"
	"fmt"
	"net"
	"net/netip"
	"net/url"
	"strings"
	"time"
)

// T-2.10 · SSRF 防护（X-04 S-01）。
//
// Feed URL、自动发现探测路径（F-07）、入驻自动检查（F-06）共用同一个
// 外呼客户端，因此白名单逻辑集中在本文件，F-09 §6 的「不得另写一份
// 带不同安全策略的实现」由结构保证：Client 持有唯一的 Guard 实例。
//
// 三层校验（缺一不可）：
//  1. URL 层（CheckRawURL/CheckURL）：协议、端口、userinfo、主机名
//     黑名单、DNS 解析后的全部 IP；
//  2. 重定向层（Client 的 CheckRedirect）：每一跳重新过 CheckURL
//     （X-04 S-01「重定向有层数上限，且每一跳重新过白名单」）；
//  3. 拨号层（Guard.DialContext）：解析得到 IP 后先校验、再按已校验的
//     IP 拨号 —— 校验与连接使用同一次解析结果，DNS rebinding 在
//     「校验后换 IP」的时间窗内无法得手。
//
// 拒绝一律返回 *BlockedError（错误码对应 E-09-06 / E-06-03），
// Reason 字段供 F-09 §4 的 error_summary 做枚举化原因计数。

// BlockedError 表示一次被 SSRF 白名单拒绝的外呼（X-04 S-01）。
type BlockedError struct {
	// Rule 是拒绝原因枚举（RuleXxx 常量），入库/日志用，不要拼进用户文案。
	Rule string
	// Host 是被拒绝的目标主机（原样保留，便于排障）。
	Host string
}

func (e *BlockedError) Error() string {
	return fmt.Sprintf("rss: 外呼被 SSRF 白名单拒绝（%s）：host=%s", e.Rule, e.Host)
}

// Reason 返回拒绝原因枚举（Rule 常量；供 crawl 的 error_summary 计数）。
func (e *BlockedError) Reason() string { return e.Rule }

// 拒绝原因枚举（X-03 §2：E-09xx / E-06-03 段的机器可读形态）。
const (
	RuleScheme      = "ssrf_scheme"       // 仅允许 http/https（X-04 S-01）
	RulePort        = "ssrf_port"         // 仅允许标准端口（X-05 ALLOWED_PORTS，默认 80/443）
	RuleUserinfo    = "ssrf_userinfo"     // URL 内嵌凭据，一律拒绝
	RuleLoopback    = "ssrf_loopback"     // 127.0.0.0/8、::1
	RulePrivate     = "ssrf_private"      // RFC1918 与 fc00::/7 唯一本地地址
	RuleLinkLocal   = "ssrf_link_local"   // 169.254/16、fe80::/10（含云元数据 169.254.169.254）
	RuleCGNAT       = "ssrf_cgnat"        // 100.64/10（含阿里云元数据 100.100.100.200）
	RuleMulticast   = "ssrf_multicast"    // 组播/链路本地组播
	RuleUnspecified = "ssrf_unspecified"  // 0.0.0.0、::
	RuleSpecial     = "ssrf_special"      // 192.0.0.0/24、198.18.0.0/15 等特殊用途段
	RuleHostname    = "ssrf_hostname"     // 主机名黑名单（云元数据别名）或空主机
	RuleRobotsDeny  = "robots_disallowed" // robots.txt 禁止本 UA 访问（X-04 S-01「遵守 robots」）
)

// 已知云元数据端点的主机名别名。IP 校验（169.254.169.254 等）是兜底，
// 这里只做提前拦截，让错误信息更可读。
var metadataHostnames = map[string]struct{}{
	"metadata.google.internal": {},
	"metadata.goog":            {},
	"metadata":                 {},
	"instance-data":            {}, // Oracle Cloud
}

// Resolver 抽象 DNS 解析，便于单测模拟 DNS rebinding（结构 §10.2：
// 不发网络请求也能写完整单测）。
type Resolver interface {
	LookupNetIP(ctx context.Context, network, host string) ([]netip.Addr, error)
}

type systemResolver struct{}

func (systemResolver) LookupNetIP(ctx context.Context, network, host string) ([]netip.Addr, error) {
	var r net.Resolver
	return r.LookupNetIP(ctx, network, host)
}

// Guard 是外呼白名单。零值不可用，一律通过 NewGuard 构造。
type Guard struct {
	allowedPorts  map[int]struct{}
	allowLoopback bool
	resolver      Resolver
}

// GuardOption 是 NewGuard 的可选参数。
type GuardOption func(*Guard)

// WithAllowedPorts 覆盖允许端口（默认 80/443；X-05 键 ALLOWED_PORTS）。
// 空 slice 保持默认。
func WithAllowedPorts(ports []int) GuardOption {
	return func(g *Guard) {
		if len(ports) == 0 {
			return
		}
		m := make(map[int]struct{}, len(ports))
		for _, p := range ports {
			m[p] = struct{}{}
		}
		g.allowedPorts = m
	}
}

// WithResolver 注入 DNS 解析器（测试用）；nil 保持默认系统解析器。
func WithResolver(r Resolver) GuardOption {
	return func(g *Guard) {
		if r != nil {
			g.resolver = r
		}
	}
}

// WithLoopbackAllowed 放行环回地址并豁免端口检查。
// 仅供本地单测（httptest 监听 127.0.0.1 随机端口）；生产路径绝不开启。
func WithLoopbackAllowed(ok bool) GuardOption {
	return func(g *Guard) { g.allowLoopback = ok }
}

// NewGuard 构造默认白名单：仅 http/https、仅 80/443、拒绝环回/内网/
// 链路本地/CGNAT/特殊段、拒绝元数据主机名。
func NewGuard(opts ...GuardOption) *Guard {
	g := &Guard{
		allowedPorts: map[int]struct{}{80: {}, 443: {}},
		resolver:     systemResolver{},
	}
	for _, opt := range opts {
		opt(g)
	}
	return g
}

// CheckRawURL 解析并校验一个完整 URL 字符串（F-06 / F-09 的外呼入口）。
// URL 非法返回普通 error；命中白名单返回 *BlockedError。
func (g *Guard) CheckRawURL(raw string) (*url.URL, error) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return nil, fmt.Errorf("rss: URL 无法解析: %w", err)
	}
	if err := g.CheckURL(u); err != nil {
		return nil, err
	}
	return u, nil
}

// CheckURL 按 X-04 S-01 校验已解析的 URL。重定向的每一跳都会调用。
func (g *Guard) CheckURL(u *url.URL) error {
	scheme := strings.ToLower(u.Scheme)
	if scheme != "http" && scheme != "https" {
		return &BlockedError{Rule: RuleScheme, Host: u.String()}
	}
	if u.User != nil {
		return &BlockedError{Rule: RuleUserinfo, Host: u.Host}
	}
	host := u.Hostname()
	if host == "" {
		return &BlockedError{Rule: RuleHostname, Host: u.String()}
	}
	if err := g.checkPort(u); err != nil {
		return err
	}
	if _, blocked := metadataHostnames[strings.ToLower(strings.TrimSuffix(host, "."))]; blocked {
		return &BlockedError{Rule: RuleHostname, Host: host}
	}
	// 主机名黑名单只拦「名字」，地址判定统一走 checkHost。
	// DNS 解析没有独立超时预算：由调用方（Fetch 的 10s）控制；
	// net.Resolver 自身受系统 DNS 超时约束。
	return g.checkHost(host)
}

// CheckHostLiteral 只做 IP 字面量校验、不做 DNS 解析。
// 用于条目 URL 的「指向内网」检查（F-10 E-10-03）：抓取轮次里要对
// 每篇文章的 URL 做校验，逐个 DNS 解析的代价不可接受，字面量足够
// 拦住绝大多数构造型内网地址；对域名型条目 URL 的完整校验发生在
// 浏览器点击时（本站从不抓取文章正文页）。
func (g *Guard) CheckHostLiteral(host string) error {
	host = strings.TrimSpace(host)
	if host == "" {
		return &BlockedError{Rule: RuleHostname, Host: host}
	}
	if ip, err := netip.ParseAddr(strings.Trim(host, "[]")); err == nil {
		return g.checkIP(ip)
	}
	return nil // 域名：字面量校验放行，见方法注释
}

// checkHost：IP 字面量直接校验；域名先解析、全部 IP 都必须通过
// （返回的任一地址命中内网即整体拒绝，防止「公网 + 内网」混合记录）。
func (g *Guard) checkHost(host string) error {
	if ip, err := netip.ParseAddr(strings.Trim(host, "[]")); err == nil {
		return g.checkIP(ip)
	}
	// DNS 预解析必须自带超时：这里早于 Client 的 10s 请求预算，用
	// context.Background() 会让一个不响应的 DNS 把 20 个抓取 worker 挂住。
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	ips, err := g.resolver.LookupNetIP(ctx, "ip", host)
	if err != nil {
		// DNS 失败是「源不可达」类故障（E-09-02），不是 SSRF 拒绝，
		// 交由 F-07 按普通失败计数。
		return fmt.Errorf("rss: DNS 解析失败 host=%s: %w", host, err)
	}
	if len(ips) == 0 {
		return &BlockedError{Rule: RuleHostname, Host: host}
	}
	for _, ip := range ips {
		if err := g.checkIP(ip); err != nil {
			return err
		}
	}
	return nil
}

func (g *Guard) checkPort(u *url.URL) error {
	p := u.Port()
	if p == "" {
		return nil // 协议默认端口（http=80 / https=443），均在白名单内
	}
	if g.allowLoopback && isLoopbackHost(u.Hostname()) {
		return nil // 测试逃生口：本地 httptest 使用随机端口
	}
	var port int
	if _, err := fmt.Sscanf(p, "%d", &port); err != nil {
		return &BlockedError{Rule: RulePort, Host: u.Host}
	}
	if _, ok := g.allowedPorts[port]; !ok {
		return &BlockedError{Rule: RulePort, Host: u.Host}
	}
	return nil
}

func isLoopbackHost(host string) bool {
	ip, err := netip.ParseAddr(strings.Trim(host, "[]"))
	return err == nil && (ip.IsLoopback() || (ip.Is4In6() && ip.Unmap().IsLoopback()))
}

// checkIP 判定单个地址是否允许外呼。IPv4-mapped IPv6 先归一成 IPv4。
func (g *Guard) checkIP(ip netip.Addr) error {
	if ip.Is4In6() {
		ip = ip.Unmap()
	}
	host := ip.String()
	blocked := func(rule string) error { return &BlockedError{Rule: rule, Host: host} }
	switch {
	case ip.IsLoopback():
		if g.allowLoopback {
			return nil
		}
		return blocked(RuleLoopback)
	case ip.IsPrivate(): // 10/8、172.16/12、192.168/16、fc00::/7
		return blocked(RulePrivate)
	case ip.IsLinkLocalUnicast(): // 169.254/16（含 169.254.169.254）、fe80::/10
		return blocked(RuleLinkLocal)
	case ip.IsMulticast() || ip.IsLinkLocalMulticast():
		return blocked(RuleMulticast)
	case ip.IsUnspecified(): // 0.0.0.0、::
		return blocked(RuleUnspecified)
	case containsIP(cgnatPrefix, ip): // 100.64/10（含 100.100.100.200）
		return blocked(RuleCGNAT)
	case containsIP(ietfPrefix, ip) || containsIP(benchmarkPrefix, ip): // 192.0.0.0/24、198.18.0.0/15
		return blocked(RuleSpecial)
	default:
		return nil // 全球单播公网地址，放行
	}
}

var (
	cgnatPrefix     = mustPrefix("100.64.0.0/10")
	ietfPrefix      = mustPrefix("192.0.0.0/24")
	benchmarkPrefix = mustPrefix("198.18.0.0/15")
)

func mustPrefix(s string) netip.Prefix {
	p, err := netip.ParsePrefix(s)
	if err != nil {
		panic("rss: 非法定义网段 " + s)
	}
	return p
}

func containsIP(p netip.Prefix, ip netip.Addr) bool {
	if ip.Is4In6() {
		ip = ip.Unmap()
	}
	return p.Contains(ip)
}

// DialContext 是 http.Transport 的拨号钩子（第 3 层校验）：
// 先解析、校验全部 IP，再按已校验的 IP 拨号，杜绝校验后 DNS 记录
// 切换（rebinding）。重定向跳到新主机时 net/http 会重新走这里。
func (g *Guard) DialContext(ctx context.Context, network, addr string) (net.Conn, error) {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return nil, fmt.Errorf("rss: 非法拨号地址 %q: %w", addr, err)
	}
	ips, err := g.resolveForDial(ctx, host)
	if err != nil {
		return nil, err
	}
	if len(ips) == 0 {
		return nil, &BlockedError{Rule: RuleHostname, Host: host}
	}
	for _, ip := range ips {
		if err := g.checkIP(ip); err != nil {
			return nil, err
		}
	}
	d := net.Dialer{Timeout: dialTimeout}
	var lastErr error
	for _, ip := range ips {
		conn, err := d.DialContext(ctx, network, net.JoinHostPort(ip.String(), port))
		if err == nil {
			return conn, nil
		}
		lastErr = err
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
	}
	return nil, lastErr
}

// dialTimeout 是单次 TCP 拨号上限；总预算仍由各请求的 context 控制
// （需求 4.3 的单源 10s 在 Client 层生效）。
const dialTimeout = 10 * time.Second

func (g *Guard) resolveForDial(ctx context.Context, host string) ([]netip.Addr, error) {
	if ip, err := netip.ParseAddr(strings.Trim(host, "[]")); err == nil {
		return []netip.Addr{ip}, nil
	}
	return g.resolver.LookupNetIP(ctx, "ip", host)
}
