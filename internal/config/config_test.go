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
