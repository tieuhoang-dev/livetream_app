// Package origin defines the browser-origin policy for cookies and WebSockets.
package origin

import (
	"net/http"
	"net/url"
	"os"
	"strings"
)

func valid(raw string) (*url.URL,bool) {
	u,err:=url.Parse(raw)
	return u,err==nil&&u!=nil&&u.Hostname()!=""&&(u.Scheme=="http"||u.Scheme=="https")&&u.User==nil&&u.Path==""&&u.RawQuery==""&&!u.ForceQuery&&u.Fragment==""&&!strings.Contains(u.Host,"*")
}

func Listed(raw string)bool{
	if _,ok:=valid(raw);!ok{return false}
	for _,v:=range strings.Split(os.Getenv("SESSION_ALLOWED_ORIGINS"),","){if raw==strings.TrimSpace(v){return true}}
	return false
}

func Allowed(r *http.Request)bool{
	values:=r.Header.Values("Origin")
	if len(values)==0{return r.Header.Get("Sec-Fetch-Site")!="cross-site"}
	if len(values)!=1{return false}
	u,ok:=valid(values[0]);if !ok{return false}
	// TLS may terminate at a reverse proxy. HTTPS same-host is acceptable;
	// HTTP origins must be explicitly listed except for local same-host HTTP.
	if strings.EqualFold(u.Host,r.Host) && (u.Scheme=="https"||(r.TLS==nil&&(u.Hostname()=="localhost"||u.Hostname()=="127.0.0.1"||u.Hostname()=="::1"))){return true}
	return Listed(values[0])
}
