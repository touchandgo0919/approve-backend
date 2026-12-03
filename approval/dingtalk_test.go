package approval

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

func TestDingTalkStartAndState(t *testing.T) {
	s := &Server{Auth: HMACAuth{Secret: []byte("a-test-secret-that-is-longer-than-32-bytes")}, CookieSecure: true, DingTalk: &DingTalkOAuth{ClientID: "client", ClientSecret: "secret", CorpID: "corp", RedirectURI: "https://example.test/dingtalk-callback.html"}}
	routes := s.Routes()
	start := httptest.NewRecorder()
	routes.ServeHTTP(start, httptest.NewRequest(http.MethodPost, "/api/approval/dingtalk/start", strings.NewReader(`{"return_to":"//evil.example/path"}`)))
	if start.Code != 200 {
		t.Fatalf("start: %d %s", start.Code, start.Body.String())
	}
	var result struct {
		AuthorizeURL string `json:"authorize_url"`
	}
	if err := json.Unmarshal(start.Body.Bytes(), &result); err != nil {
		t.Fatal(err)
	}
	authURL, err := url.Parse(result.AuthorizeURL)
	if err != nil {
		t.Fatal(err)
	}
	if authURL.Host != "login.dingtalk.com" || authURL.Query().Get("client_id") != "client" || authURL.Query().Get("scope") != "openid corpid" || authURL.Query().Get("redirect_uri") != s.DingTalk.RedirectURI {
		t.Fatalf("bad authorize URL: %s", result.AuthorizeURL)
	}
	cookies := start.Result().Cookies()
	var stateCookie *http.Cookie
	for _, cookie := range cookies {
		if cookie.Name == dingTalkStateCookie {
			stateCookie = cookie
		}
	}
	if stateCookie == nil || !stateCookie.HttpOnly || !stateCookie.Secure || stateCookie.SameSite != http.SameSiteLaxMode {
		t.Fatalf("bad state cookie: %+v", cookies)
	}
	req := httptest.NewRequest(http.MethodPost, "/api/approval/dingtalk/callback", bytes.NewBufferString(`{"auth_code":"code","state":"wrong"}`))
	req.AddCookie(stateCookie)
	bad := httptest.NewRecorder()
	routes.ServeHTTP(bad, req)
	if bad.Code != 403 {
		t.Fatalf("wrong state accepted: %d", bad.Code)
	}
	state, err := s.readDingTalkState(req)
	if err != nil || state.ReturnTo != "/approval/list" || state.Nonce != authURL.Query().Get("state") {
		t.Fatalf("bad state: %+v %v", state, err)
	}
}

func TestDingTalkIdentityChecksCorp(t *testing.T) {
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/token":
			var in map[string]string
			if json.NewDecoder(r.Body).Decode(&in) != nil || in["clientSecret"] != "secret" || in["grantType"] != "authorization_code" {
				t.Error("bad token request")
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"accessToken":"user-token","corpId":"corp"}`))
		case "/user":
			if r.Header.Get("x-acs-dingtalk-access-token") != "user-token" {
				t.Error("missing user token")
			}
			_, _ = w.Write([]byte(`{"unionId":"union-123"}`))
		}
	}))
	defer provider.Close()
	d := &DingTalkOAuth{ClientID: "client", ClientSecret: "secret", CorpID: "corp", TokenURL: provider.URL + "/token", UserURL: provider.URL + "/user"}
	id, err := d.identity(context.Background(), "code")
	if err != nil || id != "union-123" {
		t.Fatalf("identity: %s %v", id, err)
	}
	d.CorpID = "another-corp"
	if _, err = d.identity(context.Background(), "code"); err == nil {
		t.Fatal("different organization accepted")
	}
}
