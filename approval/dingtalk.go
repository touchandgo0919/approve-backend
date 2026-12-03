package approval

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

const dingTalkStateCookie = "approval_dingtalk_state"

// DingTalkOAuth contains server-side credentials. Only the generated authorization URL reaches the browser.
type DingTalkOAuth struct {
	ClientID, ClientSecret, CorpID, RedirectURI string
	HTTPClient                                  *http.Client
	AuthorizationURL, TokenURL, UserURL         string // Override only for tests.
}

func (d *DingTalkOAuth) enabled() bool {
	return d != nil && d.ClientID != "" && d.ClientSecret != "" && d.CorpID != "" && d.RedirectURI != ""
}

func (d *DingTalkOAuth) client() *http.Client {
	if d.HTTPClient != nil {
		return d.HTTPClient
	}
	return &http.Client{Timeout: 8 * time.Second}
}

func (d *DingTalkOAuth) endpoint(custom, standard string) string {
	if custom != "" {
		return custom
	}
	return standard
}

type dingTalkState struct {
	Nonce    string `json:"nonce"`
	ReturnTo string `json:"return_to"`
	Mode     string `json:"mode"`
	UserID   int64  `json:"user_id,omitempty"`
	Expires  int64  `json:"expires"`
}

func safeReturnPath(path string) string {
	if path == "" {
		return "/approval/list"
	}
	if !strings.HasPrefix(path, "/") || strings.HasPrefix(path, "//") || strings.ContainsAny(path, "\\\r\n\x00") || len(path) > 1024 {
		return "/approval/list"
	}
	return path
}

func (s *Server) stateSecret() []byte {
	if a, ok := s.Auth.(HMACAuth); ok {
		return a.Secret
	}
	return nil
}

func (s *Server) signDingTalkState(state dingTalkState) (string, error) {
	data, err := json.Marshal(state)
	if err != nil {
		return "", err
	}
	encoded := base64.RawURLEncoding.EncodeToString(data)
	mac := hmac.New(sha256.New, s.stateSecret())
	mac.Write([]byte(encoded))
	return encoded + "." + base64.RawURLEncoding.EncodeToString(mac.Sum(nil)), nil
}

func (s *Server) readDingTalkState(r *http.Request) (dingTalkState, error) {
	cookie, err := r.Cookie(dingTalkStateCookie)
	if err != nil || len(cookie.Value) > 2048 {
		return dingTalkState{}, ErrForbidden
	}
	parts := strings.Split(cookie.Value, ".")
	if len(parts) != 2 {
		return dingTalkState{}, ErrForbidden
	}
	mac := hmac.New(sha256.New, s.stateSecret())
	mac.Write([]byte(parts[0]))
	sig, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil || !hmac.Equal(sig, mac.Sum(nil)) {
		return dingTalkState{}, ErrForbidden
	}
	data, err := base64.RawURLEncoding.DecodeString(parts[0])
	if err != nil {
		return dingTalkState{}, ErrForbidden
	}
	var state dingTalkState
	if json.Unmarshal(data, &state) != nil || state.Expires < time.Now().Unix() || state.Nonce == "" || (state.Mode != "login" && state.Mode != "bind") {
		return dingTalkState{}, ErrForbidden
	}
	return state, nil
}

func (s *Server) dingTalkCookie(value string, maxAge int) *http.Cookie {
	return &http.Cookie{Name: dingTalkStateCookie, Value: value, Path: "/api/approval/dingtalk", MaxAge: maxAge, HttpOnly: true, Secure: s.CookieSecure, SameSite: http.SameSiteLaxMode}
}

func (s *Server) dingTalkRoutes(m *http.ServeMux) {
	m.HandleFunc("GET /api/approval/dingtalk/config", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, 200, map[string]bool{"enabled": s.DingTalk.enabled()})
	})
	m.HandleFunc("POST /api/approval/dingtalk/start", func(w http.ResponseWriter, r *http.Request) {
		if !s.DingTalk.enabled() || len(s.stateSecret()) < 32 {
			fail(w, ErrNotFound)
			return
		}
		var in struct {
			ReturnTo string `json:"return_to"`
			Mode     string `json:"mode"`
		}
		if err := jsonBody(r, &in); err != nil {
			fail(w, err)
			return
		}
		if in.Mode == "" {
			in.Mode = "login"
		}
		if in.Mode != "login" && in.Mode != "bind" {
			fail(w, ErrInvalid)
			return
		}
		var bindingUser Principal
		if in.Mode == "bind" {
			var ok bool
			bindingUser, ok = s.auth(w, r)
			if !ok {
				return
			}
		} else {
			// A failed attempt to switch accounts must not leave an earlier local session active.
			http.SetCookie(w, &http.Cookie{Name: "approval_session", Path: "/", MaxAge: -1, HttpOnly: true, Secure: s.CookieSecure, SameSite: http.SameSiteLaxMode})
		}
		nonce := make([]byte, 32)
		if _, err := rand.Read(nonce); err != nil {
			fail(w, err)
			return
		}
		state := dingTalkState{Nonce: base64.RawURLEncoding.EncodeToString(nonce), ReturnTo: safeReturnPath(in.ReturnTo), Mode: in.Mode, UserID: bindingUser.ID, Expires: time.Now().Add(10 * time.Minute).Unix()}
		value, err := s.signDingTalkState(state)
		if err != nil {
			fail(w, err)
			return
		}
		authURL, err := url.Parse(s.DingTalk.endpoint(s.DingTalk.AuthorizationURL, "https://login.dingtalk.com/oauth2/auth"))
		if err != nil {
			fail(w, err)
			return
		}
		q := authURL.Query()
		q.Set("client_id", s.DingTalk.ClientID)
		q.Set("redirect_uri", s.DingTalk.RedirectURI)
		q.Set("response_type", "code")
		q.Set("prompt", "consent")
		q.Set("scope", "openid corpid")
		q.Set("state", state.Nonce)
		authURL.RawQuery = strings.ReplaceAll(q.Encode(), "+", "%20")
		http.SetCookie(w, s.dingTalkCookie(value, 600))
		writeJSON(w, 200, map[string]string{"authorize_url": authURL.String()})
	})
	m.HandleFunc("POST /api/approval/dingtalk/callback", func(w http.ResponseWriter, r *http.Request) {
		if !s.DingTalk.enabled() {
			fail(w, ErrNotFound)
			return
		}
		state, err := s.readDingTalkState(r)
		if err != nil {
			fail(w, err)
			return
		}
		var in struct {
			AuthCode string `json:"auth_code"`
			State    string `json:"state"`
			Error    string `json:"error"`
		}
		if err := jsonBody(r, &in); err != nil {
			fail(w, err)
			return
		}
		if !hmac.Equal([]byte(in.State), []byte(state.Nonce)) {
			fail(w, ErrForbidden)
			return
		}
		http.SetCookie(w, s.dingTalkCookie("", -1))
		if in.Error != "" {
			writeJSON(w, 400, map[string]string{"error": "钉钉授权未完成"})
			return
		}
		if in.AuthCode == "" || len(in.AuthCode) > 2048 {
			fail(w, ErrInvalid)
			return
		}
		unionID, err := s.DingTalk.identity(r.Context(), in.AuthCode)
		if err != nil {
			writeJSON(w, 502, map[string]string{"error": "钉钉身份验证失败，请重试"})
			return
		}
		var p Principal
		if state.Mode == "bind" {
			p, err = s.principal(r)
			if err != nil {
				fail(w, err)
				return
			}
			if p.ID != state.UserID {
				fail(w, ErrForbidden)
				return
			}
			err = s.Service.Repo.BindDingTalk(r.Context(), p.ID, unionID)
			if err != nil {
				if errors.Is(err, ErrConflict) {
					writeJSON(w, 409, map[string]string{"error": "该钉钉账号已绑定其他审批用户"})
					return
				}
				fail(w, err)
				return
			}
		} else {
			p, err = s.Service.Repo.DingTalkPrincipal(r.Context(), unionID)
			if errors.Is(err, ErrNotFound) {
				writeJSON(w, 403, map[string]string{"error": "此钉钉账号尚未绑定审批用户，请联系管理员"})
				return
			}
			if err != nil {
				fail(w, err)
				return
			}
			issuer, ok := s.Auth.(HMACAuth)
			if !ok {
				fail(w, ErrInvalid)
				return
			}
			token, err := issuer.Issue(p, time.Now().Add(8*time.Hour))
			if err != nil {
				fail(w, err)
				return
			}
			http.SetCookie(w, &http.Cookie{Name: "approval_session", Value: token, Path: "/", MaxAge: int((8 * time.Hour).Seconds()), HttpOnly: true, Secure: s.CookieSecure, SameSite: http.SameSiteLaxMode})
		}
		writeJSON(w, 200, map[string]any{"redirect": state.ReturnTo, "id": p.ID, "admin": p.Admin, "bound": state.Mode == "bind"})
	})
}

func (d *DingTalkOAuth) identity(ctx context.Context, code string) (string, error) {
	body, _ := json.Marshal(map[string]string{"clientId": d.ClientID, "clientSecret": d.ClientSecret, "code": code, "grantType": "authorization_code"})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, d.endpoint(d.TokenURL, "https://api.dingtalk.com/v1.0/oauth2/userAccessToken"), bytes.NewReader(body))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := d.client().Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return "", ErrForbidden
	}
	var token struct {
		AccessToken string `json:"accessToken"`
		CorpID      string `json:"corpId"`
	}
	if json.NewDecoder(io.LimitReader(resp.Body, 64<<10)).Decode(&token) != nil || token.AccessToken == "" || token.CorpID != d.CorpID {
		return "", ErrForbidden
	}
	req, err = http.NewRequestWithContext(ctx, http.MethodGet, d.endpoint(d.UserURL, "https://api.dingtalk.com/v1.0/contact/users/me"), nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("x-acs-dingtalk-access-token", token.AccessToken)
	resp, err = d.client().Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return "", ErrForbidden
	}
	var user struct {
		UnionID string `json:"unionId"`
	}
	if json.NewDecoder(io.LimitReader(resp.Body, 64<<10)).Decode(&user) != nil || user.UnionID == "" || len(user.UnionID) > 128 {
		return "", ErrForbidden
	}
	return user.UnionID, nil
}

func (r *Repository) DingTalkPrincipal(ctx context.Context, unionID string) (Principal, error) {
	var p Principal
	err := r.DB.QueryRowContext(ctx, `SELECT id FROM approval_users WHERE dingtalk_union_id=$1 AND is_active`, unionID).Scan(&p.ID)
	if err != nil {
		return Principal{}, dbError(err)
	}
	p.Admin = p.ID == 1
	return p, nil
}

func (r *Repository) BindDingTalk(ctx context.Context, userID int64, unionID string) error {
	result, err := r.DB.ExecContext(ctx, `UPDATE approval_users SET dingtalk_union_id=$2,updated_at=now() WHERE id=$1 AND is_active`, userID, unionID)
	if err != nil {
		return dbError(err)
	}
	count, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if count == 0 {
		return ErrNotFound
	}
	return nil
}
