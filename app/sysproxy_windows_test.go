//go:build windows

package main

import (
	"net/http"
	"net/url"
	"testing"
)

func TestParseWindowsProxyServer(t *testing.T) {
	cases := []struct {
		name         string
		raw          string
		targetScheme string
		want         string
	}{
		{
			name:         "host-port shorthand",
			raw:          "127.0.0.1:7890",
			targetScheme: "https",
			want:         "http://127.0.0.1:7890",
		},
		{
			name:         "explicit http url",
			raw:          "http://127.0.0.1:10809",
			targetScheme: "https",
			want:         "http://127.0.0.1:10809",
		},
		{
			name:         "per-scheme matches https",
			raw:          "http=127.0.0.1:7890;https=127.0.0.1:7891;socks=127.0.0.1:7892",
			targetScheme: "https",
			want:         "http://127.0.0.1:7891",
		},
		{
			name:         "per-scheme falls back to http when https absent",
			raw:          "http=127.0.0.1:7890;ftp=127.0.0.1:7893",
			targetScheme: "https",
			want:         "http://127.0.0.1:7890",
		},
		{
			name:         "per-scheme falls back to socks5",
			raw:          "socks=127.0.0.1:10808",
			targetScheme: "https",
			want:         "socks5://127.0.0.1:10808",
		},
		{
			name:         "socks scheme normalized to socks5",
			raw:          "socks://127.0.0.1:10808",
			targetScheme: "https",
			want:         "socks5://127.0.0.1:10808",
		},
		{
			name:         "invalid port falls back cleanly to nil",
			raw:          "127.0.0.1:badport",
			targetScheme: "https",
			want:         "",
		},
		{
			name:         "missing hostname falls back cleanly to nil",
			raw:          ":7890",
			targetScheme: "https",
			want:         "",
		},
		{
			name:         "malformed url chars fall back cleanly to nil",
			raw:          "http://bad host:7890",
			targetScheme: "https",
			want:         "",
		},
		{
			name:         "empty string",
			raw:          "   ",
			targetScheme: "https",
			want:         "",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := parseWindowsProxyServer(tc.raw, tc.targetScheme)
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			gotStr := ""
			if got != nil {
				gotStr = got.String()
			}
			if gotStr != tc.want {
				t.Fatalf("parseWindowsProxyServer(%q, %q) = %q, want %q", tc.raw, tc.targetScheme, gotStr, tc.want)
			}
		})
	}
}

func TestResolveProxyWithFallbackPriority(t *testing.T) {
	req, _ := http.NewRequest(http.MethodGet, "https://raw.githubusercontent.com/getcairnos/desktop/main/latest.json", nil)
	envProxyURL, _ := url.Parse("http://127.0.0.1:9000")

	// 1. Env proxy wins over registry proxy.
	u, err := resolveProxyWithFallback(
		req,
		func(*http.Request) (*url.URL, error) { return envProxyURL, nil },
		func() (bool, string, error) { return true, "127.0.0.1:7890", nil },
	)
	if err != nil || u == nil || u.String() != "http://127.0.0.1:9000" {
		t.Fatalf("expected env proxy to win, got u=%v err=%v", u, err)
	}

	// 2. No env proxy -> falls back to Windows registry system proxy.
	u, err = resolveProxyWithFallback(
		req,
		func(*http.Request) (*url.URL, error) { return nil, nil },
		func() (bool, string, error) { return true, "http=127.0.0.1:7890;https=127.0.0.1:7891", nil },
	)
	if err != nil || u == nil || u.String() != "http://127.0.0.1:7891" {
		t.Fatalf("expected registry proxy fallback, got u=%v err=%v", u, err)
	}

	// 3. Registry ProxyEnable=0 -> direct (nil).
	u, err = resolveProxyWithFallback(
		req,
		func(*http.Request) (*url.URL, error) { return nil, nil },
		func() (bool, string, error) { return false, "127.0.0.1:7890", nil },
	)
	if err != nil || u != nil {
		t.Fatalf("expected nil when ProxyEnable=0, got u=%v err=%v", u, err)
	}

	// 4. Loopback target bypasses registry proxy.
	localReq, _ := http.NewRequest(http.MethodGet, "http://127.0.0.1:18080/api/client-downloads/helper-meta", nil)
	u, err = resolveProxyWithFallback(
		localReq,
		func(*http.Request) (*url.URL, error) { return nil, nil },
		func() (bool, string, error) { return true, "127.0.0.1:7890", nil },
	)
	if err != nil || u != nil {
		t.Fatalf("expected loopback request to bypass registry proxy, got u=%v err=%v", u, err)
	}
}
