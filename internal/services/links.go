package services

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"syscall"
	"time"
)

const (
	linkCacheTTL        = 30 * time.Minute
	linkCacheMaxEntries = 1000
)

type cacheEntry struct {
	expires time.Time
	value   string
}

var (
	linkCacheMu    sync.Mutex
	linkCache      = make(map[string]cacheEntry)
	linkCacheOrder []string
	reBadURLBody   = regexp.MustCompile(`(?i)\s|<html`)
)

func isPublicIP(addr netip.Addr) bool {
	addr = addr.Unmap()
	if !addr.IsGlobalUnicast() || addr.Zone() != "" {
		return false
	}
	if addr.IsLoopback() || addr.IsPrivate() || addr.IsLinkLocalUnicast() ||
		addr.IsLinkLocalMulticast() || addr.IsMulticast() || addr.IsUnspecified() {
		return false
	}
	// Match Python ipaddress.is_global for special-use/documentation ranges as
	// well as RFC1918, CGNAT, loopback, link-local and multicast addresses.
	blocked := []string{
		"0.0.0.0/8", "10.0.0.0/8", "100.64.0.0/10", "127.0.0.0/8",
		"169.254.0.0/16", "172.16.0.0/12", "192.0.0.0/24", "192.0.2.0/24",
		"192.88.99.0/24", "192.168.0.0/16", "198.18.0.0/15", "198.51.100.0/24",
		"203.0.113.0/24", "224.0.0.0/4", "240.0.0.0/4",
		"64:ff9b::/96", "2001::/32", "64:ff9b:1::/48", "100::/64", "2001:db8::/32", "2002::/16", "3fff::/20",
	}
	for _, raw := range blocked {
		prefix, err := netip.ParsePrefix(raw)
		if err == nil && prefix.Contains(addr) {
			return false
		}
	}
	return true
}

// NormalizedProviderURL validates and normalizes a shortener provider URL (blocks SSRF/private IPs).
func NormalizedProviderURL(baseURL string) (string, error) {
	value := strings.TrimSpace(baseURL)
	if value == "" {
		return "", errors.New("Shortener provider URL is required")
	}
	if !strings.Contains(value, "://") {
		value = "https://" + value
	}
	parsed, err := url.Parse(value)
	if err != nil {
		return "", errors.New("Shortener provider URL must be a valid HTTP(S) URL")
	}
	scheme := strings.ToLower(parsed.Scheme)
	if (scheme != "http" && scheme != "https") || parsed.Hostname() == "" {
		return "", errors.New("Shortener provider URL must be a valid HTTP(S) URL")
	}
	if parsed.User != nil {
		return "", errors.New("Shortener provider URL must not contain embedded credentials")
	}
	host := strings.TrimRight(strings.ToLower(parsed.Hostname()), ".")
	if host == "localhost" || host == "localhost.localdomain" ||
		strings.HasSuffix(host, ".localhost") || strings.HasSuffix(host, ".local") ||
		strings.HasSuffix(host, ".internal") || strings.HasSuffix(host, ".test") {
		return "", errors.New("Shortener provider URL cannot target a local or internal hostname")
	}
	if addr, parseErr := netip.ParseAddr(host); parseErr == nil {
		if !isPublicIP(addr) {
			return "", errors.New("Shortener provider URL cannot target a private or non-public IP address")
		}
	}
	path := strings.TrimRight(parsed.Path, "/")
	if (host == "gplinks.com" || host == "www.gplinks.com" || host == "gplinks.in" || host == "www.gplinks.in") &&
		(path == "" || path == "/api") {
		return "https://api.gplinks.com/st", nil
	}
	if host == "api.gplinks.com" && (path == "" || path == "/st") {
		return "https://api.gplinks.com/st", nil
	}
	if host == "ouo.io" || host == "www.ouo.io" || host == "ouo.press" || host == "www.ouo.press" {
		return fmt.Sprintf("%s://%s", parsed.Scheme, parsed.Host), nil
	}
	if path != "" {
		return strings.TrimRight(value, "/"), nil
	}
	return fmt.Sprintf("%s://%s/api", parsed.Scheme, parsed.Host), nil
}

func isHTTPURL(value string) bool {
	parsed, err := url.Parse(strings.TrimSpace(value))
	if err != nil {
		return false
	}
	scheme := strings.ToLower(parsed.Scheme)
	return (scheme == "http" || scheme == "https") && parsed.Hostname() != ""
}

func extractShortURL(data any, rawText string) (string, error) {
	if s, ok := data.(string); ok {
		candidate := strings.ReplaceAll(strings.Trim(strings.TrimSpace(s), `"`), `\/`, `/`)
		if isHTTPURL(candidate) && !reBadURLBody.MatchString(candidate) {
			return candidate, nil
		}
		var decoded any
		if err := json.Unmarshal([]byte(candidate), &decoded); err == nil {
			data = decoded
		} else {
			lower := strings.ToLower(strings.TrimLeft(candidate, " \t\n"))
			if strings.HasPrefix(lower, "<!doctype") || strings.HasPrefix(lower, "<html") {
				return "", errors.New("Provider returned HTML instead of JSON; an anti-bot or Cloudflare page may be blocking the API")
			}
			if rawText == "" {
				preview := candidate
				if len(preview) > 120 {
					preview = preview[:120]
				}
				if preview == "" {
					preview = "empty response"
				}
				return "", fmt.Errorf("Provider returned an unrecognized response: %s", preview)
			}
		}
	}

	if m, ok := data.(map[string]any); ok {
		keys := []string{
			"short_url", "shortUrl", "shortenedUrl", "shortened_url",
			"shortenedLink", "shortened_link", "shortlink", "shortLink",
			"short_link", "shortened", "short", "result_url", "link", "url",
		}
		for _, k := range keys {
			if cand, ok := m[k].(string); ok && isHTTPURL(cand) {
				return strings.ReplaceAll(strings.TrimSpace(cand), `\/`, `/`), nil
			}
		}
		for _, k := range []string{"data", "result", "output"} {
			if nested, exists := m[k]; exists && nested != nil {
				if u, err := extractShortURL(nested, ""); err == nil {
					return u, nil
				}
			}
		}
		status := strings.ToLower(fmt.Sprint(m["status"]))
		if status == "error" || status == "failed" || status == "failure" || status == "false" || m["success"] == false {
			for _, mk := range []string{"message", "error", "msg"} {
				if v, ok := m[mk]; ok && v != nil && fmt.Sprint(v) != "" {
					return "", errors.New(fmt.Sprint(v))
				}
			}
			return "", errors.New("Provider rejected the API request")
		}
		for _, mk := range []string{"message", "error", "msg"} {
			if v, ok := m[mk]; ok && v != nil && fmt.Sprint(v) != "" {
				return "", errors.New(fmt.Sprint(v))
			}
		}
	}

	if rawText != "" {
		candidate := strings.ReplaceAll(strings.Trim(strings.TrimSpace(rawText), `"`), `\/`, `/`)
		if isHTTPURL(candidate) && !reBadURLBody.MatchString(candidate) {
			return candidate, nil
		}
		lower := strings.ToLower(candidate)
		if strings.HasPrefix(lower, "<!doctype html") || strings.HasPrefix(lower, "<html") {
			return "", errors.New("Provider returned HTML instead of a short URL (possible anti-bot challenge)")
		}
	}
	return "", errors.New("Provider response did not contain a valid short URL")
}

// Check the resolved address immediately before connect. A hostname-only
// check would not protect against DNS changes or local address records.
func providerAddress(_ string, address string, _ syscall.RawConn) error {
	target, err := netip.ParseAddrPort(address)
	if err != nil || !isPublicIP(target.Addr()) {
		return errors.New("unsafe provider destination")
	}
	return nil
}

var providerClient = &http.Client{
	Timeout: 12 * time.Second,
	Transport: &http.Transport{
		DialContext:     (&net.Dialer{Timeout: 8 * time.Second, Control: providerAddress}).DialContext,
		IdleConnTimeout: 90 * time.Second, MaxIdleConns: 16, TLSHandshakeTimeout: 8 * time.Second,
	},
	CheckRedirect: func(req *http.Request, via []*http.Request) error {
		if len(via) >= 5 || req.URL.User != nil || !strings.EqualFold(req.URL.Host, via[0].URL.Host) || req.URL.Scheme != via[0].URL.Scheme {
			return http.ErrUseLastResponse
		}
		return nil
	},
}

func fetchShortener(ctx context.Context, client *http.Client, method, endpoint string, params map[string]string, jsonData map[string]any, headers map[string]string) (string, error) {
	u, err := url.Parse(endpoint)
	if err != nil {
		return "", err
	}
	if len(params) > 0 {
		q := u.Query()
		for k, v := range params {
			q.Set(k, v)
		}
		u.RawQuery = q.Encode()
	}

	var bodyReader io.Reader
	if jsonData != nil {
		b, err := json.Marshal(jsonData)
		if err != nil {
			return "", err
		}
		bodyReader = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, u.String(), bodyReader)
	if err != nil {
		return "", err
	}
	req.Header.Set("User-Agent", "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/124.0.0.0 Safari/537.36")
	req.Header.Set("Accept", "application/json, text/plain, */*")
	req.Header.Set("Accept-Language", "en-US,en;q=0.9")
	if jsonData != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}

	resp, err := client.Do(req)
	if err != nil {
		return "", errors.New("Shortener provider request failed")
	}
	defer resp.Body.Close()

	rawBytes, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return "", err
	}
	body := string(rawBytes)
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", fmt.Errorf("Provider returned HTTP %d", resp.StatusCode)
	}
	var decoded any
	if err := json.Unmarshal(rawBytes, &decoded); err != nil {
		decoded = nil
	}
	result, err := extractShortURL(decoded, body)
	if err != nil {
		return "", errors.New("Provider did not return a valid short URL")
	}
	return result, nil
}

func linkCacheKey(domain, token, longURL string) string {
	th := sha256.Sum256([]byte(token))
	sum := sha256.Sum256([]byte(fmt.Sprintf("%s|%s|%s", domain, hex.EncodeToString(th[:]), longURL)))
	return hex.EncodeToString(sum[:])
}

func cacheGet(key string) (string, bool) {
	now := time.Now()
	linkCacheMu.Lock()
	defer linkCacheMu.Unlock()
	item, ok := linkCache[key]
	if !ok {
		return "", false
	}
	if !item.expires.After(now) {
		delete(linkCache, key)
		return "", false
	}
	return item.value, true
}

func cacheSet(key, value string) {
	now := time.Now()
	linkCacheMu.Lock()
	defer linkCacheMu.Unlock()
	for k, v := range linkCache {
		if !v.expires.After(now) {
			delete(linkCache, k)
		}
	}
	for len(linkCache) >= linkCacheMaxEntries && len(linkCacheOrder) > 0 {
		oldest := linkCacheOrder[0]
		linkCacheOrder = linkCacheOrder[1:]
		delete(linkCache, oldest)
	}
	if _, exists := linkCache[key]; !exists {
		linkCacheOrder = append(linkCacheOrder, key)
	}
	linkCache[key] = cacheEntry{expires: now.Add(linkCacheTTL), value: value}
}

// ShortenURL shortens longURL using known shortener contracts or generic API discovery.
func ShortenURL(ctx context.Context, baseURL, apiToken, longURL string) (string, error) {
	if !isHTTPURL(longURL) {
		return "", errors.New("The URL to shorten must be a valid HTTP(S) URL")
	}
	token := strings.TrimSpace(apiToken)
	endpoint, err := NormalizedProviderURL(baseURL)
	if err != nil {
		return "", err
	}
	parsedEndpoint, _ := url.Parse(endpoint)
	host := strings.ToLower(parsedEndpoint.Hostname())
	rawDomainURL := baseURL
	if !strings.Contains(rawDomainURL, "://") {
		rawDomainURL = "https://" + rawDomainURL
	}
	parsedBase, _ := url.Parse(rawDomainURL)
	domain := ""
	if parsedBase != nil {
		domain = strings.ToLower(parsedBase.Hostname())
	}

	keyless := map[string]bool{
		"is.gd": true, "www.is.gd": true,
		"v.gd": true, "www.v.gd": true,
		"tinyurl.com": true, "www.tinyurl.com": true,
		"cleanuri.com": true, "www.cleanuri.com": true,
	}
	if token == "" && !keyless[host] && !keyless[domain] {
		return "", errors.New("Shortener API token is required for this provider")
	}

	keyDomain := domain
	if keyDomain == "" {
		keyDomain = host
	}
	cKey := linkCacheKey(keyDomain, token, longURL)
	if cached, ok := cacheGet(cKey); ok {
		return cached, nil
	}

	client := providerClient
	var result string

	switch {
	case strings.Contains(domain, "shareus") || strings.Contains(host, "shareus"):
		result, err = fetchShortener(ctx, client, http.MethodGet, "https://api.shareus.io/easy_api",
			map[string]string{"key": token, "link": longURL}, nil, nil)
	case strings.Contains(domain, "ouo.") || host == "ouo.io" || host == "www.ouo.io" || host == "ouo.press" || host == "www.ouo.press":
		result, err = fetchShortener(ctx, client, http.MethodGet, fmt.Sprintf("https://%s/api/%s", host, url.PathEscape(token)),
			map[string]string{"s": longURL}, nil, nil)
	case strings.Contains(domain, "shorte.st") || strings.Contains(domain, "gestyy"):
		result, err = fetchShortener(ctx, client, http.MethodPut, "https://api.shorte.st/v1/data/url",
			nil, map[string]any{"urlToShorten": longURL}, map[string]string{"public-api-token": token})
	case strings.Contains(domain, "bit.ly") || strings.Contains(domain, "bitly.com"):
		result, err = fetchShortener(ctx, client, http.MethodPost, "https://api-ssl.bitly.com/v4/shorten",
			nil, map[string]any{"long_url": longURL}, map[string]string{"Authorization": "Bearer " + token})
	case strings.Contains(domain, "adfoc.us"):
		result, err = fetchShortener(ctx, client, http.MethodGet, "https://adfoc.us/api/",
			map[string]string{"key": token, "url": longURL}, nil, nil)
	case strings.Contains(domain, "cutt.ly"):
		result, err = fetchShortener(ctx, client, http.MethodGet, "https://cutt.ly/api/api.php",
			map[string]string{"key": token, "short": longURL}, nil, nil)
	case host == "is.gd" || host == "www.is.gd" || host == "v.gd" || host == "www.v.gd" ||
		domain == "is.gd" || domain == "www.is.gd" || domain == "v.gd" || domain == "www.v.gd":
		svc := domain
		if host == "is.gd" || host == "www.is.gd" || host == "v.gd" || host == "www.v.gd" {
			svc = host
		}
		result, err = fetchShortener(ctx, client, http.MethodGet, fmt.Sprintf("https://%s/create.php", svc),
			map[string]string{"format": "simple", "url": longURL}, nil, nil)
	case strings.Contains(domain, "tinyurl.com"):
		result, err = fetchShortener(ctx, client, http.MethodGet, "https://tinyurl.com/api-create.php",
			map[string]string{"url": longURL}, nil, nil)
	case strings.Contains(domain, "cleanuri.com"):
		result, err = fetchShortener(ctx, client, http.MethodPost, "https://cleanuri.com/api/v1/shorten",
			nil, map[string]any{"url": longURL}, nil)
	default:
		baseDomain := strings.TrimPrefix(strings.TrimPrefix(domain, "www."), "api.")
		type candidate struct {
			endpoint string
			params   map[string]string
		}
		candidates := []candidate{
			{endpoint, map[string]string{"api": token, "url": longURL}},
			{fmt.Sprintf("https://api.%s/api", baseDomain), map[string]string{"api": token, "url": longURL}},
			{fmt.Sprintf("https://%s/api", baseDomain), map[string]string{"api": token, "url": longURL, "format": "text"}},
			{fmt.Sprintf("https://api.%s/api", baseDomain), map[string]string{"api": token, "url": longURL, "format": "text"}},
			{fmt.Sprintf("https://%s/easy_api", baseDomain), map[string]string{"key": token, "link": longURL}},
		}
		seen := make(map[string]bool)
		var lastErr string
		for _, c := range candidates {
			sig := fmt.Sprintf("%s|%v", c.endpoint, c.params)
			if seen[sig] {
				continue
			}
			seen[sig] = true
			res, fetchErr := fetchShortener(ctx, client, http.MethodGet, c.endpoint, c.params, nil, nil)
			if fetchErr == nil && res != "" {
				result = res
				err = nil
				break
			}
			if fetchErr != nil {
				s := fetchErr.Error()
				if len(s) > 100 {
					s = s[:100]
				}
				lastErr = s
			}
		}
		if result == "" {
			if lastErr == "" {
				lastErr = "No compatible API endpoint responded"
			}
			return "", fmt.Errorf("Shortener API discovery failed: %s", lastErr)
		}
	}

	if err != nil {
		return "", err
	}
	if token != "" && (strings.Contains(result, token) || strings.Contains(result, url.QueryEscape(token)) || strings.Contains(result, url.PathEscape(token))) {
		return "", errors.New("Provider echoed credentials")
	}
	cacheSet(cKey, result)
	return result, nil
}

// GetShortlink tries primary provider and falls back to optional backup provider.
func GetShortlink(ctx context.Context, longURL, primaryDomain, primaryAPI, backupDomain, backupAPI string) (string, error) {
	res, err := ShortenURL(ctx, primaryDomain, primaryAPI, longURL)
	if err == nil {
		return res, nil
	}
	if strings.TrimSpace(backupDomain) != "" {
		backupRes, bErr := ShortenURL(ctx, backupDomain, backupAPI, longURL)
		if bErr == nil {
			return backupRes, nil
		}
		return "", fmt.Errorf("Primary and backup shorteners both failed. Primary: %v; backup: %v", err, bErr)
	}
	return "", err
}
