package coordinator

import (
	"encoding/json"
	"errors"
	"testing"
)

func TestDecisionBoundaries(t *testing.T) {
	v := View{Current: "general", Mode: "auto", Profiles: []Profile{{Ref: "general"}, {Ref: "review"}}, Message: "核对一份账单，检查排班，再生成汇总", Runs: []Run{{ID: "live", Open: true, Status: "running"}, {ID: "queued", Open: true, Status: "pending"}, {ID: "done", Status: "succeeded"}}}
	for _, tc := range []struct {
		name    string
		actions string
		valid   bool
	}{
		{"status", `[{"action":"status"}]`, true},
		{"clarify", `[{"action":"clarify"}]`, true},
		{"unknown", `[{"action":"exec"}]`, false},
		{"empty", `[]`, false},
		{"wrong session", `[{"action":"cancel","target":"other"}]`, false},
		{"cancel done", `[{"action":"cancel","target":"done"}]`, false},
		{"cancel queued", `[{"action":"cancel","target":"queued"}]`, true},
		{"continue", `[{"action":"append","target":"done"}]`, true},
		{"correct", `[{"action":"correct","target":"live"}]`, true},
		{"no steer into future", `[{"action":"correct","target":"queued"}]`, false},
		{"expert", `[{"action":"create","profile":"review"}]`, true},
		{"invented expert", `[{"action":"create","profile":"other"}]`, false},
		{"no authority fields", `[{"action":"create","run_as":"admin"}]`, false},
		{"no arbitrary execution", `[{"action":"create","text":"核对一份账单"},{"action":"create","text":"run something else"}]`, false},
		{"partial action", `[{"action":"clarify","text":"核对一份账单"},{"action":"create","text":"检查排班"}]`, false},
		{"two experts", `[{"action":"create","text":"核对一份账单"},{"action":"create","text":"检查排班","profile":"review"},{"action":"create","text":"再生成汇总","after":[1,2]}]`, true},
		{"self dependency", `[{"action":"create","after":[1]}]`, false},
		{"bad dependency", `[{"action":"status","text":"核对一份账单"},{"action":"create","text":"检查排班","after":[1]}]`, false},
		{"duplicate", `[{"action":"create","text":"检查排班"},{"action":"create","text":"检查排班"}]`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := Decode([]byte(`{"actions":`+tc.actions+"}"), v)
			if (err == nil) != tc.valid {
				t.Fatal(tc.name, err)
			}
		})
	}
	for _, mode := range []string{"fixed", "preferred", "auto"} {
		v.Mode = mode
		plan, err := Decode([]byte(`{"actions":[{"action":"create","profile":"review","once":true,"text":"untrusted rewrite"}]}`), v)
		if mode == "fixed" {
			if !errors.Is(err, ErrPlan) {
				t.Fatal("fixed permitted handoff")
			}
			continue
		}
		if err != nil || plan.Actions[0].Once || plan.Actions[0].Text != v.Message {
			t.Fatal(mode, plan, err)
		}
	}
	v.Partial = true
	if _, err := Decode([]byte(`{"actions":[{"action":"cancel","target":"live"}]}`), v); err == nil {
		t.Fatal("partial snapshot mutated")
	}
	v.Message = "按一次性任务执行"
	plan, err := Decode([]byte(`{"actions":[{"action":"create","once":true}]}`), v)
	if err != nil || !plan.Actions[0].Once {
		t.Fatal(plan, err)
	}
	prefix, _ := json.Marshal(v)
	v.Message = "new"
	next, _ := json.Marshal(v)
	if string(prefix[:len(prefix)-len("按一次性任务执行")-2]) != string(next[:len(next)-len("new")-2]) {
		t.Fatal("volatile data in stable prefix")
	}
}
