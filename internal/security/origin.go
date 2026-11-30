// Package security centralizes browser-origin policy for HTTP and WebSocket.
package security

import (
	"errors"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
)

type OriginPolicy struct {
	allowed map[string]struct{}
	production bool
}

func Production() bool {
	mode := strings.TrimSpace(os.Getenv("APP_ENV"))
	return mode == "production" || (mode == "" && os.Getenv("GIN_MODE") == "release")
}

// Only exact serialized HTTP(S) origins are supported, not URLs, patterns or
// forwarded host headers. Reject ambiguous or malformed configuration.
func validOrigin(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil || u == nil || u.Hostname() == "" || u.User != nil ||
		u.Opaque != "" || u.Path != "" || u.RawPath != "" || u.RawQuery != "" ||
		u.ForceQuery || u.Fragment != "" || strings.ContainsAny(raw, "*?#% \\ \t\r\n") ||
		(u.Scheme != "http" && u.Scheme != "https") || u.String() != raw {
		return false
	}
	if strings.HasSuffix(u.Host, ":") { return false }
	if p := u.Port(); p != "" {
		n, err := strconv.Atoi(p)
		if err != nil || n < 1 || n > 65535 { return false }
	}
	return true
}

func ParseOrigins(raw string, production bool) (OriginPolicy, error) {
	p := OriginPolicy{allowed: make(map[string]struct{}), production:production}
	if strings.TrimSpace(raw) != "" {
		for _, item := range strings.Split(raw,",") {
			item = strings.TrimSpace(item)
			if !validOrigin(item) || (production && !strings.HasPrefix(item,"https://")) {
				return OriginPolicy{}, errors.New("SESSION_ALLOWED_ORIGINS must contain exact HTTP(S) origins; production requires HTTPS")
			}
			p.allowed[item] = struct{}{}
		}
	}
	if production && len(p.allowed)==0 {
		return OriginPolicy{}, errors.New("SESSION_ALLOWED_ORIGINS requires at least one HTTPS origin in production")
	}
	return p,nil
}
func OriginsFromEnv() (OriginPolicy,error) {
	return ParseOrigins(os.Getenv("SESSION_ALLOWED_ORIGINS"),Production())
}
func (p OriginPolicy) Explicit(origin string) bool {
	_,ok := p.allowed[origin]
	return ok
}

// A missing Origin is valid for native clients; it is not proof of identity.
// Production browser origins must be explicit, even when behind a reverse proxy.
func (p OriginPolicy) Allows(r *http.Request) bool {
	values := r.Header.Values("Origin")
	if len(values)==0 { return true }
	if len(values)!=1 || !validOrigin(values[0]) { return false }
	origin:=values[0]
	if p.Explicit(origin) { return true }
	if p.production { return false }
	scheme:="http"
	if r.TLS!=nil { scheme="https" }
	return origin==scheme+"://"+r.Host
}

// Cookie endpoints reject origin-less cross-site browser requests as well.
func (p OriginPolicy) AllowsSession(r *http.Request) bool {
	return p.Allows(r) && !(len(r.Header.Values("Origin"))==0 && r.Header.Get("Sec-Fetch-Site")=="cross-site")
}
