package approval

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"
)

var (
	ErrInvalid   = errors.New("invalid request")
	ErrForbidden = errors.New("forbidden")
	ErrNotFound  = errors.New("not found")
	ErrConflict  = errors.New("approval state changed")
	ErrExpired   = errors.New("approval link expired")
	ErrUserBusy  = errors.New("user has pending approval tasks")
)

type Condition struct {
	Field string `json:"field"`
	Op    string `json:"op"`
	Value any    `json:"value"`
}
type Node struct {
	Step           int               `json:"step"`
	Name           string            `json:"name"`
	Type           string            `json:"type"`
	ApproverType   string            `json:"approver_type"`
	Targets        []json.RawMessage `json:"targets"`
	ConditionLogic string            `json:"condition_logic"`
	Conditions     []Condition       `json:"conditions"`
	FormSchema     []Field           `json:"form_schema,omitempty"`
}
type Approver struct {
	ID   int64  `json:"id"`
	Name string `json:"name"`
}
type SnapshotNode struct {
	Step         int        `json:"step"`
	TemplateStep int        `json:"template_step"`
	Name         string     `json:"name"`
	Type         string     `json:"type"`
	Approvers    []Approver `json:"approvers"`
	FormSchema   []Field    `json:"form_schema,omitempty"`
}
type Field struct {
	Name      string   `json:"name"`
	Label     string   `json:"label"`
	Type      string   `json:"type"`
	Required  bool     `json:"required"`
	Options   []string `json:"options,omitempty"`
	MaxFiles  int      `json:"max_files,omitempty"`
	MaxSizeMB int      `json:"max_size_mb,omitempty"`
}

// InitiationPermission limits who may see and start an active template.
// Admins always retain access. Existing templates default to ALL.
type InitiationPermission struct {
	Mode      string   `json:"mode"`
	UserIDs   []int64  `json:"user_ids"`
	RoleCodes []string `json:"role_codes"`
}
type Template struct {
	ID         int64                `json:"id"`
	Name       string               `json:"name"`
	BizType    string               `json:"biz_type"`
	Category   string               `json:"category"`
	Priority   int                  `json:"priority"`
	Nodes      []Node               `json:"nodes"`
	FormSchema []Field              `json:"form_schema"`
	Permission InitiationPermission `json:"permission_config"`
	IsActive   bool                 `json:"is_active"`
	CreatedAt  time.Time            `json:"created_at"`
	UpdatedAt  time.Time            `json:"updated_at"`
}
type FormDefinition struct {
	TemplateID int64   `json:"template_id"`
	Name       string  `json:"name"`
	BizType    string  `json:"biz_type"`
	Category   string  `json:"category"`
	Fields     []Field `json:"fields"`
}
type Instance struct {
	ID                 int64          `json:"id"`
	TemplateID         int64          `json:"template_id"`
	BizType            string         `json:"biz_type"`
	Category           string         `json:"category"`
	BizID              int64          `json:"biz_id"`
	Title              string         `json:"title"`
	ApplicantID        int64          `json:"applicant_id"`
	FormData           map[string]any `json:"form_data"`
	SnapshotNodes      []SnapshotNode `json:"snapshot_nodes"`
	SnapshotFormSchema []Field        `json:"snapshot_form_schema"`
	CurrentStep        int            `json:"current_step"`
	Status             string         `json:"status"`
	CreatedAt          time.Time      `json:"created_at"`
	UpdatedAt          time.Time      `json:"updated_at"`
}
type AttachmentMeta struct {
	ID          string `json:"id"`
	Filename    string `json:"filename"`
	ContentType string `json:"content_type"`
	SizeBytes   int64  `json:"size_bytes"`
}
type Attachment struct {
	AttachmentMeta
	UploaderID int64
	InstanceID *int64
	ExpiresAt  time.Time
	Data       []byte
}
type Task struct {
	ID             int64          `json:"id"`
	InstanceID     int64          `json:"instance_id"`
	StepOrder      int            `json:"step_order"`
	NodeName       string         `json:"node_name"`
	ApproverID     int64          `json:"approver_id"`
	Status         string         `json:"status"`
	Comment        *string        `json:"comment"`
	ActionData     map[string]any `json:"action_data"`
	HandledAt      *time.Time     `json:"handled_at"`
	CreatedAt      time.Time      `json:"created_at"`
	TokenExpiresAt *time.Time     `json:"token_expires_at,omitempty"`
}
type MyTask struct {
	Task
	Title   string `json:"title"`
	BizType string `json:"biz_type"`
	BizID   int64  `json:"biz_id"`
}
type User struct {
	ID              int64    `json:"id"`
	Name            string   `json:"name"`
	Department      string   `json:"department"`
	Email           string   `json:"email"`
	DingTalkUnionID string   `json:"dingtalk_union_id"`
	IsActive        bool     `json:"is_active"`
	RoleCodes       []string `json:"role_codes"`
}
type Role struct {
	ID          int64  `json:"id"`
	Code        string `json:"code"`
	Name        string `json:"name"`
	Description string `json:"description"`
	IsActive    bool   `json:"is_active"`
	UserCount   int    `json:"user_count"`
}
type InstanceRow struct {
	ID            int64     `json:"id"`
	Title         string    `json:"title"`
	BizType       string    `json:"biz_type"`
	Category      string    `json:"category"`
	ApplicantID   int64     `json:"applicant_id"`
	ApplicantName string    `json:"applicant_name"`
	CurrentNode   string    `json:"current_node"`
	Status        string    `json:"status"`
	CreatedAt     time.Time `json:"created_at"`
}
type InstancePage struct {
	Items    []InstanceRow `json:"items"`
	Total    int           `json:"total"`
	Page     int           `json:"page"`
	PageSize int           `json:"page_size"`
}
type Detail struct {
	Instance    Instance         `json:"instance"`
	Tasks       []Task           `json:"tasks"`
	Attachments []AttachmentMeta `json:"attachments"`
}
type Principal struct {
	ID    int64
	Admin bool
}
type Authenticator interface {
	Authenticate(context.Context, string) (Principal, error)
}
type RoleResolver interface {
	ResolveRole(context.Context, string) ([]Approver, error)
}
type FieldRegistry interface {
	Fields(context.Context, string) ([]Field, error)
}

// ApprovalCallback executes in the same transaction as the status change.
// Implementations should update business rows through tx; do not perform network I/O here.
type ApprovalCallback interface {
	OnStatusChange(context.Context, *sql.Tx, Instance) error
}
type Notifier interface {
	Pending(context.Context, Instance, []Task) error
}
type NoopCallback struct{}

func (NoopCallback) OnStatusChange(context.Context, *sql.Tx, Instance) error { return nil }

type NoopNotifier struct{}

func (NoopNotifier) Pending(context.Context, Instance, []Task) error { return nil }

type StaticFields map[string][]Field

func (s StaticFields) Fields(_ context.Context, biz string) ([]Field, error) {
	f, ok := s[biz]
	if !ok {
		return nil, ErrNotFound
	}
	return f, nil
}
