package approval

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// HMACAuth verifies HS256 bearer tokens issued by the host application.
type HMACAuth struct{ Secret []byte }

func (a HMACAuth) Authenticate(_ context.Context, bearer string) (Principal, error) {
	parts := strings.Split(bearer, ".")
	if len(parts) != 3 {
		return Principal{}, ErrForbidden
	}
	header, err := base64.RawURLEncoding.DecodeString(parts[0])
	if err != nil {
		return Principal{}, ErrForbidden
	}
	var h struct {
		Alg string `json:"alg"`
		Typ string `json:"typ"`
	}
	if json.Unmarshal(header, &h) != nil || h.Alg != "HS256" {
		return Principal{}, ErrForbidden
	}
	mac := hmac.New(sha256.New, a.Secret)
	mac.Write([]byte(parts[0] + "." + parts[1]))
	got, err := base64.RawURLEncoding.DecodeString(parts[2])
	if err != nil || !hmac.Equal(got, mac.Sum(nil)) {
		return Principal{}, ErrForbidden
	}
	payload, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return Principal{}, ErrForbidden
	}
	var c struct {
		Sub   string `json:"sub"`
		Exp   int64  `json:"exp"`
		Admin bool   `json:"admin"`
	}
	if json.Unmarshal(payload, &c) != nil || c.Exp <= time.Now().Unix() {
		return Principal{}, ErrForbidden
	}
	id, err := strconv.ParseInt(c.Sub, 10, 64)
	if err != nil || id <= 0 {
		return Principal{}, ErrForbidden
	}
	return Principal{ID: id, Admin: c.Admin}, nil
}

func (a HMACAuth) Issue(p Principal, expires time.Time) (string, error) {
	header := base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"HS256","typ":"JWT"}`))
	payload, err := json.Marshal(struct {
		Sub   string `json:"sub"`
		Exp   int64  `json:"exp"`
		Admin bool   `json:"admin"`
	}{Sub: strconv.FormatInt(p.ID, 10), Exp: expires.Unix(), Admin: p.Admin})
	if err != nil {
		return "", err
	}
	unsigned := header + "." + base64.RawURLEncoding.EncodeToString(payload)
	mac := hmac.New(sha256.New, a.Secret)
	mac.Write([]byte(unsigned))
	return unsigned + "." + base64.RawURLEncoding.EncodeToString(mac.Sum(nil)), nil
}

type Server struct {
	Service          *Service
	Auth             Authenticator
	DemoPasswordHash []byte
	CookieSecure     bool
	DingTalk         *DingTalkOAuth
}

func (s *Server) principal(r *http.Request) (Principal, error) {
	if s.Auth == nil {
		return Principal{}, ErrForbidden
	}
	h := r.Header.Get("Authorization")
	if strings.HasPrefix(h, "Bearer ") {
		return s.Auth.Authenticate(r.Context(), strings.TrimPrefix(h, "Bearer "))
	}
	cookie, err := r.Cookie("approval_session")
	if err != nil {
		return Principal{}, ErrForbidden
	}
	return s.Auth.Authenticate(r.Context(), cookie.Value)
}
func jsonBody(r *http.Request, v any) error {
	d := json.NewDecoder(io.LimitReader(r.Body, 1<<20))
	d.DisallowUnknownFields()
	d.UseNumber()
	if err := d.Decode(v); err != nil {
		return ErrInvalid
	}
	var extra any
	if d.Decode(&extra) != io.EOF {
		return ErrInvalid
	}
	return nil
}
func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}
func fail(w http.ResponseWriter, err error) {
	code := http.StatusInternalServerError
	message := "internal error"
	switch {
	case errors.Is(err, ErrInvalid):
		code = 400
		message = err.Error()
	case errors.Is(err, ErrForbidden):
		code = 403
		message = "forbidden"
	case errors.Is(err, ErrNotFound):
		code = 404
		message = "not found"
	case errors.Is(err, ErrExpired):
		code = 410
		message = "approval link expired"
	case errors.Is(err, ErrConflict):
		code = 409
		message = "approval already handled or state changed"
	case errors.Is(err, ErrUserBusy):
		code = 409
		message = "用户仍有待审批任务，请先处理或调整任务"
	}
	writeJSON(w, code, map[string]string{"error": message})
}
func (s *Server) auth(w http.ResponseWriter, r *http.Request) (Principal, bool) {
	p, err := s.principal(r)
	if err != nil {
		fail(w, err)
		return p, false
	}
	return p, true
}
func (s *Server) admin(w http.ResponseWriter, r *http.Request) (Principal, bool) {
	p, ok := s.auth(w, r)
	if !ok {
		return p, false
	}
	if !p.Admin {
		fail(w, ErrForbidden)
		return p, false
	}
	return p, true
}
func idParam(r *http.Request) (int64, error) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		return 0, ErrInvalid
	}
	return id, nil
}
func (s *Server) upload(w http.ResponseWriter, r *http.Request, userID int64) {
	r.Body = http.MaxBytesReader(w, r.Body, 11*1024*1024)
	if err := r.ParseMultipartForm(1 << 20); err != nil {
		fail(w, ErrInvalid)
		return
	}
	if r.MultipartForm != nil {
		defer r.MultipartForm.RemoveAll()
	}
	file, header, err := r.FormFile("file")
	if err != nil {
		fail(w, ErrInvalid)
		return
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, 10*1024*1024+1))
	if err != nil {
		fail(w, ErrInvalid)
		return
	}
	meta, err := s.Service.UploadAttachment(r.Context(), userID, header.Filename, data)
	if err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, 201, meta)
}
func (s *Server) Routes() http.Handler {
	m := http.NewServeMux()
	s.dingTalkRoutes(m)
	m.HandleFunc("GET /api/approval/health", func(w http.ResponseWriter, r *http.Request) {
		if s.Service == nil || s.Service.Repo == nil || s.Service.Repo.DB.PingContext(r.Context()) != nil {
			writeJSON(w, http.StatusServiceUnavailable, map[string]string{"status": "unavailable"})
			return
		}
		writeJSON(w, 200, map[string]string{"status": "ok"})
	})
	m.HandleFunc("GET /api/approval/session", func(w http.ResponseWriter, r *http.Request) {
		p, ok := s.auth(w, r)
		if !ok {
			return
		}
		writeJSON(w, 200, map[string]any{"id": p.ID, "admin": p.Admin})
	})
	m.HandleFunc("POST /api/approval/session", func(w http.ResponseWriter, r *http.Request) {
		if len(s.DemoPasswordHash) != sha256.Size {
			fail(w, ErrNotFound)
			return
		}
		var in struct {
			Password string `json:"password"`
		}
		if e := jsonBody(r, &in); e != nil {
			fail(w, e)
			return
		}
		if len(in.Password) < 20 || len(in.Password) > 128 {
			fail(w, ErrForbidden)
			return
		}
		digest := sha256.Sum256([]byte(in.Password))
		if subtle.ConstantTimeCompare(digest[:], s.DemoPasswordHash) != 1 {
			fail(w, ErrForbidden)
			return
		}
		issuer, ok := s.Auth.(HMACAuth)
		if !ok {
			fail(w, ErrInvalid)
			return
		}
		token, e := issuer.Issue(Principal{ID: 1, Admin: true}, time.Now().Add(8*time.Hour))
		if e != nil {
			fail(w, e)
			return
		}
		http.SetCookie(w, &http.Cookie{Name: "approval_session", Value: token, Path: "/", MaxAge: int((8 * time.Hour).Seconds()), HttpOnly: true, Secure: s.CookieSecure, SameSite: http.SameSiteLaxMode})
		writeJSON(w, 200, map[string]any{"id": 1, "admin": true})
	})
	m.HandleFunc("DELETE /api/approval/session", func(w http.ResponseWriter, r *http.Request) {
		http.SetCookie(w, &http.Cookie{Name: "approval_session", Path: "/", MaxAge: -1, HttpOnly: true, Secure: s.CookieSecure, SameSite: http.SameSiteLaxMode})
		writeJSON(w, 200, map[string]bool{"logged_out": true})
	})
	m.HandleFunc("GET /api/approval/fields", func(w http.ResponseWriter, r *http.Request) {
		p, ok := s.auth(w, r)
		if !ok {
			return
		}
		form, e := s.Service.FormForPrincipal(r.Context(), r.URL.Query().Get("biz_type"), p)
		if e != nil {
			fail(w, e)
			return
		}
		writeJSON(w, 200, form.Fields)
	})
	m.HandleFunc("GET /api/approval/forms", func(w http.ResponseWriter, r *http.Request) {
		p, ok := s.auth(w, r)
		if !ok {
			return
		}
		forms, err := s.Service.ListFormsFor(r.Context(), p)
		if err != nil {
			fail(w, err)
			return
		}
		writeJSON(w, 200, forms)
	})
	m.HandleFunc("GET /api/approval/form", func(w http.ResponseWriter, r *http.Request) {
		p, ok := s.auth(w, r)
		if !ok {
			return
		}
		form, err := s.Service.FormForPrincipal(r.Context(), r.URL.Query().Get("biz_type"), p)
		if err != nil {
			fail(w, err)
			return
		}
		writeJSON(w, 200, form)
	})
	m.HandleFunc("POST /api/approval/preview", func(w http.ResponseWriter, r *http.Request) {
		p, ok := s.auth(w, r)
		if !ok {
			return
		}
		var in struct {
			TemplateID int64          `json:"template_id"`
			BizType    string         `json:"biz_type"`
			FormData   map[string]any `json:"form_data"`
		}
		if e := jsonBody(r, &in); e != nil {
			fail(w, e)
			return
		}
		nodes, e := s.Service.PreviewWithTemplateFor(r.Context(), p, in.BizType, in.TemplateID, in.FormData)
		if e != nil {
			fail(w, e)
			return
		}
		writeJSON(w, 200, map[string]any{"snapshot_nodes": nodes})
	})
	m.HandleFunc("GET /api/approval/templates", func(w http.ResponseWriter, r *http.Request) {
		if _, ok := s.admin(w, r); !ok {
			return
		}
		ts, e := s.Service.Repo.ListTemplates(r.Context())
		if e != nil {
			fail(w, e)
			return
		}
		writeJSON(w, 200, ts)
	})
	save := func(w http.ResponseWriter, r *http.Request) {
		if _, ok := s.admin(w, r); !ok {
			return
		}
		var in struct {
			Name       string               `json:"name"`
			BizType    string               `json:"biz_type"`
			Category   string               `json:"category"`
			Priority   int                  `json:"priority"`
			Nodes      []Node               `json:"nodes"`
			FormSchema []Field              `json:"form_schema"`
			Permission InitiationPermission `json:"permission_config"`
			IsActive   *bool                `json:"is_active"`
		}
		if e := jsonBody(r, &in); e != nil {
			fail(w, e)
			return
		}
		active := true
		if in.IsActive != nil {
			active = *in.IsActive
		}
		t := Template{Name: in.Name, BizType: in.BizType, Category: in.Category, Priority: in.Priority, Nodes: in.Nodes, FormSchema: in.FormSchema, Permission: in.Permission, IsActive: active}
		if r.Method == http.MethodPut {
			var e error
			t.ID, e = idParam(r)
			if e != nil {
				fail(w, e)
				return
			}
		}
		out, e := s.Service.SaveTemplate(r.Context(), t)
		if e != nil {
			fail(w, e)
			return
		}
		writeJSON(w, 200, out)
	}
	m.HandleFunc("POST /api/approval/templates", save)
	m.HandleFunc("PUT /api/approval/templates/{id}", save)
	m.HandleFunc("DELETE /api/approval/templates/{id}", func(w http.ResponseWriter, r *http.Request) {
		if _, ok := s.admin(w, r); !ok {
			return
		}
		id, e := idParam(r)
		if e != nil {
			fail(w, e)
			return
		}
		if e = s.Service.Repo.DeactivateTemplate(r.Context(), id); e != nil {
			fail(w, e)
			return
		}
		writeJSON(w, 200, map[string]bool{"deactivated": true})
	})
	m.HandleFunc("POST /api/approval/start", func(w http.ResponseWriter, r *http.Request) {
		p, ok := s.auth(w, r)
		if !ok {
			return
		}
		var in StartInput
		if e := jsonBody(r, &in); e != nil {
			fail(w, e)
			return
		}
		x, e := s.Service.StartAs(r.Context(), p, in)
		if e != nil {
			fail(w, e)
			return
		}
		writeJSON(w, 201, x)
	})
	m.HandleFunc("POST /api/approval/attachments", func(w http.ResponseWriter, r *http.Request) {
		p, ok := s.auth(w, r)
		if !ok {
			return
		}
		s.upload(w, r, p.ID)
	})
	m.HandleFunc("POST /api/approval/quick/{token}/attachments", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Referrer-Policy", "no-referrer")
		detail, task, err := s.Service.Quick(r.Context(), r.PathValue("token"))
		if err != nil {
			fail(w, err)
			return
		}
		allowed := false
		for _, field := range detail.Instance.SnapshotNodes[task.StepOrder-1].FormSchema {
			if field.Type == "attachment" {
				allowed = true
				break
			}
		}
		if !allowed {
			fail(w, ErrForbidden)
			return
		}
		s.upload(w, r, task.ApproverID)
	})
	m.HandleFunc("DELETE /api/approval/attachments/{id}", func(w http.ResponseWriter, r *http.Request) {
		p, ok := s.auth(w, r)
		if !ok {
			return
		}
		if err := s.Service.Repo.DeleteUnboundAttachment(r.Context(), r.PathValue("id"), p.ID); err != nil {
			fail(w, err)
			return
		}
		writeJSON(w, 200, map[string]bool{"deleted": true})
	})
	m.HandleFunc("GET /api/approval/attachments/{id}", func(w http.ResponseWriter, r *http.Request) {
		var principal *Principal
		quickToken := r.Header.Get("X-Approval-Token")
		if quickToken == "" {
			p, ok := s.auth(w, r)
			if !ok {
				return
			}
			principal = &p
		}
		a, err := s.Service.Attachment(r.Context(), r.PathValue("id"), quickToken, principal)
		if err != nil {
			fail(w, err)
			return
		}
		w.Header().Set("Content-Type", "application/octet-stream")
		w.Header().Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": a.Filename}))
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Referrer-Policy", "no-referrer")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		http.ServeContent(w, r, a.Filename, time.Time{}, bytes.NewReader(a.Data))
	})
	act := func(action string) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			var in ActionInput
			if e := jsonBody(r, &in); e != nil {
				fail(w, e)
				return
			}
			var p *Principal
			if in.ActionToken == "" {
				v, ok := s.auth(w, r)
				if !ok {
					return
				}
				p = &v
			}
			d, e := s.Service.Act(r.Context(), p, in, action)
			if e != nil {
				fail(w, e)
				return
			}
			writeJSON(w, 200, d)
		}
	}
	m.HandleFunc("POST /api/approval/approve", act("APPROVED"))
	m.HandleFunc("POST /api/approval/reject", act("REJECTED"))
	m.HandleFunc("POST /api/approval/cancel", func(w http.ResponseWriter, r *http.Request) {
		p, ok := s.auth(w, r)
		if !ok {
			return
		}
		var in struct {
			InstanceID int64 `json:"instance_id"`
		}
		if e := jsonBody(r, &in); e != nil {
			fail(w, e)
			return
		}
		d, e := s.Service.Cancel(r.Context(), p, in.InstanceID)
		if e != nil {
			fail(w, e)
			return
		}
		writeJSON(w, 200, d)
	})
	m.HandleFunc("POST /api/approval/tasks/{id}/refresh-token", func(w http.ResponseWriter, r *http.Request) {
		p, ok := s.auth(w, r)
		if !ok {
			return
		}
		id, e := idParam(r)
		if e != nil {
			fail(w, e)
			return
		}
		link, e := s.Service.Refresh(r.Context(), p, id)
		if e != nil {
			fail(w, e)
			return
		}
		writeJSON(w, 200, map[string]string{"url": link})
	})
	m.HandleFunc("GET /api/approval/instances/{id}", func(w http.ResponseWriter, r *http.Request) {
		p, ok := s.auth(w, r)
		if !ok {
			return
		}
		id, e := idParam(r)
		if e != nil {
			fail(w, e)
			return
		}
		d, e := s.Service.Detail(r.Context(), p, id)
		if e != nil {
			fail(w, e)
			return
		}
		writeJSON(w, 200, d)
	})
	m.HandleFunc("GET /api/approval/my-tasks", func(w http.ResponseWriter, r *http.Request) {
		p, ok := s.auth(w, r)
		if !ok {
			return
		}
		ts, e := s.Service.Repo.ListMyTasks(r.Context(), p.ID)
		if e != nil {
			fail(w, e)
			return
		}
		writeJSON(w, 200, ts)
	})
	m.HandleFunc("GET /api/approval/instances", func(w http.ResponseWriter, r *http.Request) {
		p, ok := s.auth(w, r)
		if !ok {
			return
		}
		page, _ := strconv.Atoi(r.URL.Query().Get("page"))
		size, _ := strconv.Atoi(r.URL.Query().Get("page_size"))
		result, err := s.Service.Repo.ListInstances(r.Context(), InstanceFilter{Category: r.URL.Query().Get("category"), Status: r.URL.Query().Get("status"), Query: r.URL.Query().Get("q"), Scope: r.URL.Query().Get("scope"), Page: page, PageSize: size, Principal: p})
		if err != nil {
			fail(w, err)
			return
		}
		writeJSON(w, 200, result)
	})
	m.HandleFunc("GET /api/approval/users", func(w http.ResponseWriter, r *http.Request) {
		if _, ok := s.admin(w, r); !ok {
			return
		}
		users, err := s.Service.Repo.ListUsers(r.Context())
		if err != nil {
			fail(w, err)
			return
		}
		writeJSON(w, 200, users)
	})
	saveUser := func(w http.ResponseWriter, r *http.Request) {
		if _, ok := s.admin(w, r); !ok {
			return
		}
		var u User
		if err := jsonBody(r, &u); err != nil {
			fail(w, err)
			return
		}
		if r.Method == http.MethodPut {
			id, err := idParam(r)
			if err != nil {
				fail(w, err)
				return
			}
			u.ID = id
		} else if u.ID != 0 {
			fail(w, ErrInvalid)
			return
		}
		out, err := s.Service.Repo.SaveUser(r.Context(), u)
		if err != nil {
			fail(w, err)
			return
		}
		writeJSON(w, 200, out)
	}
	m.HandleFunc("POST /api/approval/users", saveUser)
	m.HandleFunc("PUT /api/approval/users/{id}", saveUser)
	m.HandleFunc("GET /api/approval/roles", func(w http.ResponseWriter, r *http.Request) {
		if _, ok := s.admin(w, r); !ok {
			return
		}
		roles, err := s.Service.Repo.ListRoles(r.Context())
		if err != nil {
			fail(w, err)
			return
		}
		writeJSON(w, 200, roles)
	})
	saveRole := func(w http.ResponseWriter, r *http.Request) {
		if _, ok := s.admin(w, r); !ok {
			return
		}
		var role Role
		if err := jsonBody(r, &role); err != nil {
			fail(w, err)
			return
		}
		if r.Method == http.MethodPut {
			id, err := idParam(r)
			if err != nil {
				fail(w, err)
				return
			}
			role.ID = id
		} else if role.ID != 0 {
			fail(w, ErrInvalid)
			return
		}
		out, err := s.Service.Repo.SaveRole(r.Context(), role)
		if err != nil {
			fail(w, err)
			return
		}
		writeJSON(w, 200, out)
	}
	m.HandleFunc("POST /api/approval/roles", saveRole)
	m.HandleFunc("PUT /api/approval/roles/{id}", saveRole)
	m.HandleFunc("GET /api/approval/quick/{token}", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Referrer-Policy", "no-referrer")
		d, t, e := s.Service.Quick(r.Context(), r.PathValue("token"))
		if e != nil {
			fail(w, e)
			return
		}
		fields := d.Instance.SnapshotFormSchema
		if len(fields) == 0 {
			fields, _ = s.Service.FieldsFor(r.Context(), d.Instance.BizType)
		}
		writeJSON(w, 200, map[string]any{"detail": d, "task": t, "fields": fields})
	})
	return m
}
