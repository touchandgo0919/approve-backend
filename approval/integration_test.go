package approval

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"testing"
	"time"

	_ "github.com/lib/pq"
)

type recordingCallback struct{ statuses []string }

func (r *recordingCallback) OnStatusChange(_ context.Context, _ *sql.Tx, x Instance) error {
	r.statuses = append(r.statuses, x.Status)
	return nil
}

func TestPostgresFlow(t *testing.T) {
	dsn := os.Getenv("TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	admin, err := sql.Open("postgres", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer admin.Close()
	schema := fmt.Sprintf("approval_test_%d", time.Now().UnixNano())
	if _, err = admin.ExecContext(ctx, "CREATE SCHEMA "+schema); err != nil {
		t.Fatal(err)
	}
	defer admin.ExecContext(ctx, "DROP SCHEMA "+schema+" CASCADE")
	u, err := url.Parse(dsn)
	if err != nil {
		t.Fatal(err)
	}
	q := u.Query()
	q.Set("search_path", schema)
	u.RawQuery = q.Encode()
	db, err := sql.Open("postgres", u.String())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err = db.PingContext(ctx); err != nil {
		t.Fatal(err)
	}
	migration, err := os.ReadFile(filepath.Join("..", "migrations", "001_approval.sql"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err = db.ExecContext(ctx, string(migration)); err != nil {
		t.Fatal(err)
	}
	callback := &recordingCallback{}
	service := &Service{Repo: &Repository{DB: db}, Fields: StaticFields{"TEST": {{Name: "amount", Type: "number"}}, "TEST_ALL_SKIP": {{Name: "amount", Type: "number"}}}, Callback: callback, PublicBaseURL: "https://example.test"}
	template := Template{Name: "test", BizType: "TEST", IsActive: true, Nodes: []Node{
		{Step: 1, Name: "OR", Type: "OR", ApproverType: "USER", Targets: []json.RawMessage{raw("1"), raw("2")}, ConditionLogic: "AND"},
		{Step: 2, Name: "AND", Type: "AND", ApproverType: "USER", Targets: []json.RawMessage{raw("3"), raw("4")}, ConditionLogic: "AND", Conditions: []Condition{{Field: "amount", Op: ">=", Value: 5000}}},
	}}
	if _, err = service.SaveTemplate(ctx, template); err != nil {
		t.Fatal(err)
	}
	x, err := service.Start(ctx, 99, StartInput{BizType: "TEST", BizID: 10, Title: "expense", FormData: map[string]any{"amount": 6000}})
	if err != nil {
		t.Fatal(err)
	}
	if x.Status != "PENDING" || len(x.SnapshotNodes) != 2 {
		t.Fatalf("start: %+v", x)
	}
	if _, err = service.Start(ctx, 99, StartInput{BizType: "TEST", BizID: 10, Title: "duplicate", FormData: map[string]any{"amount": 6000}}); !errors.Is(err, ErrConflict) {
		t.Fatalf("duplicate pending: %v", err)
	}
	tasks, err := service.Repo.ListTasks(ctx, x.ID)
	if err != nil || len(tasks) != 2 {
		t.Fatalf("first tasks: %+v %v", tasks, err)
	}
	myTasks, err := service.Repo.ListMyTasks(ctx, 1)
	if err != nil || len(myTasks) != 1 || myTasks[0].Title != "expense" {
		t.Fatalf("my tasks: %+v %v", myTasks, err)
	}
	link1, err := service.Refresh(ctx, Principal{ID: 99}, tasks[0].ID)
	if err != nil {
		t.Fatal(err)
	}
	oldRaw := link1[len("https://example.test/approve/quick/"):]
	link1, err = service.Refresh(ctx, Principal{ID: 99}, tasks[0].ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err = service.Quick(ctx, oldRaw); !errors.Is(err, ErrExpired) {
		t.Fatalf("refreshed old token valid: %v", err)
	}
	link2, err := service.Refresh(ctx, Principal{ID: 99}, tasks[1].ID)
	if err != nil {
		t.Fatal(err)
	}
	raw1 := link1[len("https://example.test/approve/quick/"):]
	raw2 := link2[len("https://example.test/approve/quick/"):]
	if _, _, err = service.Quick(ctx, raw1); err != nil {
		t.Fatal(err)
	}
	quickResponse := httptest.NewRecorder()
	quickRequest := httptest.NewRequest(http.MethodGet, "/api/approval/quick/"+raw1, nil)
	(&Server{Service: service}).Routes().ServeHTTP(quickResponse, quickRequest)
	if quickResponse.Code != 200 || quickResponse.Header().Get("Referrer-Policy") != "no-referrer" {
		t.Fatalf("quick HTTP: %d %s", quickResponse.Code, quickResponse.Body.String())
	}
	d, err := service.Act(ctx, nil, ActionInput{ActionToken: raw1}, "APPROVED")
	if err != nil {
		t.Fatal(err)
	}
	if d.Instance.CurrentStep != 2 || d.Instance.Status != "PENDING" || len(d.Tasks) != 4 || d.Tasks[1].Status != "SKIPPED" {
		t.Fatalf("OR flow: %+v", d)
	}
	if _, _, err = service.Quick(ctx, raw2); !errors.Is(err, ErrExpired) {
		t.Fatalf("skipped token still valid: %v", err)
	}
	link3, err := service.Refresh(ctx, Principal{ID: 99}, d.Tasks[2].ID)
	if err != nil {
		t.Fatal(err)
	}
	link4, err := service.Refresh(ctx, Principal{ID: 99}, d.Tasks[3].ID)
	if err != nil {
		t.Fatal(err)
	}
	raw3 := link3[len("https://example.test/approve/quick/"):]
	raw4 := link4[len("https://example.test/approve/quick/"):]
	d, err = service.Act(ctx, nil, ActionInput{ActionToken: raw3}, "APPROVED")
	if err != nil {
		t.Fatal(err)
	}
	if d.Instance.Status != "PENDING" || d.Tasks[3].Status != "PENDING" {
		t.Fatalf("AND advanced early: %+v", d)
	}
	d, err = service.Act(ctx, nil, ActionInput{ActionToken: raw4}, "APPROVED")
	if err != nil {
		t.Fatal(err)
	}
	if d.Instance.Status != "APPROVED" || len(callback.statuses) != 1 || callback.statuses[0] != "APPROVED" {
		t.Fatalf("AND completion: %+v, callbacks %v", d, callback.statuses)
	}
	x, err = service.Start(ctx, 99, StartInput{BizType: "TEST", BizID: 11, Title: "rejection", FormData: map[string]any{"amount": 6000}})
	if err != nil {
		t.Fatal(err)
	}
	tasks, err = service.Repo.ListTasks(ctx, x.ID)
	if err != nil {
		t.Fatal(err)
	}
	d, err = service.Act(ctx, &Principal{ID: 1}, ActionInput{TaskID: tasks[0].ID, Comment: "no"}, "REJECTED")
	if err != nil {
		t.Fatal(err)
	}
	if d.Instance.Status != "REJECTED" || d.Tasks[1].Status != "SKIPPED" {
		t.Fatalf("reject: %+v", d)
	}
	x, err = service.Start(ctx, 99, StartInput{BizType: "TEST", BizID: 12, Title: "cancel", FormData: map[string]any{"amount": 6000}})
	if err != nil {
		t.Fatal(err)
	}
	d, err = service.Cancel(ctx, Principal{ID: 99}, x.ID)
	if err != nil {
		t.Fatal(err)
	}
	if d.Instance.Status != "CANCELED" || d.Tasks[0].Status != "SKIPPED" {
		t.Fatalf("cancel: %+v", d)
	}
	x, err = service.Start(ctx, 99, StartInput{BizType: "TEST", BizID: 13, Title: "condition skip", FormData: map[string]any{"amount": 100}})
	if err != nil {
		t.Fatal(err)
	}
	if len(x.SnapshotNodes) != 1 || x.SnapshotNodes[0].TemplateStep != 1 {
		t.Fatalf("snapshot filtering: %+v", x.SnapshotNodes)
	}
	_, err = service.SaveTemplate(ctx, Template{Name: "all skipped", BizType: "TEST_ALL_SKIP", IsActive: true, Nodes: []Node{{Step: 1, Name: "conditional", Type: "OR", ApproverType: "USER", Targets: []json.RawMessage{raw("1")}, ConditionLogic: "AND", Conditions: []Condition{{Field: "amount", Op: ">", Value: 1000}}}}})
	if err != nil {
		t.Fatal(err)
	}
	x, err = service.Start(ctx, 99, StartInput{BizType: "TEST_ALL_SKIP", BizID: 14, Title: "auto approval", FormData: map[string]any{"amount": 100}})
	if err != nil {
		t.Fatal(err)
	}
	if x.Status != "APPROVED" || len(x.SnapshotNodes) != 0 || callback.statuses[len(callback.statuses)-1] != "APPROVED" {
		t.Fatalf("all skipped: %+v, callbacks %v", x, callback.statuses)
	}
}
