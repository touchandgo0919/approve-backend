package approval

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"regexp"
	"strconv"
	"strings"
	"time"
)

var fieldNamePattern = regexp.MustCompile(`^[a-zA-Z][a-zA-Z0-9_]{0,49}$`)

func ValidateFormSchema(fields []Field) error {
	if len(fields) > 50 {
		return fmt.Errorf("%w: form has too many fields", ErrInvalid)
	}
	seen := map[string]bool{}
	for _, f := range fields {
		if !fieldNamePattern.MatchString(f.Name) || seen[f.Name] || strings.TrimSpace(f.Label) == "" || len([]rune(f.Label)) > 100 {
			return fmt.Errorf("%w: invalid or duplicate form field", ErrInvalid)
		}
		seen[f.Name] = true
		switch f.Type {
		case "string", "textarea", "number", "boolean", "date":
			if len(f.Options) > 0 || f.MaxFiles != 0 || f.MaxSizeMB != 0 {
				return fmt.Errorf("%w: field %q has invalid options", ErrInvalid, f.Name)
			}
		case "select", "radio", "multi_select":
			if len(f.Options) == 0 || len(f.Options) > 50 || f.MaxFiles != 0 || f.MaxSizeMB != 0 {
				return fmt.Errorf("%w: invalid options for %q", ErrInvalid, f.Name)
			}
			options := map[string]bool{}
			for _, option := range f.Options {
				if strings.TrimSpace(option) == "" || len([]rune(option)) > 100 || options[option] {
					return fmt.Errorf("%w: duplicate or empty option", ErrInvalid)
				}
				options[option] = true
			}
		case "attachment":
			if f.MaxFiles < 1 || f.MaxFiles > 10 || f.MaxSizeMB < 1 || f.MaxSizeMB > 10 || len(f.Options) > 0 {
				return fmt.Errorf("%w: invalid attachment limits", ErrInvalid)
			}
		default:
			return fmt.Errorf("%w: unsupported field type %q", ErrInvalid, f.Type)
		}
	}
	return nil
}

func attachmentIDs(v any) ([]string, bool) {
	switch a := v.(type) {
	case []string:
		return a, true
	case []any:
		out := make([]string, 0, len(a))
		for _, item := range a {
			id, ok := item.(string)
			if !ok {
				return nil, false
			}
			out = append(out, id)
		}
		return out, true
	default:
		return nil, false
	}
}

func validFieldValue(f Field, v any) bool {
	switch f.Type {
	case "number":
		_, ok := number(v)
		return ok
	case "string", "textarea":
		_, ok := v.(string)
		return ok
	case "date":
		s, ok := v.(string)
		if !ok {
			return false
		}
		tm, err := time.Parse("2006-01-02", s)
		return err == nil && tm.Format("2006-01-02") == s
	case "select", "radio":
		s, ok := v.(string)
		if !ok {
			return false
		}
		for _, option := range f.Options {
			if s == option {
				return true
			}
		}
		return false
	case "multi_select":
		values, ok := stringValues(v)
		if !ok || len(values) > len(f.Options) {
			return false
		}
		allowed := map[string]bool{}
		for _, option := range f.Options {
			allowed[option] = true
		}
		seen := map[string]bool{}
		for _, value := range values {
			if !allowed[value] || seen[value] {
				return false
			}
			seen[value] = true
		}
		return true
	case "boolean":
		_, ok := v.(bool)
		return ok
	case "attachment":
		ids, ok := attachmentIDs(v)
		if !ok || len(ids) > f.MaxFiles {
			return false
		}
		for _, id := range ids {
			if len(id) != 43 {
				return false
			}
		}
		return true
	default:
		return false
	}
}

func ValidateFormData(fields []Field, form map[string]any) error {
	if form == nil {
		return fmt.Errorf("%w: form_data required", ErrInvalid)
	}
	allowed := map[string]Field{}
	for _, f := range fields {
		allowed[f.Name] = f
		v, present := form[f.Name]
		missing := !present || v == nil
		if !missing {
			if s, ok := v.(string); ok && strings.TrimSpace(s) == "" {
				missing = true
			}
			if f.Type == "attachment" || f.Type == "multi_select" {
				ids, ok := attachmentIDs(v)
				missing = ok && len(ids) == 0
			}
		}
		if f.Required && missing {
			return fmt.Errorf("%w: %s is required", ErrInvalid, f.Label)
		}
		if !missing && !validFieldValue(f, v) {
			return fmt.Errorf("%w: invalid form_data field %q", ErrInvalid, f.Name)
		}
	}
	for name := range form {
		if _, ok := allowed[name]; !ok {
			return fmt.Errorf("%w: unknown form_data field %q", ErrInvalid, name)
		}
	}
	return nil
}

func stringValues(v any) ([]string, bool) {
	switch values := v.(type) {
	case []string:
		return values, true
	case []any:
		out := make([]string, 0, len(values))
		for _, item := range values {
			s, ok := item.(string)
			if !ok {
				return nil, false
			}
			out = append(out, s)
		}
		return out, true
	default:
		return nil, false
	}
}

func number(v any) (float64, bool) {
	switch n := v.(type) {
	case json.Number:
		f, e := n.Float64()
		return f, e == nil && !math.IsNaN(f) && !math.IsInf(f, 0)
	case float64:
		return n, !math.IsNaN(n) && !math.IsInf(n, 0)
	case float32:
		return float64(n), !math.IsNaN(float64(n)) && !math.IsInf(float64(n), 0)
	case int:
		return float64(n), true
	case int64:
		return float64(n), true
	default:
		return 0, false
	}
}

func equal(a, b any) bool {
	if x, ok := number(a); ok {
		y, ok := number(b)
		return ok && x == y
	}
	switch x := a.(type) {
	case string:
		y, ok := b.(string)
		return ok && x == y
	case bool:
		y, ok := b.(bool)
		return ok && x == y
	default:
		return false
	}
}

func evaluateCondition(c Condition, form map[string]any) (bool, error) {
	actual, exists := form[c.Field]
	if !exists || actual == nil {
		return false, nil
	}
	switch c.Op {
	case "==":
		return equal(actual, c.Value), nil
	case "!=":
		return !equal(actual, c.Value), nil
	case ">", ">=", "<", "<=":
		x, okX := number(actual)
		y, okY := number(c.Value)
		if !okX || !okY {
			return false, fmt.Errorf("%w: numeric comparison on %s", ErrInvalid, c.Field)
		}
		switch c.Op {
		case ">":
			return x > y, nil
		case ">=":
			return x >= y, nil
		case "<":
			return x < y, nil
		default:
			return x <= y, nil
		}
	case "in":
		values, ok := c.Value.([]any)
		if !ok {
			return false, fmt.Errorf("%w: in requires an array", ErrInvalid)
		}
		for _, v := range values {
			if equal(actual, v) {
				return true, nil
			}
		}
		return false, nil
	case "contains":
		values, ok := stringValues(actual)
		if !ok {
			return false, fmt.Errorf("%w: contains requires multiple choices", ErrInvalid)
		}
		for _, value := range values {
			if equal(value, c.Value) {
				return true, nil
			}
		}
		return false, nil
	default:
		return false, fmt.Errorf("%w: unsupported operator %q", ErrInvalid, c.Op)
	}
}

func nodeMatches(n Node, form map[string]any) (bool, error) {
	if len(n.Conditions) == 0 {
		return true, nil
	}
	for _, c := range n.Conditions {
		match, err := evaluateCondition(c, form)
		if err != nil {
			return false, err
		}
		if n.ConditionLogic == "AND" && !match {
			return false, nil
		}
		if n.ConditionLogic == "OR" && match {
			return true, nil
		}
	}
	return n.ConditionLogic == "AND", nil
}

func ValidateNodes(nodes []Node, fields []Field) error {
	if len(nodes) == 0 || len(nodes) > 50 {
		return fmt.Errorf("%w: nodes must contain 1-50 steps", ErrInvalid)
	}
	allowed := map[string]Field{}
	for _, f := range fields {
		allowed[f.Name] = f
	}
	for i, n := range nodes {
		if n.Step != i+1 || strings.TrimSpace(n.Name) == "" || len([]rune(n.Name)) > 100 {
			return fmt.Errorf("%w: invalid step or node name at %d", ErrInvalid, i+1)
		}
		if n.Type != "OR" && n.Type != "AND" {
			return fmt.Errorf("%w: invalid node type", ErrInvalid)
		}
		if n.ApproverType != "ROLE" && n.ApproverType != "USER" {
			return fmt.Errorf("%w: invalid approver type", ErrInvalid)
		}
		if len(n.Targets) == 0 || len(n.Targets) > 100 {
			return fmt.Errorf("%w: targets must contain 1-100 entries", ErrInvalid)
		}
		if n.ConditionLogic != "AND" && n.ConditionLogic != "OR" {
			return fmt.Errorf("%w: invalid condition logic", ErrInvalid)
		}
		if len(n.Conditions) > 20 {
			return fmt.Errorf("%w: too many conditions", ErrInvalid)
		}
		if err := ValidateFormSchema(n.FormSchema); err != nil {
			return err
		}
		for _, raw := range n.Targets {
			if n.ApproverType == "USER" {
				var id int64
				if json.Unmarshal(raw, &id) != nil || id <= 0 {
					return fmt.Errorf("%w: invalid user target", ErrInvalid)
				}
			} else {
				var role string
				if json.Unmarshal(raw, &role) != nil || strings.TrimSpace(role) == "" {
					return fmt.Errorf("%w: invalid role target", ErrInvalid)
				}
			}
		}
		for _, c := range n.Conditions {
			f, ok := allowed[c.Field]
			if !ok {
				return fmt.Errorf("%w: field %q is not registered", ErrInvalid, c.Field)
			}
			if f.Type == "attachment" {
				return fmt.Errorf("%w: attachment fields cannot be conditions", ErrInvalid)
			}
			if f.Type == "multi_select" && c.Op != "contains" {
				return fmt.Errorf("%w: multiple choices require contains", ErrInvalid)
			}
			switch c.Op {
			case "==", "!=", "in":
			case "contains":
				if f.Type != "multi_select" {
					return fmt.Errorf("%w: contains requires multiple choices", ErrInvalid)
				}
			case ">", ">=", "<", "<=":
				if f.Type != "number" {
					return fmt.Errorf("%w: field %q is not numeric", ErrInvalid, c.Field)
				}
			default:
				return fmt.Errorf("%w: invalid operator", ErrInvalid)
			}
			if c.Op == "in" {
				a, ok := c.Value.([]any)
				if !ok || len(a) == 0 {
					return fmt.Errorf("%w: in requires values", ErrInvalid)
				}
				for _, v := range a {
					if !validConditionValue(f, v) {
						return fmt.Errorf("%w: invalid condition value", ErrInvalid)
					}
				}
			} else if !validConditionValue(f, c.Value) {
				return fmt.Errorf("%w: invalid condition value", ErrInvalid)
			}
		}
	}
	return nil
}

func validConditionValue(f Field, v any) bool {
	if f.Type == "select" || f.Type == "radio" || f.Type == "multi_select" {
		s, ok := v.(string)
		if !ok {
			return false
		}
		for _, option := range f.Options {
			if s == option {
				return true
			}
		}
		return false
	}
	return validFieldValue(f, v)
}

func Evaluate(ctx context.Context, nodes []Node, form map[string]any, fields []Field, roles RoleResolver) ([]SnapshotNode, error) {
	if err := ValidateNodes(nodes, fields); err != nil {
		return nil, err
	}
	if err := ValidateFormData(fields, form); err != nil {
		return nil, err
	}
	result := make([]SnapshotNode, 0, len(nodes))
	for _, n := range nodes {
		match, err := nodeMatches(n, form)
		if err != nil {
			return nil, err
		}
		if !match {
			continue
		}
		approvers := []Approver{}
		seen := map[int64]bool{}
		for _, raw := range n.Targets {
			var found []Approver
			if n.ApproverType == "USER" {
				var id int64
				_ = json.Unmarshal(raw, &id)
				found = []Approver{{ID: id, Name: strconv.FormatInt(id, 10)}}
			} else {
				if roles == nil {
					return nil, fmt.Errorf("%w: role resolver not configured", ErrInvalid)
				}
				var role string
				_ = json.Unmarshal(raw, &role)
				found, err = roles.ResolveRole(ctx, role)
				if err != nil {
					return nil, err
				}
			}
			for _, p := range found {
				if p.ID <= 0 {
					return nil, fmt.Errorf("%w: invalid resolved approver", ErrInvalid)
				}
				if !seen[p.ID] {
					if p.Name == "" {
						p.Name = strconv.FormatInt(p.ID, 10)
					}
					approvers = append(approvers, p)
					seen[p.ID] = true
				}
			}
		}
		if len(approvers) == 0 {
			return nil, fmt.Errorf("%w: node %q has no approvers", ErrInvalid, n.Name)
		}
		if len(approvers) > 100 {
			return nil, fmt.Errorf("%w: node %q has too many approvers", ErrInvalid, n.Name)
		}
		result = append(result, SnapshotNode{Step: len(result) + 1, TemplateStep: n.Step, Name: n.Name, Type: n.Type, Approvers: approvers, FormSchema: n.FormSchema})
	}
	return result, nil
}
