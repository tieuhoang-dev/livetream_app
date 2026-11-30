package security

import (
	"net/http/httptest"
	"testing"
)

func TestOriginConfiguration(t *testing.T) {
	for _, tc := range []struct {
		raw string
		prod, valid bool
	}{
		{"",false,true}, {"",true,false},
		{"http://localhost:5173, https://frontend.example.invalid",false,true},
		{"https://frontend.example.invalid",true,true},
		{"https://[::1]:8443",true,true},
		{"http://frontend.example.invalid",true,false},
		{"*",false,false}, {"https://*.example.invalid",false,false},
		{"https://a.example.invalid/",false,false},
		{"https://a.example.invalid/path",false,false},
		{"https://user@a.example.invalid",false,false},
		{"https://a.example.invalid?x=y",false,false},
		{"https://a.example.invalid#",false,false},
		{"https://a.example.invalid:65536",false,false},
		{"https://a.example.invalid,",false,false},
		{"null",false,false},
	} {
		if _,err:=ParseOrigins(tc.raw,tc.prod);(err==nil)!=tc.valid {
			t.Errorf("origin config %q prod=%v: %v",tc.raw,tc.prod,err)
		}
	}
}

func TestOriginRequests(t *testing.T) {
	for _,prod:=range []bool{false,true}{
		p,err:=ParseOrigins("https://frontend.example.invalid",prod)
		if err!=nil{t.Fatal(err)}
		for _,tc:=range []struct{
			name string
			origins []string
			allow,session bool
			fetch string
		}{
			{"native",nil,true,true,""},
			{"originless cross-site",nil,true,false,"cross-site"},
			{"allowed",[]string{"https://frontend.example.invalid"},true,true,""},
			{"same origin",[]string{"http://api.example.invalid"},!prod,!prod,""},
			{"scheme mismatch",[]string{"https://api.example.invalid"},false,false,""},
			{"wrong host",[]string{"https://frontend.example.invalid.evil.invalid"},false,false,""},
			{"opaque",[]string{"null"},false,false,""},
			{"empty",[]string{""},false,false,""},
			{"duplicate",[]string{"https://frontend.example.invalid","https://frontend.example.invalid"},false,false,""},
			{"comma",[]string{"https://frontend.example.invalid, https://evil.invalid"},false,false,""},
		}{
			t.Run(tc.name,func(t *testing.T){
				req:=httptest.NewRequest("GET","http://api.example.invalid/api/ws",nil)
				req.Header.Set("X-Forwarded-Host","frontend.example.invalid")
				req.Header.Set("X-Forwarded-Proto","https")
				for _,origin:=range tc.origins{req.Header.Add("Origin",origin)}
				req.Header.Set("Sec-Fetch-Site",tc.fetch)
				if p.Allows(req)!=tc.allow||p.AllowsSession(req)!=tc.session{
					t.Errorf("origin policy mismatch prod=%v",prod)
				}
			})
		}
	}
}
