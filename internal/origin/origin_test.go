package origin

import (
	"net/http/httptest"
	"testing"
)

func TestBrowserOriginPolicy(t *testing.T){
	t.Setenv("SESSION_ALLOWED_ORIGINS","https://frontend.example.invalid")
	for _,tc:=range []struct{origin,site string;want bool}{
		{"","",true},{"","cross-site",false},{"http://localhost:8080","",true},
		{"https://frontend.example.invalid","cross-site",true},{"https://evil.invalid","",false},
		{"null","",false},{"https://frontend.example.invalid/path","",false},
		{"https://frontend.example.invalid.evil.invalid","",false},
	}{
		req:=httptest.NewRequest("GET","http://localhost:8080/api/ws",nil)
		if tc.origin!=""{req.Header.Set("Origin",tc.origin)}
		if tc.site!=""{req.Header.Set("Sec-Fetch-Site",tc.site)}
		if Allowed(req)!=tc.want{t.Errorf("origin %q site %q: want %v",tc.origin,tc.site,tc.want)}
	}
	req:=httptest.NewRequest("GET","http://localhost:8080/api/ws",nil)
	req.Header.Add("Origin","http://localhost:8080")
	req.Header.Add("Origin","https://evil.invalid")
	if Allowed(req){t.Fatal("multiple origins accepted")}
}
