package approval

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"net/http"
	"path"
	"strings"
	"time"

	"github.com/lib/pq"
)

type Service struct {
	Repo          *Repository
	Fields        FieldRegistry
	Roles         RoleResolver
	Callback      ApprovalCallback
	Notifier      Notifier
	PublicBaseURL string
	Now           func() time.Time
}

func (s *Service) now() time.Time {
	if s.Now != nil {
		return s.Now().UTC()
	}
	return time.Now().UTC()
}
func (s *Service) callback() ApprovalCallback {
	if s.Callback != nil {
		return s.Callback
	}
	return NoopCallback{}
}
func (s *Service) notifier() Notifier {
	if s.Notifier != nil {
		return s.Notifier
	}
	return NoopNotifier{}
}
func token() (string, string, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", "", err
	}
	raw := base64.RawURLEncoding.EncodeToString(b)
	return raw, tokenHash(raw), nil
}
func tokenHash(raw string) string {
	sum := sha256.Sum256([]byte(raw))
	return hex.EncodeToString(sum[:])
}
func (s *Service) link(raw string) string {
	return strings.TrimRight(s.PublicBaseURL, "/") + "/approve/quick/" + raw
}
func dbError(err error) error {
	var p *pq.Error
	if errors.As(err, &p) && p.Code == "23505" {
		return ErrConflict
	}
	if errors.Is(err, sql.ErrNoRows) {
		return ErrNotFound
	}
	return err
}

func (s *Service) fieldsForTemplate(ctx context.Context, t Template) ([]Field, error) {
	if len(t.FormSchema) > 0 {
		return t.FormSchema, nil
	}
	if s.Fields == nil {
		return []Field{}, nil
	}
	fields, err := s.Fields.Fields(ctx, t.BizType)
	if errors.Is(err, ErrNotFound) {
		return []Field{}, nil
	}
	return fields, err
}

func (s *Service) FormFor(ctx context.Context, biz string) (FormDefinition, error) {
	t, err := s.Repo.MatchTemplate(ctx, s.Repo.DB, biz)
	if err != nil {
		return FormDefinition{}, dbError(err)
	}
	fields, err := s.fieldsForTemplate(ctx, t)
	if err != nil {
		return FormDefinition{}, err
	}
	return FormDefinition{TemplateID: t.ID, Name: t.Name, BizType: t.BizType, Category: t.Category, Fields: fields}, nil
}

func (s *Service) FormForPrincipal(ctx context.Context, biz string, principal Principal) (FormDefinition, error) {
	t, err := s.Repo.MatchTemplateFor(ctx, s.Repo.DB, biz, principal)
	if err != nil {
		return FormDefinition{}, dbError(err)
	}
	fields, err := s.fieldsForTemplate(ctx, t)
	if err != nil {
		return FormDefinition{}, err
	}
	return FormDefinition{TemplateID: t.ID, Name: t.Name, BizType: t.BizType, Category: t.Category, Fields: fields}, nil
}

func (s *Service) ListForms(ctx context.Context) ([]FormDefinition, error) {
	return s.ListFormsFor(ctx, Principal{Admin: true})
}

func (s *Service) ListFormsFor(ctx context.Context, principal Principal) ([]FormDefinition, error) {
	templates, err := s.Repo.ListActiveForms(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]FormDefinition, 0, len(templates))
	seen := map[string]bool{}
	for _, t := range templates {
		if seen[t.BizType] {
			continue
		}
		allowed, err := s.Repo.CanInitiate(ctx, s.Repo.DB, principal, t.Permission)
		if err != nil {
			return nil, err
		}
		if !allowed {
			continue
		}
		fields, err := s.fieldsForTemplate(ctx, t)
		if err != nil {
			return nil, err
		}
		out = append(out, FormDefinition{TemplateID: t.ID, Name: t.Name, BizType: t.BizType, Category: t.Category, Fields: fields})
		seen[t.BizType] = true
	}
	return out, nil
}

func (s *Service) Preview(ctx context.Context, biz string, form map[string]any) ([]SnapshotNode, error) {
	return s.PreviewWithTemplate(ctx, biz, 0, form)
}

func (s *Service) PreviewWithTemplate(ctx context.Context, biz string, templateID int64, form map[string]any) ([]SnapshotNode, error) {
	return s.PreviewWithTemplateFor(ctx, Principal{Admin: true}, biz, templateID, form)
}

func (s *Service) PreviewWithTemplateFor(ctx context.Context, principal Principal, biz string, templateID int64, form map[string]any) ([]SnapshotNode, error) {
	t, err := s.Repo.MatchTemplateFor(ctx, s.Repo.DB, biz, principal)
	if err != nil {
		return nil, dbError(err)
	}
	if templateID > 0 && t.ID != templateID {
		return nil, ErrConflict
	}
	fields, err := s.fieldsForTemplate(ctx, t)
	if err != nil {
		return nil, err
	}
	nodes, err := Evaluate(ctx, t.Nodes, form, fields, s.Roles)
	if err != nil {
		return nil, err
	}
	return s.namedApprovers(ctx, nodes)
}
func (s *Service) namedApprovers(ctx context.Context, nodes []SnapshotNode) ([]SnapshotNode, error) {
	ids := []int64{}
	for _, node := range nodes {
		for _, approver := range node.Approvers {
			ids = append(ids, approver.ID)
		}
	}
	names, err := s.Repo.ApproverNames(ctx, ids)
	if err != nil {
		return nil, err
	}
	for i := range nodes {
		for j := range nodes[i].Approvers {
			if name := names[nodes[i].Approvers[j].ID]; name != "" {
				nodes[i].Approvers[j].Name = name
			}
		}
	}
	return nodes, nil
}
func (s *Service) SaveTemplate(ctx context.Context, t Template) (Template, error) {
	if t.Category == "" {
		t.Category = "ADMIN"
	}
	if t.Category != "ADMIN" && t.Category != "HR" && t.Category != "FINANCE" && t.Category != "PROJECT" {
		return t, ErrInvalid
	}
	if strings.TrimSpace(t.Name) == "" || len([]rune(t.Name)) > 100 || strings.TrimSpace(t.BizType) == "" || len(t.BizType) > 50 {
		return t, ErrInvalid
	}
	if err := ValidateFormSchema(t.FormSchema); err != nil {
		return t, err
	}
	if err := s.validateInitiationPermission(ctx, &t.Permission); err != nil {
		return t, err
	}
	fields, err := s.fieldsForTemplate(ctx, t)
	if err != nil {
		return t, err
	}
	if err = ValidateNodes(t.Nodes, fields); err != nil {
		return t, err
	}
	return s.Repo.SaveTemplate(ctx, t)
}

type StartInput struct {
	TemplateID int64          `json:"template_id"`
	BizType    string         `json:"biz_type"`
	BizID      int64          `json:"biz_id"`
	Title      string         `json:"title"`
	FormData   map[string]any `json:"form_data"`
}

func (s *Service) Start(ctx context.Context, userID int64, in StartInput) (Instance, error) {
	return s.StartAs(ctx, Principal{ID: userID}, in)
}

func (s *Service) StartAs(ctx context.Context, principal Principal, in StartInput) (Instance, error) {
	userID := principal.ID
	if userID <= 0 || in.BizID <= 0 || strings.TrimSpace(in.Title) == "" || len([]rune(in.Title)) > 200 || in.FormData == nil {
		return Instance{}, ErrInvalid
	}
	tx, err := s.Repo.DB.BeginTx(ctx, nil)
	if err != nil {
		return Instance{}, err
	}
	defer tx.Rollback()
	t, err := s.Repo.MatchTemplateFor(ctx, tx, in.BizType, principal)
	if err != nil {
		return Instance{}, dbError(err)
	}
	if in.TemplateID > 0 && t.ID != in.TemplateID {
		return Instance{}, ErrConflict
	}
	fields, err := s.fieldsForTemplate(ctx, t)
	if err != nil {
		return Instance{}, err
	}
	nodes, err := Evaluate(ctx, t.Nodes, in.FormData, fields, s.Roles)
	if err != nil {
		return Instance{}, err
	}
	nodes, err = s.namedApprovers(ctx, nodes)
	if err != nil {
		return Instance{}, err
	}
	status := "PENDING"
	if len(nodes) == 0 {
		status = "APPROVED"
	}
	x, err := s.Repo.InsertInstance(ctx, tx, Instance{TemplateID: t.ID, BizType: in.BizType, Category: t.Category, BizID: in.BizID, Title: in.Title, ApplicantID: userID, FormData: in.FormData, SnapshotNodes: nodes, SnapshotFormSchema: fields, CurrentStep: 1, Status: status})
	if err != nil {
		return Instance{}, dbError(err)
	}
	bound := map[string]bool{}
	for _, field := range fields {
		if field.Type != "attachment" {
			continue
		}
		ids, _ := attachmentIDs(in.FormData[field.Name])
		for _, id := range ids {
			if bound[id] {
				return Instance{}, ErrInvalid
			}
			bound[id] = true
			if err = s.Repo.BindAttachment(ctx, tx, id, userID, x.ID, int64(field.MaxSizeMB)*1024*1024); err != nil {
				return Instance{}, err
			}
		}
	}
	var tasks []Task
	if len(nodes) == 0 {
		if err = s.callback().OnStatusChange(ctx, tx, x); err != nil {
			return Instance{}, err
		}
	} else {
		tasks, err = s.createStep(ctx, tx, x, nodes[0])
		if err != nil {
			return Instance{}, err
		}
	}
	if err = tx.Commit(); err != nil {
		return Instance{}, dbError(err)
	}
	if len(tasks) > 0 {
		_ = s.notifier().Pending(ctx, x, tasks)
	}
	return x, nil
}

func (s *Service) UploadAttachment(ctx context.Context, userID int64, filename string, data []byte) (AttachmentMeta, error) {
	filename = path.Base(strings.ReplaceAll(filename, "\\", "/"))
	if userID <= 0 || strings.TrimSpace(filename) == "" || filename == "." || filename == ".." || len([]rune(filename)) > 255 || len(data) == 0 || len(data) > 10*1024*1024 {
		return AttachmentMeta{}, ErrInvalid
	}
	for _, r := range filename {
		if r < 32 || r == 127 {
			return AttachmentMeta{}, ErrInvalid
		}
	}
	unbound, err := s.Repo.UnboundAttachmentBytes(ctx, userID)
	if err != nil {
		return AttachmentMeta{}, err
	}
	if unbound+int64(len(data)) > 100*1024*1024 {
		return AttachmentMeta{}, ErrInvalid
	}
	id, _, err := token()
	if err != nil {
		return AttachmentMeta{}, err
	}
	meta := AttachmentMeta{ID: id, Filename: filename, ContentType: http.DetectContentType(data), SizeBytes: int64(len(data))}
	return s.Repo.InsertAttachment(ctx, Attachment{AttachmentMeta: meta, UploaderID: userID, ExpiresAt: s.now().Add(24 * time.Hour), Data: data})
}

func (s *Service) Attachment(ctx context.Context, id, quickToken string, principal *Principal) (Attachment, error) {
	if len(id) != 43 {
		return Attachment{}, ErrNotFound
	}
	a, err := s.Repo.GetAttachment(ctx, id)
	if err != nil {
		return Attachment{}, err
	}
	if a.InstanceID == nil {
		return Attachment{}, ErrForbidden
	}
	if quickToken != "" {
		d, _, err := s.Quick(ctx, quickToken)
		if err != nil {
			return Attachment{}, err
		}
		if d.Instance.ID != *a.InstanceID {
			return Attachment{}, ErrForbidden
		}
	} else {
		if principal == nil {
			return Attachment{}, ErrForbidden
		}
		if _, err := s.Detail(ctx, *principal, *a.InstanceID); err != nil {
			return Attachment{}, err
		}
	}
	return a, nil
}
func (s *Service) createStep(ctx context.Context, tx *sql.Tx, x Instance, n SnapshotNode) ([]Task, error) {
	tasks := make([]Task, 0, len(n.Approvers))
	for _, p := range n.Approvers {
		_, hash, err := token()
		if err != nil {
			return nil, err
		}
		t, err := s.Repo.InsertTask(ctx, tx, Task{InstanceID: x.ID, StepOrder: n.Step, NodeName: n.Name, ApproverID: p.ID}, hash, s.now().Add(48*time.Hour))
		if err != nil {
			return nil, err
		}
		tasks = append(tasks, t)
	}
	return tasks, nil
}

// transition is kept pure so OR/AND decisions can be tested without a database.
func transition(nodeType, action string, pendingAfter int) (advance, skipPeers bool, terminal string, error error) {
	if action == "REJECTED" {
		return false, true, "REJECTED", nil
	}
	if action != "APPROVED" {
		return false, false, "", ErrInvalid
	}
	switch nodeType {
	case "OR":
		return true, true, "", nil
	case "AND":
		return pendingAfter == 0, false, "", nil
	default:
		return false, false, "", ErrInvalid
	}
}

type ActionInput struct {
	TaskID      int64          `json:"task_id"`
	ActionToken string         `json:"action_token"`
	Comment     string         `json:"comment"`
	FormData    map[string]any `json:"form_data"`
}

func (s *Service) Act(ctx context.Context, principal *Principal, in ActionInput, action string) (Detail, error) {
	if action != "APPROVED" && action != "REJECTED" {
		return Detail{}, ErrInvalid
	}
	if len(in.Comment) > 5000 {
		return Detail{}, ErrInvalid
	}
	id := in.TaskID
	hash := ""
	if in.ActionToken != "" {
		if len(in.ActionToken) != 43 {
			return Detail{}, ErrExpired
		}
		hash = tokenHash(in.ActionToken)
		var err error
		id, err = s.Repo.TokenTaskID(ctx, hash)
		if err != nil {
			return Detail{}, ErrExpired
		}
	} else if principal == nil || principal.ID <= 0 || id <= 0 {
		return Detail{}, ErrForbidden
	}
	instanceID, err := s.Repo.TaskInstanceID(ctx, id)
	if err != nil {
		return Detail{}, dbError(err)
	}
	tx, err := s.Repo.DB.BeginTx(ctx, nil)
	if err != nil {
		return Detail{}, err
	}
	defer tx.Rollback()
	x, err := s.Repo.LockInstance(ctx, tx, instanceID)
	if err != nil {
		return Detail{}, dbError(err)
	}
	t, storedHash, err := s.Repo.LockTask(ctx, tx, id)
	if err != nil {
		return Detail{}, dbError(err)
	}
	if hash != "" {
		if storedHash != hash {
			return Detail{}, ErrExpired
		}
		if t.TokenExpiresAt == nil || !t.TokenExpiresAt.After(s.now()) {
			return Detail{}, ErrExpired
		}
	} else if t.ApproverID != principal.ID {
		return Detail{}, ErrForbidden
	}
	if x.Status != "PENDING" || t.Status != "PENDING" || t.StepOrder != x.CurrentStep {
		return Detail{}, ErrConflict
	}
	node := x.SnapshotNodes[x.CurrentStep-1]
	if action == "APPROVED" {
		if in.FormData == nil {
			in.FormData = map[string]any{}
		}
		if err = ValidateFormData(node.FormSchema, in.FormData); err != nil {
			return Detail{}, err
		}
		bound := map[string]bool{}
		for _, field := range node.FormSchema {
			if field.Type != "attachment" {
				continue
			}
			ids, _ := attachmentIDs(in.FormData[field.Name])
			for _, id := range ids {
				if bound[id] {
					return Detail{}, ErrInvalid
				}
				bound[id] = true
				if err = s.Repo.BindAttachment(ctx, tx, id, t.ApproverID, x.ID, int64(field.MaxSizeMB)*1024*1024); err != nil {
					return Detail{}, err
				}
			}
		}
	} else if len(in.FormData) > 0 {
		return Detail{}, ErrInvalid
	}
	if err = s.Repo.SetTaskResult(ctx, tx, t.ID, action, in.Comment, in.FormData); err != nil {
		return Detail{}, err
	}
	remaining := 0
	if node.Type == "AND" && action == "APPROVED" {
		remaining, err = s.Repo.PendingCount(ctx, tx, x.ID, x.CurrentStep)
		if err != nil {
			return Detail{}, err
		}
	}
	advance, skipPeers, terminal, err := transition(node.Type, action, remaining)
	if err != nil {
		return Detail{}, err
	}
	if skipPeers {
		if err = s.Repo.SkipPending(ctx, tx, x.ID, x.CurrentStep); err != nil {
			return Detail{}, err
		}
	}
	var created []Task
	if terminal != "" {
		x.Status = terminal
	} else if advance {
		if x.CurrentStep == len(x.SnapshotNodes) {
			x.Status = "APPROVED"
		} else {
			x.CurrentStep++
			created, err = s.createStep(ctx, tx, x, x.SnapshotNodes[x.CurrentStep-1])
			if err != nil {
				return Detail{}, err
			}
		}
	}
	if err = s.Repo.UpdateInstance(ctx, tx, x); err != nil {
		return Detail{}, err
	}
	if x.Status != "PENDING" {
		if err = s.callback().OnStatusChange(ctx, tx, x); err != nil {
			return Detail{}, err
		}
	}
	if err = tx.Commit(); err != nil {
		return Detail{}, dbError(err)
	}
	if len(created) > 0 {
		_ = s.notifier().Pending(ctx, x, created)
	}
	return s.Repo.Detail(ctx, x.ID)
}
func (s *Service) Cancel(ctx context.Context, principal Principal, id int64) (Detail, error) {
	tx, err := s.Repo.DB.BeginTx(ctx, nil)
	if err != nil {
		return Detail{}, err
	}
	defer tx.Rollback()
	x, err := s.Repo.LockInstance(ctx, tx, id)
	if err != nil {
		return Detail{}, dbError(err)
	}
	if x.ApplicantID != principal.ID {
		return Detail{}, ErrForbidden
	}
	if x.Status != "PENDING" {
		return Detail{}, ErrConflict
	}
	if err = s.Repo.SkipAllPending(ctx, tx, id); err != nil {
		return Detail{}, err
	}
	x.Status = "CANCELED"
	if err = s.Repo.UpdateInstance(ctx, tx, x); err != nil {
		return Detail{}, err
	}
	if err = s.callback().OnStatusChange(ctx, tx, x); err != nil {
		return Detail{}, err
	}
	if err = tx.Commit(); err != nil {
		return Detail{}, err
	}
	return s.Repo.Detail(ctx, id)
}
func (s *Service) Refresh(ctx context.Context, principal Principal, taskID int64) (string, error) {
	instanceID, err := s.Repo.TaskInstanceID(ctx, taskID)
	if err != nil {
		return "", dbError(err)
	}
	tx, err := s.Repo.DB.BeginTx(ctx, nil)
	if err != nil {
		return "", err
	}
	defer tx.Rollback()
	x, err := s.Repo.LockInstance(ctx, tx, instanceID)
	if err != nil {
		return "", dbError(err)
	}
	if x.ApplicantID != principal.ID {
		return "", ErrForbidden
	}
	t, _, err := s.Repo.LockTask(ctx, tx, taskID)
	if err != nil {
		return "", dbError(err)
	}
	if x.Status != "PENDING" || t.Status != "PENDING" || t.StepOrder != x.CurrentStep {
		return "", ErrConflict
	}
	raw, hash, err := token()
	if err != nil {
		return "", err
	}
	if err = s.Repo.RefreshToken(ctx, tx, taskID, hash, s.now().Add(48*time.Hour)); err != nil {
		return "", err
	}
	if err = tx.Commit(); err != nil {
		return "", err
	}
	return s.link(raw), nil
}
func (s *Service) Quick(ctx context.Context, raw string) (Detail, Task, error) {
	if len(raw) != 43 {
		return Detail{}, Task{}, ErrExpired
	}
	t, err := s.Repo.GetTaskByHash(ctx, tokenHash(raw))
	if err != nil {
		return Detail{}, Task{}, ErrExpired
	}
	if t.TokenExpiresAt == nil || !t.TokenExpiresAt.After(s.now()) {
		return Detail{}, Task{}, ErrExpired
	}
	d, err := s.Repo.Detail(ctx, t.InstanceID)
	if err != nil {
		return Detail{}, Task{}, err
	}
	if d.Instance.Status != "PENDING" || t.Status != "PENDING" || d.Instance.CurrentStep != t.StepOrder {
		return Detail{}, Task{}, ErrConflict
	}
	return d, t, nil
}
func (s *Service) Detail(ctx context.Context, p Principal, id int64) (Detail, error) {
	d, err := s.Repo.Detail(ctx, id)
	if err != nil {
		return Detail{}, dbError(err)
	}
	if p.Admin || d.Instance.ApplicantID == p.ID {
		return d, nil
	}
	ok, err := s.Repo.HasTask(ctx, id, p.ID)
	if err != nil {
		return Detail{}, err
	}
	if !ok {
		return Detail{}, ErrForbidden
	}
	return d, nil
}
func (r *Repository) Detail(ctx context.Context, id int64) (Detail, error) {
	x, err := r.GetInstance(ctx, id)
	if err != nil {
		return Detail{}, err
	}
	tasks, err := r.ListTasks(ctx, id)
	if err != nil {
		return Detail{}, err
	}
	attachments, err := r.ListAttachments(ctx, id)
	if err != nil {
		return Detail{}, err
	}
	return Detail{Instance: x, Tasks: tasks, Attachments: attachments}, nil
}
func (s *Service) FieldsFor(ctx context.Context, biz string) ([]Field, error) {
	form, err := s.FormFor(ctx, biz)
	return form.Fields, err
}
