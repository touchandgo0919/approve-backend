package main

import (
	"context"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"log"
	"net/http"
	"os"
	"time"

	_ "github.com/lib/pq"
	"github.com/touchandgo0919/approve-backend/approval"
)

type staticRoles map[string][]approval.Approver

func (r staticRoles) ResolveRole(_ context.Context, name string) ([]approval.Approver, error) {
	v, ok := r[name]
	if !ok {
		return nil, approval.ErrInvalid
	}
	return v, nil
}

func main() {
	dsn := os.Getenv("DATABASE_URL")
	secret := os.Getenv("APP_AUTH_SECRET")
	if dsn == "" || len(secret) < 32 {
		log.Fatal("DATABASE_URL and APP_AUTH_SECRET (at least 32 bytes) are required")
	}
	db, err := sql.Open("postgres", dsn)
	if err != nil {
		log.Fatal(err)
	}
	defer db.Close()
	db.SetMaxOpenConns(10)
	db.SetConnMaxLifetime(time.Hour)
	if err = db.Ping(); err != nil {
		log.Fatal(err)
	}
	roles := staticRoles{}
	if raw := os.Getenv("APP_ROLES_JSON"); raw != "" {
		if err = json.Unmarshal([]byte(raw), &roles); err != nil {
			log.Fatal(err)
		}
	}
	fields := approval.StaticFields{
		"EXPENSE":  {{Name: "amount", Label: "金额", Type: "number"}, {Name: "category", Label: "类别", Type: "string"}, {Name: "description", Label: "说明", Type: "string"}},
		"CONTRACT": {{Name: "amount", Label: "合同金额", Type: "number"}, {Name: "category", Label: "合同类别", Type: "string"}, {Name: "counterparty", Label: "相对方", Type: "string"}},
	}
	if raw := os.Getenv("APP_FIELDS_JSON"); raw != "" {
		if err = json.Unmarshal([]byte(raw), &fields); err != nil {
			log.Fatal(err)
		}
	}
	repo := &approval.Repository{DB: db}
	svc := &approval.Service{Repo: repo, Fields: fields, Roles: approval.DBRoleResolver{Repo: repo, Fallback: roles}, PublicBaseURL: os.Getenv("PUBLIC_BASE_URL")}
	go func() {
		purge := func() {
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			if count, err := svc.Repo.PurgeExpiredAttachments(ctx); err != nil {
				log.Printf("attachment cleanup failed: %v", err)
			} else if count > 0 {
				log.Printf("removed %d expired unbound attachments", count)
			}
		}
		purge()
		ticker := time.NewTicker(6 * time.Hour)
		defer ticker.Stop()
		for range ticker.C {
			purge()
		}
	}()
	server := &approval.Server{Service: svc, Auth: approval.HMACAuth{Secret: []byte(secret)}}
	if raw := os.Getenv("APP_DEMO_PASSWORD_SHA256"); raw != "" {
		server.DemoPasswordHash, err = hex.DecodeString(raw)
		if err != nil || len(server.DemoPasswordHash) != 32 {
			log.Fatal("APP_DEMO_PASSWORD_SHA256 must be 64 hex characters")
		}
	}
	server.CookieSecure = os.Getenv("APP_COOKIE_SECURE") != "false"
	dingTalk := &approval.DingTalkOAuth{ClientID: os.Getenv("APP_DINGTALK_CLIENT_ID"), ClientSecret: os.Getenv("APP_DINGTALK_CLIENT_SECRET"), CorpID: os.Getenv("APP_DINGTALK_CORP_ID"), RedirectURI: os.Getenv("APP_DINGTALK_REDIRECT_URI")}
	if dingTalk.ClientID != "" || dingTalk.ClientSecret != "" || dingTalk.CorpID != "" || dingTalk.RedirectURI != "" {
		if dingTalk.ClientID == "" || dingTalk.ClientSecret == "" || dingTalk.CorpID == "" || dingTalk.RedirectURI == "" {
			log.Fatal("all APP_DINGTALK_* settings are required when DingTalk login is enabled")
		}
		server.DingTalk = dingTalk
	}
	addr := os.Getenv("LISTEN_ADDR")
	if addr == "" {
		addr = ":8080"
	}
	log.Printf("approval API listening on %s", addr)
	log.Fatal(http.ListenAndServe(addr, server.Routes()))
}
