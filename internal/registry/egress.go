package registry

import (
	"context"
	"crypto/tls"
	"net"
	"strings"
	"time"
)

// EgressEnv overrides egress detection: auto (default), direct or proxy.
const EgressEnv = "HANGAR_EGRESS"

// ProxyConfigured reports whether an HTTP(S) proxy is set in the environment.
func ProxyConfigured(getenv func(string) string) bool {
	for _, k := range []string{"HTTPS_PROXY", "https_proxy", "HTTP_PROXY", "http_proxy"} {
		if getenv(k) != "" {
			return true
		}
	}
	return false
}

// DetectEgress chooses how image caches reach the internet. Corporate
// networks often set a proxy that is far slower for large registry downloads
// than the direct route a VPN also allows, so when a proxy is configured
// hangar checks whether a direct TLS connection to Docker Hub works and, if
// so, bypasses the proxy. HANGAR_EGRESS=direct|proxy overrides the check.
func DetectEgress(ctx context.Context, getenv func(string) string, dial func(ctx context.Context, network, addr string) (net.Conn, error)) (mode, reason string) {
	switch strings.ToLower(strings.TrimSpace(getenv(EgressEnv))) {
	case EgressDirect:
		return EgressDirect, EgressEnv + "=direct"
	case EgressProxy:
		return EgressProxy, EgressEnv + "=proxy"
	}
	if !ProxyConfigured(getenv) {
		return EgressDirect, "no proxy configured"
	}
	if dial == nil {
		d := &tls.Dialer{NetDialer: &net.Dialer{Timeout: 3 * time.Second}, Config: &tls.Config{ServerName: "registry-1.docker.io", MinVersion: tls.VersionTLS12}}
		dial = d.DialContext
	}
	ctx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	conn, err := dial(ctx, "tcp", "registry-1.docker.io:443")
	if err != nil {
		return EgressProxy, "direct internet access is blocked"
	}
	_ = conn.Close()
	return EgressDirect, "direct internet access works, bypassing the proxy"
}
