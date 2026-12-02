package approval

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestDemoSession(t *testing.T) {
	password := "a-long-random-demo-password-for-test"
	hash := sha256.Sum256([]byte(password))
	server := &Server{Auth: HMACAuth{Secret: []byte("a-test-secret-that-is-longer-than-32-bytes")}, DemoPasswordHash: hash[:], CookieSecure: true}
	routes := server.Routes()
	payload, _ := json.Marshal(map[string]string{"password": password})
	login := httptest.NewRecorder()
	routes.ServeHTTP(login, httptest.NewRequest(http.MethodPost, "/api/approval/session", bytes.NewReader(payload)))
	if login.Code != 200 {
		t.Fatalf("login: %d %s", login.Code, login.Body.String())
	}
	cookies := login.Result().Cookies()
	if len(cookies) != 1 || !cookies[0].HttpOnly || !cookies[0].Secure {
		t.Fatalf("insecure cookie: %+v", cookies)
	}
	request := httptest.NewRequest(http.MethodGet, "/api/approval/session", nil)
	request.AddCookie(cookies[0])
	current := httptest.NewRecorder()
	routes.ServeHTTP(current, request)
	if current.Code != 200 || !bytes.Contains(current.Body.Bytes(), []byte(`"admin":true`)) {
		t.Fatalf("current session: %d %s", current.Code, current.Body.String())
	}
	bad := httptest.NewRecorder()
	routes.ServeHTTP(bad, httptest.NewRequest(http.MethodPost, "/api/approval/session", bytes.NewBufferString(`{"password":"wrong-password-1234567890"}`)))
	if bad.Code != 403 {
		t.Fatalf("wrong password accepted: %d", bad.Code)
	}
	logout := httptest.NewRecorder()
	routes.ServeHTTP(logout, httptest.NewRequest(http.MethodDelete, "/api/approval/session", nil))
	if logout.Code != 200 || logout.Result().Cookies()[0].MaxAge != -1 {
		t.Fatalf("logout failed: %d", logout.Code)
	}
}
