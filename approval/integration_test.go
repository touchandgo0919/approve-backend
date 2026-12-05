package approval

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"mime/multipart"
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
	for _, name := range []string{"001_approval.sql", "002_form_design.sql", "003_directory_and_node_forms.sql", "004_dingtalk_identity.sql", "005_template_permissions.sql"} {
		migration, readErr := os.ReadFile(filepath.Join("..", "migrations", name))
		if readErr != nil {
			t.Fatal(readErr)
		}
		if _, err = db.ExecContext(ctx, string(migration)); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
	}
	callback := &recordingCallback{}
	service := &Service{Repo: &Repository{DB: db}, Fields: StaticFields{"TEST": {{Name: "amount", Type: "number"}}, "TEST_ALL_SKIP": {{Name: "amount", Type: "number"}}}, Callback: callback, PublicBaseURL: "https://example.test"}
	if err := service.Repo.BindDingTalk(ctx, 1, "test-union-1"); err != nil {
		t.Fatal(err)
	}
	if p, err := service.Repo.DingTalkPrincipal(ctx, "test-union-1"); err != nil || p.ID != 1 || !p.Admin {
		t.Fatalf("dingtalk lookup: %+v %v", p, err)
	}
	if err := service.Repo.BindDingTalk(ctx, 1001, "test-union-1"); !errors.Is(err, ErrConflict) {
		t.Fatalf("duplicate dingtalk identity: %v", err)
	}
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

	formTemplate, err := service.SaveTemplate(ctx, Template{Name: "custom form", BizType: "FORM", IsActive: true,
		FormSchema: []Field{{Name: "amount", Label: "金额", Type: "number", Required: true}, {Name: "category", Label: "类别", Type: "select", Required: true, Options: []string{"hardware", "travel"}}, {Name: "receipt", Label: "票据", Type: "attachment", Required: true, MaxFiles: 2, MaxSizeMB: 1}},
		Nodes:      []Node{{Step: 1, Name: "threshold", Type: "OR", ApproverType: "USER", Targets: []json.RawMessage{raw("101")}, ConditionLogic: "AND", Conditions: []Condition{{Field: "amount", Op: ">=", Value: 5000}, {Field: "category", Op: "==", Value: "hardware"}}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	forms, err := service.ListForms(ctx)
	if err != nil || len(forms) != 3 || forms[0].BizType != "FORM" {
		t.Fatalf("form definitions: %+v %v", forms, err)
	}
	if _, err = service.Start(ctx, 99, StartInput{TemplateID: formTemplate.ID, BizType: "FORM", BizID: 20, Title: "missing receipt", FormData: map[string]any{"amount": 6000, "category": "hardware"}}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("required attachment accepted: %v", err)
	}
	accessToken, err := (HMACAuth{Secret: []byte("integration-test-secret-at-least-32-bytes")}).Issue(Principal{ID: 99}, time.Now().Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	var uploadBody bytes.Buffer
	writer := multipart.NewWriter(&uploadBody)
	part, err := writer.CreateFormFile("file", "receipt.txt")
	if err != nil {
		t.Fatal(err)
	}
	_, _ = part.Write([]byte("receipt contents"))
	_ = writer.Close()
	server := &Server{Service: service, Auth: HMACAuth{Secret: []byte("integration-test-secret-at-least-32-bytes")}}
	uploadRequest := httptest.NewRequest(http.MethodPost, "/api/approval/attachments", &uploadBody)
	uploadRequest.Header.Set("Content-Type", writer.FormDataContentType())
	uploadRequest.Header.Set("Authorization", "Bearer "+accessToken)
	uploadResponse := httptest.NewRecorder()
	server.Routes().ServeHTTP(uploadResponse, uploadRequest)
	if uploadResponse.Code != 201 {
		t.Fatalf("upload HTTP: %d %s", uploadResponse.Code, uploadResponse.Body.String())
	}
	var uploaded AttachmentMeta
	if err = json.Unmarshal(uploadResponse.Body.Bytes(), &uploaded); err != nil {
		t.Fatal(err)
	}
	if _, err = service.Attachment(ctx, uploaded.ID, "", &Principal{ID: 99}); !errors.Is(err, ErrForbidden) {
		t.Fatalf("unbound file readable: %v", err)
	}
	formInput := StartInput{TemplateID: formTemplate.ID, BizType: "FORM", BizID: 21, Title: "custom", FormData: map[string]any{"amount": 6000, "category": "hardware", "receipt": []any{uploaded.ID}}}
	if _, err = service.Start(ctx, 98, formInput); !errors.Is(err, ErrInvalid) {
		t.Fatalf("other user's file accepted: %v", err)
	}
	x, err = service.Start(ctx, 99, formInput)
	if err != nil {
		t.Fatal(err)
	}
	if len(x.SnapshotNodes) != 1 || len(x.SnapshotFormSchema) != 3 {
		t.Fatalf("form snapshot: %+v", x)
	}
	d, err = service.Detail(ctx, Principal{ID: 99}, x.ID)
	if err != nil || len(d.Attachments) != 1 || d.Attachments[0].ID != uploaded.ID {
		t.Fatalf("attached file missing: %+v %v", d.Attachments, err)
	}
	if _, err = service.Attachment(ctx, uploaded.ID, "", &Principal{ID: 98}); !errors.Is(err, ErrForbidden) {
		t.Fatalf("unrelated user can read file: %v", err)
	}
	attachment, err := service.Attachment(ctx, uploaded.ID, "", &Principal{ID: 99})
	if err != nil || string(attachment.Data) != "receipt contents" {
		t.Fatalf("applicant attachment: %v", err)
	}
	tasks, err = service.Repo.ListTasks(ctx, x.ID)
	if err != nil {
		t.Fatal(err)
	}
	link1, err = service.Refresh(ctx, Principal{ID: 99}, tasks[0].ID)
	if err != nil {
		t.Fatal(err)
	}
	quickToken := link1[len("https://example.test/approve/quick/"):]
	downloadRequest := httptest.NewRequest(http.MethodGet, "/api/approval/attachments/"+uploaded.ID, nil)
	downloadRequest.Header.Set("X-Approval-Token", quickToken)
	downloadResponse := httptest.NewRecorder()
	server.Routes().ServeHTTP(downloadResponse, downloadRequest)
	if downloadResponse.Code != 200 || downloadResponse.Body.String() != "receipt contents" || downloadResponse.Header().Get("Content-Disposition") == "" {
		t.Fatalf("quick attachment download: %d %s", downloadResponse.Code, downloadResponse.Body.String())
	}
	formTemplate.FormSchema[0].Label = "新金额标签"
	if _, err = service.SaveTemplate(ctx, formTemplate); err != nil {
		t.Fatal(err)
	}
	d, err = service.Detail(ctx, Principal{ID: 99}, x.ID)
	if err != nil || d.Instance.SnapshotFormSchema[0].Label != "金额" {
		t.Fatalf("historic form changed: %+v %v", d.Instance.SnapshotFormSchema, err)
	}
	role, err := service.Repo.SaveRole(ctx, Role{Code: "project_lead", Name: "项目负责人", IsActive: true})
	if err != nil || role.ID == 0 {
		t.Fatalf("save role: %+v %v", role, err)
	}
	user, err := service.Repo.SaveUser(ctx, User{Name: "项目甲", Department: "项目部", IsActive: true, RoleCodes: []string{"project_lead"}})
	if err != nil || user.ID == 0 {
		t.Fatalf("save user: %+v %v", user, err)
	}
	service.Roles = DBRoleResolver{Repo: service.Repo}
	project, err := service.SaveTemplate(ctx, Template{Name: "项目申请", BizType: "PROJECT_FORM", Category: "PROJECT", IsActive: true,
		FormSchema: []Field{{Name: "decision", Label: "申请类型", Type: "radio", Required: true, Options: []string{"立项", "变更"}}, {Name: "teams", Label: "涉及团队", Type: "multi_select", Required: true, Options: []string{"研发", "设计"}}},
		Nodes:      []Node{{Step: 1, Name: "项目审批", Type: "OR", ApproverType: "ROLE", Targets: []json.RawMessage{raw(`"project_lead"`)}, ConditionLogic: "AND", Conditions: []Condition{{Field: "teams", Op: "contains", Value: "研发"}}, FormSchema: []Field{{Name: "result", Label: "审批结论", Type: "radio", Required: true, Options: []string{"通过", "补充材料"}}}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	projectInstance, err := service.Start(ctx, 99, StartInput{TemplateID: project.ID, BizType: project.BizType, BizID: 101, Title: "项目立项", FormData: map[string]any{"decision": "立项", "teams": []any{"研发"}}})
	if err != nil || projectInstance.Category != "PROJECT" || len(projectInstance.SnapshotNodes) != 1 || projectInstance.SnapshotNodes[0].Approvers[0].Name != "项目甲" {
		t.Fatalf("project snapshot: %+v %v", projectInstance, err)
	}
	projectTasks, err := service.Repo.ListTasks(ctx, projectInstance.ID)
	if err != nil || len(projectTasks) != 1 {
		t.Fatalf("project task: %+v %v", projectTasks, err)
	}
	if _, err = service.Act(ctx, &Principal{ID: user.ID}, ActionInput{TaskID: projectTasks[0].ID}, "APPROVED"); !errors.Is(err, ErrInvalid) {
		t.Fatalf("missing node form accepted: %v", err)
	}
	approved, err := service.Act(ctx, &Principal{ID: user.ID}, ActionInput{TaskID: projectTasks[0].ID, FormData: map[string]any{"result": "通过"}}, "APPROVED")
	if err != nil || approved.Instance.Status != "APPROVED" || approved.Tasks[0].ActionData["result"] != "通过" {
		t.Fatalf("node form result: %+v %v", approved, err)
	}
	project.FormSchema[0].Label = "已修改"
	project.Nodes[0].FormSchema[0].Label = "已修改节点字段"
	if _, err = service.SaveTemplate(ctx, project); err != nil {
		t.Fatal(err)
	}
	old, err := service.Detail(ctx, Principal{ID: 99}, projectInstance.ID)
	if err != nil || old.Instance.SnapshotFormSchema[0].Label != "申请类型" || old.Instance.SnapshotNodes[0].FormSchema[0].Label != "审批结论" {
		t.Fatalf("node form snapshot changed: %+v %v", old.Instance, err)
	}
	list, err := service.Repo.ListInstances(ctx, InstanceFilter{Category: "PROJECT", Scope: "all", Principal: Principal{ID: 1, Admin: true}})
	if err != nil || list.Total != 1 || list.Items[0].ApplicantName != "99" {
		t.Fatalf("category list: %+v %v", list, err)
	}
	accessNode := []Node{{Step: 1, Name: "审批", Type: "OR", ApproverType: "USER", Targets: []json.RawMessage{raw("1")}, ConditionLogic: "AND"}}
	roleTemplate, err := service.SaveTemplate(ctx, Template{Name: "角色发起", BizType: "ACCESS_TEST", IsActive: true, Nodes: accessNode, Permission: InitiationPermission{Mode: "RESTRICTED", RoleCodes: []string{"project_lead"}}})
	if err != nil { t.Fatal(err) }
	userTemplate, err := service.SaveTemplate(ctx, Template{Name: "指定用户发起", BizType: "ACCESS_TEST", Priority: 10, IsActive: true, Nodes: accessNode, Permission: InitiationPermission{Mode: "RESTRICTED", UserIDs: []int64{1001}}})
	if err != nil { t.Fatal(err) }
	for _, test := range []struct { principal Principal; wantID int64 }{
		{Principal{ID: user.ID}, roleTemplate.ID}, {Principal{ID: 1001}, userTemplate.ID}, {Principal{ID: 1, Admin: true}, userTemplate.ID},
	} {
		matched, matchErr := service.Repo.MatchTemplateFor(ctx, db, "ACCESS_TEST", test.principal)
		if matchErr != nil || matched.ID != test.wantID { t.Fatalf("permission match %+v: %+v %v", test.principal, matched, matchErr) }
		visible, visibleErr := service.ListFormsFor(ctx, test.principal)
		if visibleErr != nil { t.Fatal(visibleErr) }
		found := false
		for _, form := range visible { if form.BizType == "ACCESS_TEST" { found = form.TemplateID == test.wantID } }
		if !found { t.Fatalf("wrong visible form for %+v: %+v", test.principal, visible) }
	}
	outsider := Principal{ID: 99}
	if _, err := service.Repo.MatchTemplateFor(ctx, db, "ACCESS_TEST", outsider); !errors.Is(err, ErrForbidden) { t.Fatalf("outsider matched template: %v", err) }
	if _, err := service.PreviewWithTemplateFor(ctx, outsider, "ACCESS_TEST", 0, map[string]any{}); !errors.Is(err, ErrForbidden) { t.Fatalf("outsider preview: %v", err) }
	if _, err := service.StartAs(ctx, outsider, StartInput{BizType: "ACCESS_TEST", BizID: 303, Title: "未授权", FormData: map[string]any{}}); !errors.Is(err, ErrForbidden) { t.Fatalf("outsider start: %v", err) }
	if _, err := service.StartAs(ctx, Principal{ID: 1, Admin: true}, StartInput{TemplateID: userTemplate.ID, BizType: "ACCESS_TEST", BizID: 304, Title: "管理员发起", FormData: map[string]any{}}); err != nil { t.Fatalf("admin start: %v", err) }
	if _, err := service.SaveTemplate(ctx, Template{Name: "无效权限", BizType: "BAD_ACCESS", IsActive: true, Nodes: accessNode, Permission: InitiationPermission{Mode: "RESTRICTED", RoleCodes: []string{"no_such_role"}}}); !errors.Is(err, ErrInvalid) { t.Fatalf("missing role accepted: %v", err) }
}
