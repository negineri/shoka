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
	check := func(name string, err error) {
		if err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", name, err))
		}
	}
	var err error

	c.BaseURL, err = parseBaseURL(getenv("BASE_URL"))
	check("BASE_URL", err)
	c.SecretKey, err = parseSecretKey(getenv("SECRET_KEY"))
	check("SECRET_KEY", err)
	if c.OIDCIssuer == "" || c.OIDCClientID == "" {
		errs = append(errs, errors.New("OIDC_ISSUER and OIDC_CLIENT_ID are required"))
	}
	if len(c.AllowedEmails) == 0 && len(c.AllowedGroups) == 0 {
		errs = append(errs, errors.New("at least one of ALLOWED_EMAILS or ALLOWED_GROUPS is required"))
	}
	c.ScanInterval, err = parseDuration(getenv("SCAN_INTERVAL"), time.Hour)
	check("SCAN_INTERVAL", err)
	c.SessionTTL, err = parseDuration(getenv("SESSION_TTL"), 7*24*time.Hour)
	check("SESSION_TTL", err)
	c.ScanWorkers, err = parseInt(getenv("SCAN_WORKERS"), 4, 1)
	check("SCAN_WORKERS", err)
	c.PageCacheMaxMB, err = parseInt(getenv("PAGE_CACHE_MAX_MB"), 1024, 0)
	check("PAGE_CACHE_MAX_MB", err)
	c.PagePrefetch, err = parseInt(getenv("PAGE_PREFETCH"), 10, 0)
	check("PAGE_PREFETCH", err)
	c.PagePrefetchParallel, err = parseInt(getenv("PAGE_PREFETCH_PARALLEL"), 0, 0)
	check("PAGE_PREFETCH_PARALLEL", err)
	c.TrustProxyHeaders, err = parseBool(getenv("TRUST_PROXY_HEADERS"))
	check("TRUST_PROXY_HEADERS", err)
	for _, v := range splitList(getenv("CORS_ALLOWED_ORIGINS")) {
		origin, err := normalizeOrigin(v)
		check("CORS_ALLOWED_ORIGINS", err)
		c.CORSAllowedOrigins = append(c.CORSAllowedOrigins, origin)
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

// parseBaseURL は外部から見た URL を検証し、末尾のスラッシュを除いて返す。
func parseBaseURL(v string) (*url.URL, error) {
	if v == "" {
		return nil, errors.New("required")
	}
	u, err := url.Parse(strings.TrimRight(v, "/"))
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return nil, fmt.Errorf("invalid URL: %q", v)
	}
	return u, nil
}

func parseSecretKey(v string) ([]byte, error) {
	if v == "" {
		return nil, errors.New("required (32 bytes, base64)")
	}
	b, err := base64.StdEncoding.DecodeString(v)
	if err != nil || len(b) != 32 {
		return nil, errors.New("must be 32 bytes encoded in base64 (e.g. `openssl rand -base64 32`)")
	}
	return b, nil
}

// parseInt は minimum 以上の整数を読む。空なら def。
func parseInt(v string, def, minimum int) (int, error) {
	if v == "" {
		return def, nil
	}
	n, err := strconv.Atoi(v)
	if err != nil || n < minimum {
		return 0, fmt.Errorf("must be an integer of %d or more: %q", minimum, v)
	}
	return n, nil
}

// parseBool は真偽値を読む。空なら false。
func parseBool(v string) (bool, error) {
	if v == "" {
		return false, nil
	}
	b, err := strconv.ParseBool(v)
	if err != nil {
		return false, fmt.Errorf("must be a boolean: %q", v)
	}
	return b, nil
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
