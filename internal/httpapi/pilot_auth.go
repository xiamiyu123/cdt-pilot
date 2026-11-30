package httpapi

import (
	"crypto/subtle"
	"net"
	"net/http"
	"os"
	"strings"
)

func parseRemoteIP(remoteAddr string) net.IP {
	host := remoteAddr
	if h, _, err := net.SplitHostPort(remoteAddr); err == nil {
		host = h
	}
	return net.ParseIP(strings.TrimSpace(host))
}

func isLoopbackRemote(remoteAddr string) bool {
	ip := parseRemoteIP(remoteAddr)
	return ip != nil && ip.IsLoopback()
}

// isTrustedProxy returns true for loopback peers and, unless CDT_TRUSTED_PROXIES
// is explicitly configured, RFC1918/private bridge peers (e.g. Docker / local Nginx).
// Direct public internet peers are NEVER trusted for X-Forwarded-* headers.
func isTrustedProxy(remoteAddr string) bool {
	ip := parseRemoteIP(remoteAddr)
	if ip == nil {
		return false
	}
	if ip.IsLoopback() {
		return true
	}
	raw := strings.TrimSpace(os.Getenv("CDT_TRUSTED_PROXIES"))
	if raw == "" {
		return ip.IsPrivate()
	}
	for _, item := range strings.Split(raw, ",") {
		item = strings.TrimSpace(item)
		if item == "" {
			continue
		}
		if _, cidr, err := net.ParseCIDR(item); err == nil {
			if cidr.Contains(ip) {
				return true
			}
			continue
		}
		if parsed := net.ParseIP(item); parsed != nil && parsed.Equal(ip) {
			return true
		}
	}
	return false
}

// authenticatePluginToken validates Komari native plugin loopback requests via X-Plugin-Token.
func authenticatePluginToken(r *http.Request) (principal, bool) {
	expected := strings.TrimSpace(os.Getenv("CDT_PLUGIN_TOKEN"))
	if expected == "" || !isLoopbackRemote(r.RemoteAddr) {
		return principal{}, false
	}
	provided := strings.TrimSpace(r.Header.Get("X-Plugin-Token"))
	if provided == "" || subtle.ConstantTimeCompare([]byte(provided), []byte(expected)) != 1 {
		return principal{}, false
	}
	return principal{
		admin:  true,
		apiKey: true, // bypass cookie CSRF check for server-to-server loopback plugin proxy
		scopes: map[string]bool{"admin": true, "widget:read": true, "instance:control": true, "cron:run": true},
	}, true
}
