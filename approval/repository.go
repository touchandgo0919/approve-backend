package approval

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"

	"github.com/lib/pq"
)

type Repository struct{ DB *sql.DB }
type queryer interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
	ExecContext(context.Context, string, ...any) (sql.Result, error)
}

func decodeTemplate(row interface{ Scan(...any) error }) (Template, error) {
	var t Template
	var raw, form, permission []byte
	err := row.Scan(&t.ID, &t.Name, &t.BizType, &t.Category, &t.Priority, &raw, &form, &permission, &t.IsActive, &t.CreatedAt, &t.UpdatedAt)
	if err != nil {
		return t, err
	}
	if err = json.Unmarshal(raw, &t.Nodes); err != nil {
		return t, err
	}
	if err = json.Unmarshal(form, &t.FormSchema); err != nil {
		return t, err
	}
	err = json.Unmarshal(permission, &t.Permission)
	return t, err
}

const templateCols = "id,name,biz_type,category,priority,nodes,form_schema,permission_config,is_active,created_at,updated_at"

func (r *Repository) MatchTemplate(ctx context.Context, q queryer, biz string) (Template, error) {
	return decodeTemplate(q.QueryRowContext(ctx, "SELECT "+templateCols+" FROM approval_templates WHERE biz_type=$1 AND is_active ORDER BY priority DESC,id ASC LIMIT 1", biz))
}
func (r *Repository) ListTemplates(ctx context.Context) ([]Template, error) {
	rows, err := r.DB.QueryContext(ctx, "SELECT "+templateCols+" FROM approval_templates ORDER BY biz_type,priority DESC,id ASC")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Template{}
	for rows.Next() {
		t, scanErr := decodeTemplate(rows)
		if scanErr != nil {
			return nil, scanErr
		}
		out = append(out, t)
	}
	return out, rows.Err()
}
func (r *Repository) SaveTemplate(ctx context.Context, t Template) (Template, error) {
	if t.FormSchema == nil {
		t.FormSchema = []Field{}
	}
	raw, err := json.Marshal(t.Nodes)
	if err != nil {
		return t, err
	}
	form, err := json.Marshal(t.FormSchema)
	if err != nil {
		return t, err
	}
	permission, err := json.Marshal(t.Permission)
	if err != nil {
		return t, err
	}
	if t.ID == 0 {
		return decodeTemplate(r.DB.QueryRowContext(ctx, "INSERT INTO approval_templates(name,biz_type,category,priority,nodes,form_schema,permission_config,is_active) VALUES($1,$2,$3,$4,$5,$6,$7,$8) RETURNING "+templateCols, t.Name, t.BizType, t.Category, t.Priority, raw, form, permission, t.IsActive))
	}
	out, err := decodeTemplate(r.DB.QueryRowContext(ctx, "UPDATE approval_templates SET name=$2,biz_type=$3,category=$4,priority=$5,nodes=$6,form_schema=$7,permission_config=$8,is_active=$9,updated_at=now() WHERE id=$1 RETURNING "+templateCols, t.ID, t.Name, t.BizType, t.Category, t.Priority, raw, form, permission, t.IsActive))
	if errors.Is(err, sql.ErrNoRows) {
		return out, ErrNotFound
	}
	return out, err
}

func (r *Repository) ListActiveForms(ctx context.Context) ([]Template, error) {
	rows, err := r.DB.QueryContext(ctx, "SELECT "+templateCols+" FROM approval_templates WHERE is_active ORDER BY biz_type,priority DESC,id ASC")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Template{}
	for rows.Next() {
		t, scanErr := decodeTemplate(rows)
		if scanErr != nil {
			return nil, scanErr
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

func (r *Repository) MatchTemplateFor(ctx context.Context, q queryer, biz string, principal Principal) (Template, error) {
	rows, err := q.QueryContext(ctx, "SELECT "+templateCols+" FROM approval_templates WHERE biz_type=$1 AND is_active ORDER BY priority DESC,id ASC", biz)
	if err != nil {
		return Template{}, err
	}
	candidates := []Template{}
	for rows.Next() {
		t, err := decodeTemplate(rows)
		if err != nil {
			rows.Close()
			return Template{}, err
		}
		candidates = append(candidates, t)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return Template{}, err
	}
	for _, t := range candidates {
		allowed, err := r.CanInitiate(ctx, q, principal, t.Permission)
		if err != nil {
			return Template{}, err
		}
		if allowed {
			return t, nil
		}
	}
	if len(candidates) > 0 {
		return Template{}, ErrForbidden
	}
	return Template{}, ErrNotFound
}

func (r *Repository) CanInitiate(ctx context.Context, q queryer, principal Principal, permission InitiationPermission) (bool, error) {
	if principal.Admin || permission.Mode == "" || permission.Mode == "ALL" {
		return true, nil
	}
	if permission.Mode != "RESTRICTED" || principal.ID <= 0 {
		return false, nil
	}
	var allowed bool
	err := q.QueryRowContext(ctx, `SELECT EXISTS (
		SELECT 1 FROM approval_users u WHERE u.id=$1 AND u.is_active AND
		(u.id=ANY($2::bigint[]) OR EXISTS (
			SELECT 1 FROM approval_user_roles ur JOIN approval_roles r ON r.id=ur.role_id
			WHERE ur.user_id=u.id AND r.is_active AND r.code=ANY($3::text[])
		))
	)`, principal.ID, pq.Array(permission.UserIDs), pq.Array(permission.RoleCodes)).Scan(&allowed)
	return allowed, err
}
func (r *Repository) DeactivateTemplate(ctx context.Context, id int64) error {
	result, err := r.DB.ExecContext(ctx, "UPDATE approval_templates SET is_active=false,updated_at=now() WHERE id=$1", id)
	if err != nil {
		return err
	}
	n, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return ErrNotFound
	}
	return nil
}

const instanceCols = "id,template_id,biz_type,category,biz_id,title,applicant_id,form_data,snapshot_nodes,snapshot_form_schema,current_step,status,created_at,updated_at"

func scanInstance(row *sql.Row) (Instance, error) {
	var x Instance
	var form, nodes, schema []byte
	err := row.Scan(&x.ID, &x.TemplateID, &x.BizType, &x.Category, &x.BizID, &x.Title, &x.ApplicantID, &form, &nodes, &schema, &x.CurrentStep, &x.Status, &x.CreatedAt, &x.UpdatedAt)
	if err != nil {
		return x, err
	}
	if err = json.Unmarshal(form, &x.FormData); err != nil {
		return x, err
	}
	if err = json.Unmarshal(nodes, &x.SnapshotNodes); err != nil {
		return x, err
	}
	err = json.Unmarshal(schema, &x.SnapshotFormSchema)
	return x, err
}
func (r *Repository) InsertInstance(ctx context.Context, tx *sql.Tx, x Instance) (Instance, error) {
	if x.SnapshotFormSchema == nil {
		x.SnapshotFormSchema = []Field{}
	}
	form, err := json.Marshal(x.FormData)
	if err != nil {
		return x, err
	}
	nodes, err := json.Marshal(x.SnapshotNodes)
	if err != nil {
		return x, err
	}
	schema, err := json.Marshal(x.SnapshotFormSchema)
	if err != nil {
		return x, err
	}
	return scanInstance(tx.QueryRowContext(ctx, "INSERT INTO approval_instances(template_id,biz_type,category,biz_id,title,applicant_id,form_data,snapshot_nodes,snapshot_form_schema,current_step,status) VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11) RETURNING "+instanceCols, x.TemplateID, x.BizType, x.Category, x.BizID, x.Title, x.ApplicantID, form, nodes, schema, x.CurrentStep, x.Status))
}
func (r *Repository) LockInstance(ctx context.Context, tx *sql.Tx, id int64) (Instance, error) {
	return scanInstance(tx.QueryRowContext(ctx, "SELECT "+instanceCols+" FROM approval_instances WHERE id=$1 FOR UPDATE", id))
}
func (r *Repository) GetInstance(ctx context.Context, id int64) (Instance, error) {
	return scanInstance(r.DB.QueryRowContext(ctx, "SELECT "+instanceCols+" FROM approval_instances WHERE id=$1", id))
}
func (r *Repository) UpdateInstance(ctx context.Context, tx *sql.Tx, x Instance) error {
	_, err := tx.ExecContext(ctx, "UPDATE approval_instances SET current_step=$2,status=$3,updated_at=now() WHERE id=$1", x.ID, x.CurrentStep, x.Status)
	return err
}

const taskCols = "id,instance_id,step_order,node_name,approver_id,status,comment,handled_at,created_at,token_expires_at,action_data"

func scanTask(s interface{ Scan(...any) error }) (Task, error) {
	var t Task
	var comment sql.NullString
	var handled, expires sql.NullTime
	var data []byte
	err := s.Scan(&t.ID, &t.InstanceID, &t.StepOrder, &t.NodeName, &t.ApproverID, &t.Status, &comment, &handled, &t.CreatedAt, &expires, &data)
	if err == nil {
		err = json.Unmarshal(data, &t.ActionData)
	}
	if comment.Valid {
		t.Comment = &comment.String
	}
	if handled.Valid {
		t.HandledAt = &handled.Time
	}
	if expires.Valid {
		t.TokenExpiresAt = &expires.Time
	}
	return t, err
}
func (r *Repository) InsertTask(ctx context.Context, tx *sql.Tx, t Task, hash string, expiry time.Time) (Task, error) {
	return scanTask(tx.QueryRowContext(ctx, "INSERT INTO approval_tasks(instance_id,step_order,node_name,approver_id,status,action_token,token_expires_at) VALUES($1,$2,$3,$4,'PENDING',$5,$6) RETURNING "+taskCols, t.InstanceID, t.StepOrder, t.NodeName, t.ApproverID, hash, expiry))
}
func (r *Repository) TokenTaskID(ctx context.Context, hash string) (int64, error) {
	var id int64
	err := r.DB.QueryRowContext(ctx, "SELECT id FROM approval_tasks WHERE action_token=$1", hash).Scan(&id)
	return id, err
}
func (r *Repository) TaskInstanceID(ctx context.Context, id int64) (int64, error) {
	var x int64
	err := r.DB.QueryRowContext(ctx, "SELECT instance_id FROM approval_tasks WHERE id=$1", id).Scan(&x)
	return x, err
}
func (r *Repository) LockTask(ctx context.Context, tx *sql.Tx, id int64) (Task, string, error) {
	var hash sql.NullString
	var t Task
	var comment sql.NullString
	var handled, expires sql.NullTime
	var data []byte
	err := tx.QueryRowContext(ctx, "SELECT "+taskCols+",action_token FROM approval_tasks WHERE id=$1 FOR UPDATE", id).Scan(&t.ID, &t.InstanceID, &t.StepOrder, &t.NodeName, &t.ApproverID, &t.Status, &comment, &handled, &t.CreatedAt, &expires, &data, &hash)
	if err == nil {
		err = json.Unmarshal(data, &t.ActionData)
	}
	if comment.Valid {
		t.Comment = &comment.String
	}
	if handled.Valid {
		t.HandledAt = &handled.Time
	}
	if expires.Valid {
		t.TokenExpiresAt = &expires.Time
	}
	return t, hash.String, err
}
func (r *Repository) GetTaskByHash(ctx context.Context, hash string) (Task, error) {
	return scanTask(r.DB.QueryRowContext(ctx, "SELECT "+taskCols+" FROM approval_tasks WHERE action_token=$1", hash))
}
func (r *Repository) SetTaskResult(ctx context.Context, tx *sql.Tx, id int64, status, comment string, data map[string]any) error {
	if data == nil {
		data = map[string]any{}
	}
	raw, err := json.Marshal(data)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, "UPDATE approval_tasks SET status=$2,comment=$3,action_data=$4,handled_at=now(),action_token=NULL,token_expires_at=NULL WHERE id=$1", id, status, comment, raw)
	return err
}
func (r *Repository) SkipPending(ctx context.Context, tx *sql.Tx, instanceID int64, step int) error {
	_, err := tx.ExecContext(ctx, "UPDATE approval_tasks SET status='SKIPPED',handled_at=now(),action_token=NULL,token_expires_at=NULL WHERE instance_id=$1 AND step_order=$2 AND status='PENDING'", instanceID, step)
	return err
}
func (r *Repository) SkipAllPending(ctx context.Context, tx *sql.Tx, instanceID int64) error {
	_, err := tx.ExecContext(ctx, "UPDATE approval_tasks SET status='SKIPPED',handled_at=now(),action_token=NULL,token_expires_at=NULL WHERE instance_id=$1 AND status='PENDING'", instanceID)
	return err
}
func (r *Repository) PendingCount(ctx context.Context, tx *sql.Tx, instanceID int64, step int) (int, error) {
	var n int
	err := tx.QueryRowContext(ctx, "SELECT count(*) FROM approval_tasks WHERE instance_id=$1 AND step_order=$2 AND status='PENDING'", instanceID, step).Scan(&n)
	return n, err
}
func (r *Repository) RefreshToken(ctx context.Context, tx *sql.Tx, id int64, hash string, expiry time.Time) error {
	_, err := tx.ExecContext(ctx, "UPDATE approval_tasks SET action_token=$2,token_expires_at=$3 WHERE id=$1", id, hash, expiry)
	return err
}
func (r *Repository) ListTasks(ctx context.Context, instanceID int64) ([]Task, error) {
	rows, err := r.DB.QueryContext(ctx, "SELECT "+taskCols+" FROM approval_tasks WHERE instance_id=$1 ORDER BY step_order,id", instanceID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Task{}
	for rows.Next() {
		t, e := scanTask(rows)
		if e != nil {
			return nil, e
		}
		out = append(out, t)
	}
	return out, rows.Err()
}
func (r *Repository) ListMyTasks(ctx context.Context, userID int64) ([]MyTask, error) {
	rows, err := r.DB.QueryContext(ctx, "SELECT t.id,t.instance_id,t.step_order,t.node_name,t.approver_id,t.status,t.comment,t.handled_at,t.created_at,t.token_expires_at,i.title,i.biz_type,i.biz_id FROM approval_tasks t JOIN approval_instances i ON i.id=t.instance_id WHERE t.approver_id=$1 AND t.status='PENDING' ORDER BY t.created_at DESC LIMIT 200", userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []MyTask{}
	for rows.Next() {
		var m MyTask
		var comment sql.NullString
		var handled, expires sql.NullTime
		err = rows.Scan(&m.ID, &m.InstanceID, &m.StepOrder, &m.NodeName, &m.ApproverID, &m.Status, &comment, &handled, &m.CreatedAt, &expires, &m.Title, &m.BizType, &m.BizID)
		if err != nil {
			return nil, err
		}
		if comment.Valid {
			m.Comment = &comment.String
		}
		if handled.Valid {
			m.HandledAt = &handled.Time
		}
		if expires.Valid {
			m.TokenExpiresAt = &expires.Time
		}
		out = append(out, m)
	}
	return out, rows.Err()
}
func (r *Repository) HasTask(ctx context.Context, instanceID, userID int64) (bool, error) {
	var ok bool
	err := r.DB.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM approval_tasks WHERE instance_id=$1 AND approver_id=$2)", instanceID, userID).Scan(&ok)
	return ok, err
}

func (r *Repository) InsertAttachment(ctx context.Context, a Attachment) (AttachmentMeta, error) {
	_, err := r.DB.ExecContext(ctx, "INSERT INTO approval_attachments(id,uploader_id,filename,content_type,size_bytes,data,expires_at) VALUES($1,$2,$3,$4,$5,$6,$7)", a.ID, a.UploaderID, a.Filename, a.ContentType, a.SizeBytes, a.Data, a.ExpiresAt)
	return a.AttachmentMeta, err
}
func (r *Repository) UnboundAttachmentBytes(ctx context.Context, userID int64) (int64, error) {
	var size int64
	err := r.DB.QueryRowContext(ctx, `SELECT COALESCE(sum(size_bytes),0) FROM approval_attachments WHERE uploader_id=$1 AND instance_id IS NULL AND expires_at>now()`, userID).Scan(&size)
	return size, err
}

func (r *Repository) BindAttachment(ctx context.Context, tx *sql.Tx, id string, uploaderID, instanceID, maxSize int64) error {
	var owner, size int64
	var bound sql.NullInt64
	var expires time.Time
	err := tx.QueryRowContext(ctx, "SELECT uploader_id,instance_id,size_bytes,expires_at FROM approval_attachments WHERE id=$1 FOR UPDATE", id).Scan(&owner, &bound, &size, &expires)
	if err != nil {
		return dbError(err)
	}
	if owner != uploaderID || bound.Valid || size > maxSize || !expires.After(time.Now()) {
		return ErrInvalid
	}
	_, err = tx.ExecContext(ctx, "UPDATE approval_attachments SET instance_id=$2 WHERE id=$1", id, instanceID)
	return err
}

func (r *Repository) DeleteUnboundAttachment(ctx context.Context, id string, ownerID int64) error {
	result, err := r.DB.ExecContext(ctx, "DELETE FROM approval_attachments WHERE id=$1 AND uploader_id=$2 AND instance_id IS NULL", id, ownerID)
	if err != nil {
		return err
	}
	n, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return ErrNotFound
	}
	return nil
}

func (r *Repository) PurgeExpiredAttachments(ctx context.Context) (int64, error) {
	result, err := r.DB.ExecContext(ctx, "DELETE FROM approval_attachments WHERE instance_id IS NULL AND expires_at < now()")
	if err != nil {
		return 0, err
	}
	return result.RowsAffected()
}

func (r *Repository) GetAttachment(ctx context.Context, id string) (Attachment, error) {
	var a Attachment
	var bound sql.NullInt64
	err := r.DB.QueryRowContext(ctx, "SELECT id,uploader_id,instance_id,filename,content_type,size_bytes,data,expires_at FROM approval_attachments WHERE id=$1", id).Scan(&a.ID, &a.UploaderID, &bound, &a.Filename, &a.ContentType, &a.SizeBytes, &a.Data, &a.ExpiresAt)
	if bound.Valid {
		a.InstanceID = &bound.Int64
	}
	return a, dbError(err)
}

func (r *Repository) ListAttachments(ctx context.Context, instanceID int64) ([]AttachmentMeta, error) {
	rows, err := r.DB.QueryContext(ctx, "SELECT id,filename,content_type,size_bytes FROM approval_attachments WHERE instance_id=$1 ORDER BY created_at,id", instanceID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []AttachmentMeta{}
	for rows.Next() {
		var a AttachmentMeta
		if err = rows.Scan(&a.ID, &a.Filename, &a.ContentType, &a.SizeBytes); err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}
