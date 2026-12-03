package approval

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/lib/pq"
)

// DBRoleResolver reads active role membership when an instance is started.
// Existing host applications may retain their external resolver as a fallback.
type DBRoleResolver struct {
	Repo     *Repository
	Fallback RoleResolver
}

func (r DBRoleResolver) ResolveRole(ctx context.Context, code string) ([]Approver, error) {
	var active bool
	err := r.Repo.DB.QueryRowContext(ctx, "SELECT is_active FROM approval_roles WHERE code=$1", code).Scan(&active)
	if errors.Is(err, sql.ErrNoRows) && r.Fallback != nil {
		return r.Fallback.ResolveRole(ctx, code)
	}
	if err != nil || !active {
		return nil, ErrInvalid
	}
	rows, err := r.Repo.DB.QueryContext(ctx, `SELECT u.id,u.name FROM approval_users u JOIN approval_user_roles ur ON ur.user_id=u.id JOIN approval_roles r ON r.id=ur.role_id WHERE r.code=$1 AND u.is_active ORDER BY u.id`, code)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Approver{}
	for rows.Next() {
		var a Approver
		if err = rows.Scan(&a.ID, &a.Name); err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	if err = rows.Err(); err != nil {
		return nil, err
	}
	if len(out) == 0 {
		return nil, ErrInvalid
	}
	return out, nil
}

func (r *Repository) ListUsers(ctx context.Context) ([]User, error) {
	rows, err := r.DB.QueryContext(ctx, `SELECT id,name,department,email,dingtalk_union_id,is_active FROM approval_users ORDER BY id LIMIT 1000`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []User{}
	byID := map[int64]*User{}
	for rows.Next() {
		var u User
		if err = rows.Scan(&u.ID, &u.Name, &u.Department, &u.Email, &u.DingTalkUnionID, &u.IsActive); err != nil {
			return nil, err
		}
		u.RoleCodes = []string{}
		out = append(out, u)
	}
	if err = rows.Err(); err != nil {
		return nil, err
	}
	for i := range out {
		byID[out[i].ID] = &out[i]
	}
	roles, err := r.DB.QueryContext(ctx, `SELECT ur.user_id,r.code FROM approval_user_roles ur JOIN approval_roles r ON r.id=ur.role_id ORDER BY r.name`)
	if err != nil {
		return nil, err
	}
	defer roles.Close()
	for roles.Next() {
		var id int64
		var code string
		if err = roles.Scan(&id, &code); err != nil {
			return nil, err
		}
		if u := byID[id]; u != nil {
			u.RoleCodes = append(u.RoleCodes, code)
		}
	}
	return out, roles.Err()
}

func (r *Repository) ApproverNames(ctx context.Context, ids []int64) (map[int64]string, error) {
	out := map[int64]string{}
	if len(ids) == 0 {
		return out, nil
	}
	rows, err := r.DB.QueryContext(ctx, `SELECT id,name FROM approval_users WHERE id=ANY($1)`, pq.Array(ids))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id int64
		var name string
		if err = rows.Scan(&id, &name); err != nil {
			return nil, err
		}
		out[id] = name
	}
	return out, rows.Err()
}

func (r *Repository) SaveUser(ctx context.Context, u User) (User, error) {
	if strings.TrimSpace(u.Name) == "" || len([]rune(u.Name)) > 100 || len([]rune(u.Department)) > 100 || len(u.Email) > 200 || len(u.DingTalkUnionID) > 128 || strings.TrimSpace(u.DingTalkUnionID) != u.DingTalkUnionID {
		return User{}, ErrInvalid
	}
	if u.Email != "" && (!strings.Contains(u.Email, "@") || strings.ContainsAny(u.Email, " \t\n")) {
		return User{}, ErrInvalid
	}
	tx, err := r.DB.BeginTx(ctx, nil)
	if err != nil {
		return User{}, err
	}
	defer tx.Rollback()
	if u.ID > 0 && !u.IsActive {
		var pending bool
		if err = tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM approval_tasks WHERE approver_id=$1 AND status='PENDING')`, u.ID).Scan(&pending); err != nil {
			return User{}, err
		}
		if pending {
			return User{}, ErrUserBusy
		}
	}
	if u.ID == 0 {
		err = tx.QueryRowContext(ctx, `INSERT INTO approval_users(name,department,email,dingtalk_union_id,is_active) VALUES($1,$2,$3,$4,$5) RETURNING id`, strings.TrimSpace(u.Name), strings.TrimSpace(u.Department), strings.TrimSpace(u.Email), u.DingTalkUnionID, u.IsActive).Scan(&u.ID)
	} else {
		var result sql.Result
		result, err = tx.ExecContext(ctx, `UPDATE approval_users SET name=$2,department=$3,email=$4,dingtalk_union_id=$5,is_active=$6,updated_at=now() WHERE id=$1`, u.ID, strings.TrimSpace(u.Name), strings.TrimSpace(u.Department), strings.TrimSpace(u.Email), u.DingTalkUnionID, u.IsActive)
		if err == nil {
			var n int64
			n, err = result.RowsAffected()
			if n == 0 {
				return User{}, ErrNotFound
			}
		}
	}
	if err != nil {
		return User{}, dbError(err)
	}
	if u.ID == 1 && !u.IsActive {
		return User{}, ErrInvalid
	}
	if _, err = tx.ExecContext(ctx, `DELETE FROM approval_user_roles WHERE user_id=$1`, u.ID); err != nil {
		return User{}, err
	}
	seen := map[string]bool{}
	for _, code := range u.RoleCodes {
		if seen[code] {
			return User{}, ErrInvalid
		}
		seen[code] = true
		var roleID int64
		if err = tx.QueryRowContext(ctx, `SELECT id FROM approval_roles WHERE code=$1 AND is_active`, code).Scan(&roleID); err != nil {
			return User{}, ErrInvalid
		}
		if _, err = tx.ExecContext(ctx, `INSERT INTO approval_user_roles(user_id,role_id) VALUES($1,$2)`, u.ID, roleID); err != nil {
			return User{}, err
		}
	}
	if err = tx.Commit(); err != nil {
		return User{}, dbError(err)
	}
	return u, nil
}

func (r *Repository) ListRoles(ctx context.Context) ([]Role, error) {
	rows, err := r.DB.QueryContext(ctx, `SELECT r.id,r.code,r.name,r.description,r.is_active,count(ur.user_id) FROM approval_roles r LEFT JOIN approval_user_roles ur ON ur.role_id=r.id GROUP BY r.id ORDER BY r.id LIMIT 1000`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Role{}
	for rows.Next() {
		var role Role
		if err = rows.Scan(&role.ID, &role.Code, &role.Name, &role.Description, &role.IsActive, &role.UserCount); err != nil {
			return nil, err
		}
		out = append(out, role)
	}
	return out, rows.Err()
}

func (r *Repository) SaveRole(ctx context.Context, role Role) (Role, error) {
	if !fieldNamePattern.MatchString(role.Code) || strings.TrimSpace(role.Name) == "" || len([]rune(role.Name)) > 100 || len([]rune(role.Description)) > 300 {
		return Role{}, ErrInvalid
	}
	if role.ID == 0 {
		err := r.DB.QueryRowContext(ctx, `INSERT INTO approval_roles(code,name,description,is_active) VALUES($1,$2,$3,$4) RETURNING id`, role.Code, strings.TrimSpace(role.Name), strings.TrimSpace(role.Description), role.IsActive).Scan(&role.ID)
		return role, dbError(err)
	}
	result, err := r.DB.ExecContext(ctx, `UPDATE approval_roles SET name=$3,description=$4,is_active=$5,updated_at=now() WHERE id=$1 AND code=$2`, role.ID, role.Code, strings.TrimSpace(role.Name), strings.TrimSpace(role.Description), role.IsActive)
	if err != nil {
		return Role{}, dbError(err)
	}
	n, err := result.RowsAffected()
	if err != nil {
		return Role{}, err
	}
	if n == 0 {
		return Role{}, ErrNotFound
	}
	return role, nil
}

type InstanceFilter struct {
	Category, Status, Query, Scope string
	Page, PageSize                 int
	Principal                      Principal
}

func (r *Repository) ListInstances(ctx context.Context, f InstanceFilter) (InstancePage, error) {
	if f.Scope == "" {
		f.Scope = "all"
	}
	if f.Page < 1 {
		f.Page = 1
	}
	if f.PageSize < 1 || f.PageSize > 100 {
		f.PageSize = 20
	}
	if f.Scope != "all" && f.Scope != "mine" && f.Scope != "todo" {
		return InstancePage{}, ErrInvalid
	}
	if f.Category != "" && f.Category != "ADMIN" && f.Category != "HR" && f.Category != "FINANCE" && f.Category != "PROJECT" {
		return InstancePage{}, ErrInvalid
	}
	if f.Status != "" && f.Status != "PENDING" && f.Status != "APPROVED" && f.Status != "REJECTED" && f.Status != "CANCELED" {
		return InstancePage{}, ErrInvalid
	}
	if len(f.Query) > 100 {
		return InstancePage{}, ErrInvalid
	}
	filter := ` FROM approval_instances i LEFT JOIN approval_users u ON u.id=i.applicant_id WHERE ($1='' OR i.category=$1) AND ($2='' OR i.status=$2) AND ($3='' OR i.title ILIKE '%'||$3||'%' OR i.biz_type ILIKE '%'||$3||'%') AND ($4='all' OR ($4='mine' AND i.applicant_id=$5) OR ($4='todo' AND EXISTS(SELECT 1 FROM approval_tasks t WHERE t.instance_id=i.id AND t.approver_id=$5 AND t.status='PENDING'))) AND ($6 OR i.applicant_id=$5 OR EXISTS(SELECT 1 FROM approval_tasks t WHERE t.instance_id=i.id AND t.approver_id=$5))`
	args := []any{f.Category, f.Status, strings.TrimSpace(f.Query), f.Scope, f.Principal.ID, f.Principal.Admin}
	page := InstancePage{Items: []InstanceRow{}, Page: f.Page, PageSize: f.PageSize}
	if err := r.DB.QueryRowContext(ctx, `SELECT count(*)`+filter, args...).Scan(&page.Total); err != nil {
		return page, err
	}
	rows, err := r.DB.QueryContext(ctx, `SELECT i.id,i.title,i.biz_type,i.category,i.applicant_id,COALESCE(u.name,i.applicant_id::text),i.status,i.created_at,i.current_step,i.snapshot_nodes`+filter+` ORDER BY i.created_at DESC,i.id DESC LIMIT $7 OFFSET $8`, append(args, f.PageSize, (f.Page-1)*f.PageSize)...)
	if err != nil {
		return page, err
	}
	defer rows.Close()
	for rows.Next() {
		var item InstanceRow
		var step int
		var raw []byte
		if err = rows.Scan(&item.ID, &item.Title, &item.BizType, &item.Category, &item.ApplicantID, &item.ApplicantName, &item.Status, &item.CreatedAt, &step, &raw); err != nil {
			return page, err
		}
		var nodes []SnapshotNode
		if err = json.Unmarshal(raw, &nodes); err != nil {
			return page, fmt.Errorf("decode snapshot: %w", err)
		}
		if item.Status == "PENDING" && step > 0 && step <= len(nodes) {
			item.CurrentNode = nodes[step-1].Name
		}
		page.Items = append(page.Items, item)
	}
	return page, rows.Err()
}
