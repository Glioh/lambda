package config

import (
	"fmt"
	"net/url"
	"regexp"
)

var (
	e2bIdentifier = regexp.MustCompile(`^[A-Za-z0-9_-]{1,128}$`)
	e2bEnvLabel   = regexp.MustCompile(`^[a-z0-9_-]{1,32}$`)
)

// E2B configures the sandbox boundary. It is disabled unless both APIKey and TemplateID are
// set, and enabling it exposes no model-facing tool: the boundary is service-level only.
type E2B struct {
	// APIKey is a trusted secret. It must never be logged, returned or stored.
	APIKey string
	// TemplateID pins the sandbox template by ID (never an alias that can move).
	TemplateID string
	// Env is the deployment label tagged on every sandbox (lambda_env).
	Env string
	// APIBaseURL overrides https://api.e2b.app (tests and proxies only).
	APIBaseURL string
}

// Enabled reports whether the sandbox boundary is configured.
func (e E2B) Enabled() bool { return e.APIKey != "" && e.TemplateID != "" }

// GoString and String keep the key out of accidental %v / %#v output of a Config.
func (e E2B) String() string { return fmt.Sprintf("E2B{enabled:%t}", e.Enabled()) }

// GoString mirrors String for %#v.
func (e E2B) GoString() string { return e.String() }

// LoadE2B reads E2B_API_KEY, E2B_TEMPLATE_ID, E2B_ENV (default "development") and the optional
// E2B_API_URL.
func LoadE2B(getenv func(string) string) (E2B, error) {
	e := E2B{
		APIKey: getenv("E2B_API_KEY"), TemplateID: getenv("E2B_TEMPLATE_ID"), Env: getenv("E2B_ENV"),
		APIBaseURL: getenv("E2B_API_URL"),
	}

	if e.Env == "" {
		e.Env = "development"
	}

	if !e2bEnvLabel.MatchString(e.Env) {
		return E2B{}, fmt.Errorf("invalid E2B_ENV: use 1-32 of a-z, 0-9, _ or -")
	}

	if !e.Enabled() {
		return E2B{Env: e.Env}, nil
	}

	if !e2bIdentifier.MatchString(e.TemplateID) {
		return E2B{}, fmt.Errorf("invalid E2B_TEMPLATE_ID: use a template ID, not an alias with other characters")
	}

	if e.APIBaseURL != "" {
		u, err := url.Parse(e.APIBaseURL)
		if err != nil || u.Host == "" || (u.Scheme != "https" && u.Scheme != "http") || u.User != nil {
			return E2B{}, fmt.Errorf("invalid E2B_API_URL")
		}
	}

	return e, nil
}
