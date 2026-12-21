//go:build windows

package main

import (
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
)

const internetSettingsRegSubkey = `Software\Microsoft\Windows\CurrentVersion\Internet Settings`

func isLoopbackHost(host string) bool {
	h := strings.ToLower(strings.TrimSpace(host))
	if h == "" {
		return false
	}
	if h == "localhost" || h == "127.0.0.1" || h == "::1" {
		return true
	}
	if ip := net.ParseIP(h); ip != nil && ip.IsLoopback() {
		return true
	}
	return false
}

// parseWindowsProxyServer parses Windows Internet Settings ProxyServer strings.
// Supports both single-endpoint forms ("127.0.0.1:7890", "http://127.0.0.1:7890")
// and per-scheme semicolon-separated forms ("http=127.0.0.1:7890;https=127.0.0.1:7891;socks=127.0.0.1:7892").
func parseWindowsProxyServer(raw string, targetScheme string) (*url.URL, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return nil, nil
	}

	schemeWant := strings.ToLower(strings.TrimSpace(targetScheme))
	if schemeWant == "" {
		schemeWant = "https"
	}

	normalizeEntry := func(entry string, defaultScheme string) (*url.URL, error) {
		val := strings.TrimSpace(entry)
		if val == "" {
			return nil, nil
		}
		if !strings.Contains(val, "://") {
			val = defaultScheme + "://" + val
		}
		u, err := url.Parse(val)
		if err != nil || u == nil {
			return nil, nil
		}
		scheme := strings.ToLower(strings.TrimSpace(u.Scheme))
		if scheme == "socks" {
			scheme = "socks5"
			u.Scheme = "socks5"
		}
		switch scheme {
		case "http", "https", "socks5", "socks5h":
		default:
			return nil, nil
		}
		if strings.TrimSpace(u.Hostname()) == "" {
			return nil, nil
		}
		if p := u.Port(); p != "" {
			portNum, pErr := strconv.Atoi(p)
			if pErr != nil || portNum < 1 || portNum > 65535 {
				return nil, nil
			}
		}
		return u, nil
	}

	if strings.Contains(s, "=") {
		byScheme := make(map[string]string)
		for _, part := range strings.Split(s, ";") {
			part = strings.TrimSpace(part)
			if part == "" {
				continue
			}
			k, v, ok := strings.Cut(part, "=")
			if !ok {
				continue
			}
			k = strings.ToLower(strings.TrimSpace(k))
			v = strings.TrimSpace(v)
			if k != "" && v != "" {
				byScheme[k] = v
			}
		}
		// Priority: exact target scheme (e.g. https) -> http -> socks/socks5
		if v, ok := byScheme[schemeWant]; ok {
			if u, err := normalizeEntry(v, "http"); err == nil && u != nil {
				return u, nil
			}
		}
		if schemeWant != "http" {
			if v, ok := byScheme["http"]; ok {
				if u, err := normalizeEntry(v, "http"); err == nil && u != nil {
					return u, nil
				}
			}
		}
		if v, ok := byScheme["socks5"]; ok {
			if u, err := normalizeEntry(v, "socks5"); err == nil && u != nil {
				return u, nil
			}
		}
		if v, ok := byScheme["socks"]; ok {
			if u, err := normalizeEntry(v, "socks5"); err == nil && u != nil {
				return u, nil
			}
		}
		return nil, nil
	}

	return normalizeEntry(s, "http")
}

func readWindowsSystemProxyFromReg() (bool, string, error) {
	enabled, ok, err := regReadDword(hkeyCurrentUser, internetSettingsRegSubkey, "ProxyEnable")
	if err != nil || !ok || enabled == 0 {
		return false, "", err
	}
	server, ok, err := regReadString(hkeyCurrentUser, internetSettingsRegSubkey, "ProxyServer")
	if err != nil || !ok {
		return false, "", err
	}
	return true, strings.TrimSpace(server), nil
}

func resolveProxyWithFallback(
	req *http.Request,
	envProxyFn func(*http.Request) (*url.URL, error),
	regReadFn func() (bool, string, error),
) (*url.URL, error) {
	if envProxyFn != nil {
		if u, err := envProxyFn(req); u != nil || err != nil {
			return u, err
		}
	}
	if req == nil || req.URL == nil || isLoopbackHost(req.URL.Hostname()) {
		return nil, nil
	}
	if regReadFn == nil {
		return nil, nil
	}
	enabled, proxyServer, err := regReadFn()
	if err != nil || !enabled || strings.TrimSpace(proxyServer) == "" {
		return nil, nil
	}
	u, err := parseWindowsProxyServer(proxyServer, req.URL.Scheme)
	if err != nil {
		return nil, nil
	}
	return u, nil
}

func resolveSystemProxyURL(req *http.Request) (*url.URL, error) {
	return resolveProxyWithFallback(req, http.ProxyFromEnvironment, readWindowsSystemProxyFromReg)
}
