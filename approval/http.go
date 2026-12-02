package approval

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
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

type Server struct {
	Service *Service
	Auth    Authenticator
}

func (s *Server) principal(r *http.Request) (Principal, error) {
	if s.Auth == nil {
		return Principal{}, ErrForbidden
	}
	h := r.Header.Get("Authorization")
	if !strings.HasPrefix(h, "Bearer ") {
		return Principal{}, ErrForbidden
	}
	return s.Auth.Authenticate(r.Context(), strings.TrimPrefix(h, "Bearer "))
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
func (s *Server) Routes() http.Handler {
	m := http.NewServeMux()
	m.HandleFunc("GET /api/approval/fields", func(w http.ResponseWriter, r *http.Request) {
		if _, ok := s.auth(w, r); !ok {
			return
		}
		f, e := s.Service.FieldsFor(r.Context(), r.URL.Query().Get("biz_type"))
		if e != nil {
			fail(w, e)
			return
		}
		writeJSON(w, 200, f)
	})
	m.HandleFunc("POST /api/approval/preview", func(w http.ResponseWriter, r *http.Request) {
		if _, ok := s.auth(w, r); !ok {
			return
		}
		var in struct {
			BizType  string         `json:"biz_type"`
			FormData map[string]any `json:"form_data"`
		}
		if e := jsonBody(r, &in); e != nil {
			fail(w, e)
			return
		}
		nodes, e := s.Service.Preview(r.Context(), in.BizType, in.FormData)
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
			Name     string `json:"name"`
			BizType  string `json:"biz_type"`
			Priority int    `json:"priority"`
			Nodes    []Node `json:"nodes"`
			IsActive *bool  `json:"is_active"`
		}
		if e := jsonBody(r, &in); e != nil {
			fail(w, e)
			return
		}
		active := true
		if in.IsActive != nil {
			active = *in.IsActive
		}
		t := Template{Name: in.Name, BizType: in.BizType, Priority: in.Priority, Nodes: in.Nodes, IsActive: active}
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
		x, e := s.Service.Start(r.Context(), p.ID, in)
		if e != nil {
			fail(w, e)
			return
		}
		writeJSON(w, 201, x)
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
	m.HandleFunc("GET /api/approval/quick/{token}", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Referrer-Policy", "no-referrer")
		d, t, e := s.Service.Quick(r.Context(), r.PathValue("token"))
		if e != nil {
			fail(w, e)
			return
		}
		fields, _ := s.Service.FieldsFor(r.Context(), d.Instance.BizType)
		writeJSON(w, 200, map[string]any{"detail": d, "task": t, "fields": fields})
	})
	return m
}
