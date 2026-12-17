// Package config は環境変数からサーバー設定を読み込む。
package config

import (
	"encoding/base64"
	"errors"
	"fmt"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"
)

// Config はサーバー全体の設定。
type Config struct {
	ListenAddr        string
	BaseURL           *url.URL
	DataDir           string
	SecretKey         []byte
	OIDCIssuer        string
	OIDCClientID      string
	OIDCClientSecret  string
	OIDCScopes        []string
	AllowedEmails     []string
	AllowedGroups     []string
	GroupsClaim       string
	ScanInterval      time.Duration
	ScanWorkers       int
	TrustProxyHeaders bool
	SMBAllowedHosts   []string
	// CORSAllowedOrigins は /opds への CORS を許可するオリジン (正規化済み)。空なら CORS 無効。
	CORSAllowedOrigins []string
	LogLevel           string
	SessionTTL         time.Duration
	PageCacheMaxMB     int
	PagePrefetch       int
	// PagePrefetchParallel は先読みの同時圧縮数。0 なら自動 (CPU 数、最大 4)。
	PagePrefetchParallel int
}

// Load は環境変数から設定を読み込み、検証する。
func Load() (*Config, error) {
	return load(os.Getenv)
}

func load(getenv func(string) string) (*Config, error) {
	c := &Config{
		ListenAddr:       withDefault(getenv("LISTEN_ADDR"), ":8080"),
		DataDir:          withDefault(getenv("DATA_DIR"), "./data"),
		OIDCIssuer:       getenv("OIDC_ISSUER"),
		OIDCClientID:     getenv("OIDC_CLIENT_ID"),
		OIDCClientSecret: getenv("OIDC_CLIENT_SECRET"),
		OIDCScopes:       splitList(withDefault(getenv("OIDC_SCOPES"), "openid,profile,email")),
		AllowedEmails:    splitList(getenv("ALLOWED_EMAILS")),
		AllowedGroups:    splitList(getenv("ALLOWED_GROUPS")),
		GroupsClaim:      withDefault(getenv("GROUPS_CLAIM"), "groups"),
		SMBAllowedHosts:  splitList(getenv("SMB_ALLOWED_HOSTS")),
		LogLevel:         withDefault(getenv("LOG_LEVEL"), "info"),
	}
	var errs []error

	base := getenv("BASE_URL")
	if base == "" {
		errs = append(errs, errors.New("BASE_URL is required"))
	} else {
		u, err := url.Parse(strings.TrimRight(base, "/"))
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
			errs = append(errs, fmt.Errorf("BASE_URL is invalid: %q", base))
		} else {
			c.BaseURL = u
		}
	}

	key := getenv("SECRET_KEY")
	if key == "" {
		errs = append(errs, errors.New("SECRET_KEY is required (32 bytes, base64)"))
	} else {
		b, err := base64.StdEncoding.DecodeString(key)
		if err != nil || len(b) != 32 {
			errs = append(errs, errors.New("SECRET_KEY must be 32 bytes encoded in base64 (e.g. `openssl rand -base64 32`)"))
		} else {
			c.SecretKey = b
		}
	}

	if c.OIDCIssuer == "" || c.OIDCClientID == "" {
		errs = append(errs, errors.New("OIDC_ISSUER and OIDC_CLIENT_ID are required"))
	}
	if len(c.AllowedEmails) == 0 && len(c.AllowedGroups) == 0 {
		errs = append(errs, errors.New("at least one of ALLOWED_EMAILS or ALLOWED_GROUPS is required"))
	}

	var err error
	if c.ScanInterval, err = parseDuration(getenv("SCAN_INTERVAL"), time.Hour); err != nil {
		errs = append(errs, fmt.Errorf("SCAN_INTERVAL: %w", err))
	}
	if c.SessionTTL, err = parseDuration(getenv("SESSION_TTL"), 7*24*time.Hour); err != nil {
		errs = append(errs, fmt.Errorf("SESSION_TTL: %w", err))
	}
	c.ScanWorkers = 4
	if v := getenv("SCAN_WORKERS"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 {
			errs = append(errs, fmt.Errorf("SCAN_WORKERS must be a positive integer: %q", v))
		} else {
			c.ScanWorkers = n
		}
	}
	if c.PageCacheMaxMB, err = parseNonNegative(getenv("PAGE_CACHE_MAX_MB"), 1024); err != nil {
		errs = append(errs, fmt.Errorf("PAGE_CACHE_MAX_MB: %w", err))
	}
	if c.PagePrefetch, err = parseNonNegative(getenv("PAGE_PREFETCH"), 10); err != nil {
		errs = append(errs, fmt.Errorf("PAGE_PREFETCH: %w", err))
	}
	if c.PagePrefetchParallel, err = parseNonNegative(getenv("PAGE_PREFETCH_PARALLEL"), 0); err != nil {
		errs = append(errs, fmt.Errorf("PAGE_PREFETCH_PARALLEL: %w", err))
	}
	for _, o := range splitList(getenv("CORS_ALLOWED_ORIGINS")) {
		n, err := normalizeOrigin(o)
		if err != nil {
			errs = append(errs, fmt.Errorf("CORS_ALLOWED_ORIGINS: %w", err))
			continue
		}
		c.CORSAllowedOrigins = append(c.CORSAllowedOrigins, n)
	}
	if v := getenv("TRUST_PROXY_HEADERS"); v != "" {
		b, err := strconv.ParseBool(v)
		if err != nil {
			errs = append(errs, fmt.Errorf("TRUST_PROXY_HEADERS must be a boolean: %q", v))
		}
		c.TrustProxyHeaders = b
	}

	if err := errors.Join(errs...); err != nil {
		return nil, err
	}
	return c, nil
}

// SecureCookies は Cookie に Secure 属性を付けるべきかを返す。
func (c *Config) SecureCookies() bool { return c.BaseURL.Scheme == "https" }

// URL は BASE_URL を基準に絶対 URL を組み立てる。
func (c *Config) URL(path string) string {
	return c.BaseURL.String() + path
}

// parseNonNegative は 0 以上の整数を読む。空なら def。
func parseNonNegative(v string, def int) (int, error) {
	if v == "" {
		return def, nil
	}
	n, err := strconv.Atoi(v)
	if err != nil || n < 0 {
		return 0, fmt.Errorf("must be a non-negative integer: %q", v)
	}
	return n, nil
}

// normalizeOrigin は "https://reader.example.com" 形式のオリジンを検証し、ブラウザが送る Origin ヘッダーと
// 比較できる形 (scheme と host を小文字、末尾スラッシュなし) にする。パスやクエリ、ワイルドカードは受け付けない。
func normalizeOrigin(v string) (string, error) {
	u, err := url.Parse(strings.TrimSuffix(v, "/"))
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" ||
		u.Path != "" || u.RawQuery != "" || u.Fragment != "" || u.User != nil || strings.Contains(u.Host, "*") {
		return "", fmt.Errorf("invalid origin %q (expected e.g. https://reader.example.com)", v)
	}
	host := strings.ToLower(u.Host)
	// ブラウザは既定ポートを Origin に含めない。
	if (u.Scheme == "https" && u.Port() == "443") || (u.Scheme == "http" && u.Port() == "80") {
		host = strings.ToLower(u.Hostname())
		if strings.Contains(host, ":") {
			host = "[" + host + "]"
		}
	}
	return u.Scheme + "://" + host, nil
}

func withDefault(v, def string) string {
	if v == "" {
		return def
	}
	return v
}

func splitList(v string) []string {
	var out []string
	for _, s := range strings.Split(v, ",") {
		if s = strings.TrimSpace(s); s != "" {
			out = append(out, s)
		}
	}
	return out
}

func parseDuration(v string, def time.Duration) (time.Duration, error) {
	if v == "" {
		return def, nil
	}
	d, err := time.ParseDuration(v)
	if err != nil {
		return 0, err
	}
	if d <= 0 {
		return 0, errors.New("must be positive")
	}
	return d, nil
}
