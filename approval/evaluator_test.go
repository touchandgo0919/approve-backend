package approval

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
)

func raw(v string) json.RawMessage { return json.RawMessage(v) }
func TestEvaluateConditionsAndSnapshot(t *testing.T) {
	nodes := []Node{
		{Step: 1, Name: "manager", Type: "OR", ApproverType: "USER", Targets: []json.RawMessage{raw("1001")}, ConditionLogic: "AND"},
		{Step: 2, Name: "finance", Type: "AND", ApproverType: "USER", Targets: []json.RawMessage{raw("1001"), raw("1002")}, ConditionLogic: "AND", Conditions: []Condition{{Field: "amount", Op: ">=", Value: json.Number("5000")}, {Field: "category", Op: "in", Value: []any{"hardware", "contract"}}}},
		{Step: 3, Name: "other", Type: "OR", ApproverType: "USER", Targets: []json.RawMessage{raw("1003")}, ConditionLogic: "OR", Conditions: []Condition{{Field: "amount", Op: "<", Value: json.Number("100")}, {Field: "category", Op: "==", Value: "other"}}},
	}
	fields := []Field{{Name: "amount", Type: "number"}, {Name: "category", Type: "string"}}
	got, err := Evaluate(context.Background(), nodes, map[string]any{"amount": json.Number("5000.0"), "category": "hardware"}, fields, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0].Step != 1 || got[1].Step != 2 || got[1].TemplateStep != 2 || len(got[1].Approvers) != 2 {
		t.Fatalf("unexpected snapshot: %+v", got)
	}
	got, err = Evaluate(context.Background(), nodes, map[string]any{"amount": json.Number("200"), "category": "other"}, fields, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[1].TemplateStep != 3 || got[1].Step != 2 {
		t.Fatalf("filtered steps must be renumbered: %+v", got)
	}
}
func TestConditionNumericAndMissing(t *testing.T) {
	tests := []struct {
		op   string
		want bool
	}{{"==", true}, {"!=", false}, {">", false}, {">=", true}, {"<", false}, {"<=", true}, {"in", true}}
	for _, tt := range tests {
		value := any(json.Number("5000.0"))
		if tt.op == "in" {
			value = []any{json.Number("5000")}
		}
		got, err := evaluateCondition(Condition{Field: "amount", Op: tt.op, Value: value}, map[string]any{"amount": float64(5000)})
		if err != nil || got != tt.want {
			t.Errorf("%s: got %v, %v", tt.op, got, err)
		}
	}
	got, err := evaluateCondition(Condition{Field: "missing", Op: "!=", Value: "x"}, map[string]any{})
	if err != nil || got {
		t.Fatal("missing field must not match")
	}
}
func TestValidateRejectsUnknownFieldAndInvalidOperator(t *testing.T) {
	base := Node{Step: 1, Name: "x", Type: "OR", ApproverType: "USER", Targets: []json.RawMessage{raw("1")}, ConditionLogic: "AND", Conditions: []Condition{{Field: "secret", Op: "==", Value: "x"}}}
	if ValidateNodes([]Node{base}, []Field{{Name: "amount", Type: "number"}}) == nil {
		t.Fatal("unknown field accepted")
	}
	base.Conditions = []Condition{{Field: "amount", Op: "contains", Value: 5}}
	if ValidateNodes([]Node{base}, []Field{{Name: "amount", Type: "number"}}) == nil {
		t.Fatal("invalid operator accepted")
	}
}
func TestEvaluateRejectsInvalidFormFieldType(t *testing.T) {
	nodes := []Node{{Step: 1, Name: "finance", Type: "OR", ApproverType: "USER", Targets: []json.RawMessage{raw("1")}, ConditionLogic: "AND", Conditions: []Condition{{Field: "amount", Op: "!=", Value: json.Number("5000")}}}}
	_, err := Evaluate(context.Background(), nodes, map[string]any{"amount": "five thousand"}, []Field{{Name: "amount", Type: "number"}}, nil)
	if err == nil {
		t.Fatal("invalid numeric form field accepted")
	}
}

func TestCustomFormValidation(t *testing.T) {
	fields := []Field{
		{Name: "amount", Label: "金额", Type: "number", Required: true},
		{Name: "category", Label: "类别", Type: "select", Required: true, Options: []string{"hardware", "travel"}},
		{Name: "receipt", Label: "票据", Type: "attachment", Required: true, MaxFiles: 2, MaxSizeMB: 5},
	}
	if err := ValidateFormSchema(fields); err != nil {
		t.Fatal(err)
	}
	id := strings.Repeat("x", 43)
	good := map[string]any{"amount": json.Number("0"), "category": "hardware", "receipt": []any{id}}
	if err := ValidateFormData(fields, good); err != nil {
		t.Fatal(err)
	}
	for label, bad := range map[string]map[string]any{
		"missing required": {"amount": 1, "category": "hardware"},
		"unknown field":    {"amount": 1, "category": "hardware", "receipt": []any{id}, "secret": "extra"},
		"invalid option":   {"amount": 1, "category": "other", "receipt": []any{id}},
		"too many files":   {"amount": 1, "category": "hardware", "receipt": []any{id, id, id}},
	} {
		if err := ValidateFormData(fields, bad); err == nil {
			t.Errorf("%s was accepted", label)
		}
	}
	duplicate := append([]Field{}, fields...)
	duplicate[1].Name = "amount"
	if ValidateFormSchema(duplicate) == nil {
		t.Fatal("duplicate field accepted")
	}
	fields[2].MaxSizeMB = 11
	if ValidateFormSchema(fields) == nil {
		t.Fatal("oversized attachment setting accepted")
	}
}
