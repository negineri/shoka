package config

import (
	"strings"
	"testing"
	"time"
)

func env(m map[string]string) func(string) string {
	return func(k string) string { return m[k] }
}

func validEnv() map[string]string {
	return map[string]string{
		"BASE_URL":       "https://opds.example.com/",
		"SECRET_KEY":     "MDEyMzQ1Njc4OWFiY2RlZjAxMjM0NTY3ODlhYmNkZWY=",
		"OIDC_ISSUER":    "https://idp.example.com",
		"OIDC_CLIENT_ID": "opds",
		"ALLOWED_EMAILS": "a@example.com, b@example.com",
	}
}

func TestLoadValid(t *testing.T) {
	c, err := load(env(validEnv()))
	if err != nil {
		t.Fatal(err)
	}
	if got := c.URL("/opds"); got != "https://opds.example.com/opds" {
		t.Errorf("URL = %q", got)
	}
	if len(c.AllowedEmails) != 2 || c.AllowedEmails[1] != "b@example.com" {
		t.Errorf("AllowedEmails = %v", c.AllowedEmails)
	}
	if c.ScanInterval != time.Hour || c.ScanWorkers != 4 || !c.SecureCookies() || c.PageCacheMaxMB != 1024 || c.PagePrefetch != 10 || c.PagePrefetchParallel != 0 {
		t.Errorf("defaults not applied: %+v", c)
	}
}

func TestLoadErrors(t *testing.T) {
	m := validEnv()
	m["SECRET_KEY"] = "short"
	delete(m, "ALLOWED_EMAILS")
	m["PAGE_CACHE_MAX_MB"] = "-1"
	m["PAGE_PREFETCH"] = "many"
	m["PAGE_PREFETCH_PARALLEL"] = "-2"
	_, err := load(env(m))
	if err == nil {
		t.Fatal("expected error")
	}
	for _, want := range []string{"SECRET_KEY", "ALLOWED_EMAILS", "PAGE_CACHE_MAX_MB", "PAGE_PREFETCH", "PAGE_PREFETCH_PARALLEL"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q does not mention %s", err, want)
		}
	}
}

func TestLoadCORSOrigins(t *testing.T) {
	m := validEnv()
	c, err := load(env(m))
	if err != nil {
		t.Fatal(err)
	}
	if len(c.CORSAllowedOrigins) != 0 {
		t.Errorf("CORS should be disabled by default: %v", c.CORSAllowedOrigins)
	}

	m["CORS_ALLOWED_ORIGINS"] = "https://Reader.Example.com/, http://localhost:5173, https://a.example.com:443, http://[::1]:80"
	c, err = load(env(m))
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"https://reader.example.com", "http://localhost:5173", "https://a.example.com", "http://[::1]"}
	if strings.Join(c.CORSAllowedOrigins, " ") != strings.Join(want, " ") {
		t.Errorf("CORSAllowedOrigins = %v, want %v", c.CORSAllowedOrigins, want)
	}

	for _, bad := range []string{"*", "reader.example.com", "https://reader.example.com/app", "ftp://x", "https://*.example.com", "https://u:p@x.example.com"} {
		m["CORS_ALLOWED_ORIGINS"] = bad
		if _, err := load(env(m)); err == nil || !strings.Contains(err.Error(), "CORS_ALLOWED_ORIGINS") {
			t.Errorf("%q: expected CORS_ALLOWED_ORIGINS error, got %v", bad, err)
		}
	}
}
