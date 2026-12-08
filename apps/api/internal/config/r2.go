package config

import (
	"errors"
	"net/url"
	"strings"
)

// R2 is explicit private bucket configuration; a zero value disables Attachments.
type R2 struct {
	AccountID, AccessKey, SecretKey, Bucket string
	Origins                                 []string
}

// LoadR2 validates private bucket settings without reading unrelated API settings.
func LoadR2(getenv func(string) string) (R2, error) {
	r := R2{
		AccountID: getenv("R2_ACCOUNT_ID"),
		AccessKey: getenv("R2_ACCESS_KEY_ID"),
		SecretKey: getenv("R2_SECRET_ACCESS_KEY"),
		Bucket:    getenv("R2_BUCKET_NAME"),
	}
	if r.AccountID == "" && r.AccessKey == "" && r.SecretKey == "" && r.Bucket == "" {
		return r, nil
	}

	if r.AccountID == "" || r.AccessKey == "" || r.SecretKey == "" || r.Bucket == "" {
		return R2{}, errors.New("all four R2 settings are required when Attachments are enabled")
	}

	for _, ch := range r.AccountID {
		if ch < 'a' || ch > 'z' {
			if ch < '0' || ch > '9' {
				return R2{}, errors.New("invalid R2_ACCOUNT_ID")
			}
		}
	}

	origins := getenv("R2_ALLOWED_ORIGINS")
	if origins == "" {
		origins = "http://localhost:3000"
	}

	for origin := range strings.SplitSeq(origins, ",") {
		origin = strings.TrimSpace(origin)
		u, err := url.Parse(origin)
		if err != nil || strings.Contains(origin, "*") || u.Host == "" || u.User != nil || u.Path != "" ||
			u.RawQuery != "" ||
			u.Fragment != "" ||
			(u.Scheme != "http" && u.Scheme != "https") {
			return R2{}, errors.New(
				"R2_ALLOWED_ORIGINS must contain explicit http(s) origins without wildcards or paths",
			)
		}

		r.Origins = append(r.Origins, origin)
	}

	return r, nil
}
