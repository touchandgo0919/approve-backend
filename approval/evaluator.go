package approval

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"strconv"
	"strings"
)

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
			switch c.Op {
			case "==", "!=", "in":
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
					if !validFieldValue(f.Type, v) {
						return fmt.Errorf("%w: invalid condition value", ErrInvalid)
					}
				}
			} else if !validFieldValue(f.Type, c.Value) {
				return fmt.Errorf("%w: invalid condition value", ErrInvalid)
			}
		}
	}
	return nil
}

func validFieldValue(t string, v any) bool {
	switch t {
	case "number":
		_, ok := number(v)
		return ok
	case "string":
		_, ok := v.(string)
		return ok
	case "boolean":
		_, ok := v.(bool)
		return ok
	default:
		return false
	}
}

func Evaluate(ctx context.Context, nodes []Node, form map[string]any, fields []Field, roles RoleResolver) ([]SnapshotNode, error) {
	if err := ValidateNodes(nodes, fields); err != nil {
		return nil, err
	}
	if form == nil {
		return nil, fmt.Errorf("%w: form_data required", ErrInvalid)
	}
	for _, f := range fields {
		if value, present := form[f.Name]; present && value != nil && !validFieldValue(f.Type, value) {
			return nil, fmt.Errorf("%w: invalid form_data field %q", ErrInvalid, f.Name)
		}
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
		result = append(result, SnapshotNode{Step: len(result) + 1, TemplateStep: n.Step, Name: n.Name, Type: n.Type, Approvers: approvers})
	}
	return result, nil
}
