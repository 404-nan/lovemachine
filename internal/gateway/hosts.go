// /mcp の Host 検査（DNS rebinding 対策）。go-sdk の既定は loopback に来た依頼で Host が localhost 以外なら 403 にするが、
// 前段の tunnel（cloudflared）や socat は元の Host を付けて loopback に繋ぐので、設定で許した Host だけは通す。
package gateway

import (
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
)

// mcpAllowedHosts は public_url の Host と allowed_hosts を、照合用に小文字でまとめる。
// どちらも空なら nil（go-sdk の既定どおり localhost だけ）。
func mcpAllowedHosts(publicURL string, extra []string) ([]string, error) {
	var out []string
	if publicURL != "" {
		u, err := url.Parse(publicURL)
		if err != nil || u.Host == "" {
			return nil, fmt.Errorf("gateway.public_url must be an absolute URL with a host")
		}
		out = append(out, strings.ToLower(u.Host))
	}
	for _, h := range extra {
		if err := checkHostEntry(h); err != nil {
			return nil, err
		}
		out = append(out, strings.ToLower(h))
	}
	return out, nil
}

// checkHostEntry は allowed_hosts の1つが "名前" か "名前:ポート" だけであることを確かめる。
// URL・パス・ワイルドカード・空白は拒む（曖昧な許可を作らない）。
func checkHostEntry(h string) error {
	bad := fmt.Errorf("gateway.allowed_hosts entry %q must be a host or host:port (no scheme, path, or wildcard)", h)
	if h == "" || strings.ContainsAny(h, "/*@?# \t\r\n") {
		return bad
	}
	if strings.Contains(h, ":") { // IPv6 は [fd7a::1]:8421 の形で書く

		host, port, err := net.SplitHostPort(h)
		if err != nil || host == "" || port == "" {
			return bad
		}
	}
	return nil
}

// hostAllowed は依頼の Host が許可の一覧に入るかを返す。
// ポート付きの許可はそのポートだけ、ポート無しの許可は同じ名前ならどのポートでも通す。
func hostAllowed(reqHost string, allowed []string) bool {
	h := strings.ToLower(reqHost)
	name := h
	if n, _, err := net.SplitHostPort(h); err == nil {
		name = n
	}
	for _, a := range allowed {
		if _, _, err := net.SplitHostPort(a); err == nil {
			if a == h {
				return true
			}
		} else if a == name {
			return true
		}
	}
	return false
}

// isLoopbackAddr は go-sdk の判定と同じく、localhost か loopback の IP なら true。
func isLoopbackAddr(addr string) bool {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		host = strings.Trim(addr, "[]")
	}
	if host == "localhost" {
		return true
	}
	ip, err := netip.ParseAddr(host)
	return err == nil && ip.IsLoopback()
}

// guardHost は go-sdk の localhost 保護と同じ条件で断り、許した Host だけを通す。
// go-sdk 側の保護はこれを使う時だけ切る（New の allowedHosts が空なら使わない）。
func guardHost(allowed []string, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if la, ok := r.Context().Value(http.LocalAddrContextKey).(net.Addr); ok && la != nil {
			if isLoopbackAddr(la.String()) && !isLoopbackAddr(r.Host) && !hostAllowed(r.Host, allowed) {
				http.Error(w, fmt.Sprintf("Forbidden: invalid Host header %q", r.Host), http.StatusForbidden)
				return
			}
		}
		next.ServeHTTP(w, r)
	})
}
