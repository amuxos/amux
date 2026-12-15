package task

import (
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/amuxos/amux/internal/agentstream"
	"github.com/amuxos/amux/internal/store"
)

func TestMeteringScopedToSubmittedTurn(t *testing.T) {
	db, err := store.Open(filepath.Join(t.TempDir(), "runtime.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	s := NewSQLStore(db)
	first := json.RawMessage(`{"input_tokens":10,"output_tokens":2,"cumulative_input_tokens":5010,"cumulative_output_tokens":702,"cached_input_tokens":8,"reasoning_output_tokens":2,"raw":"secret"}`)
	next := json.RawMessage(`{"input_tokens":10,"output_tokens":2,"cumulative_input_tokens":5020,"cumulative_output_tokens":704}`)
	ctrl := &fakeController{}
	ctrl.onCreate = func(c *fakeChild) {
		c.effectiveModel = "model-A"
		c.onSubmit = func(c *fakeChild, _ string) {
			c.emit(agentstream.Event{Turn: &agentstream.TurnRef{ID: "mailbox"}, Body: agentstream.UsageObserved{Usage: next}})
			for _, raw := range []json.RawMessage{first, first, next} {
				c.emit(agentstream.Event{Body: agentstream.UsageObserved{Usage: raw}})
			}
			c.emit(agentstream.Event{Body: agentstream.ResultObserved{Text: "secret", Usage: next}})
			c.emit(turnDone("end_turn"))
		}
	}
	r, err := NewRunner(Options{AmuxDir: t.TempDir(), Store: s, Events: s, Control: ctrl, DefaultTimeout: 3 * time.Second, NativeResult: func(string) bool { return true }})
	if err != nil {
		t.Fatal(err)
	}
	run, err := r.Submit(Spec{Agent: "codex", Task: "secret"}, "", "", 0)
	if err != nil {
		t.Fatal(err)
	}
	final := waitTerminal(t, r, run.ID)
	if final.Status != StatusSucceeded {
		t.Fatalf("%+v", final)
	}
	ctrl.last().effectiveModel = "model-B"
	rows, err := s.StatisticsSince(t.Context(), time.Unix(1, 0))
	if err != nil || len(rows) != 1 {
		t.Fatalf("rows: %v %v", rows, err)
	}
	m := rows[0].Metering
	if m == nil || m.Model != "model-A" || m.Calls != 2 || m.Tokens == nil || *m.Tokens != (TokenCounts{20, 4}) {
		t.Fatalf("snapshot: %+v", m)
	}
	raw, _ := json.Marshal(rows)
	if strings.Contains(string(raw), "secret") || strings.Contains(string(raw), "usage_json") || strings.Contains(string(raw), "cumulative") {
		t.Fatalf("unsafe statistics: %s", raw)
	}
}

func TestMeteringCoverageAndResets(t *testing.T) {
	last := `{"input_tokens":12,"output_tokens":3}`
	cumulative := `{"input_tokens":12,"output_tokens":3,"cumulative_input_tokens":912,"cumulative_output_tokens":83}`
	cases := []struct {
		name, agent string
		frames      []string
		tokens      *TokenCounts
		calls       int64
		model       string
	}{
		{"missing", "codex", nil, nil, 0, "launch"},
		{"partial", "codex", []string{`{"input_tokens":12}`}, nil, 0, "launch"},
		{"zero", "codex", []string{`{"input_tokens":0,"output_tokens":0}`}, &TokenCounts{}, 1, "launch"},
		{"final duplicate", "codex", []string{last, last}, &TokenCounts{12, 3}, 1, "launch"},
		{"counter regression", "codex", []string{cumulative, `{"input_tokens":1,"output_tokens":1,"cumulative_input_tokens":2,"cumulative_output_tokens":90}`}, nil, 0, "launch"},
		{"incomplete snapshots", "codex", []string{cumulative, last}, nil, 0, "launch"},
		{"no scope", "other", []string{last}, nil, 0, "launch"},
		{"compatible", "other", []string{cumulative, cumulative}, &TokenCounts{12, 3}, 1, "launch"},
		{"negative", "codex", []string{`{"input_tokens":2,"output_tokens":-1}`}, nil, 0, "launch"},
		{"claude cache", "claude", []string{`{"input_tokens":2,"cache_read_input_tokens":40,"cache_creation_input_tokens":6,"output_tokens":3,"observed_calls":3,"observed_model":"actual"}`}, &TokenCounts{48, 3}, 3, "actual"},
		{"mixed models", "claude", []string{`{"observed_calls":2,"observed_model":""}`}, nil, 2, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			m := turnMeter{RunMetering: RunMetering{Model: "launch"}}
			for _, raw := range tc.frames {
				m.observe(tc.agent, []byte(raw))
			}
			got := m.finish(nil)
			if got.Model != tc.model || got.Calls != tc.calls || (got.Tokens == nil) != (tc.tokens == nil) || got.Tokens != nil && *got.Tokens != *tc.tokens {
				t.Fatalf("meter: %+v, tokens %+v", got, got.Tokens)
			}
		})
	}
}

func TestLegacyMeteringDoesNotBillPersistentThread(t *testing.T) {
	db, err := store.Open(filepath.Join(t.TempDir(), "runtime.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	for _, s := range []Store{NewMemStore(), NewSQLStore(db)} {
		for _, mode := range []Mode{ModePersistent, ModeEphemeral} {
			run := &TaskRun{ID: string(mode), Mode: mode, AgentType: "codex", RequestedAt: time.Unix(12, 0), Result: &TaskResult{UsageJson: []byte(`{"input_tokens":10,"output_tokens":3,"cumulative_input_tokens":510,"cumulative_output_tokens":23}`)}}
			if err := s.Save(run); err != nil {
				t.Fatal(err)
			}
		}
		rows, err := s.StatisticsSince(t.Context(), time.Unix(1, 0))
		if err != nil || len(rows) != 2 {
			t.Fatalf("%v %v", rows, err)
		}
		for _, row := range rows {
			m := row.Metering
			if row.ID == string(ModePersistent) {
				if m != nil {
					t.Fatalf("counted shared thread: %+v", m)
				}
			} else if m == nil || m.Model != "" || m.Calls != 0 || m.Tokens == nil || *m.Tokens != (TokenCounts{510, 23}) {
				t.Fatalf("legacy: %+v", m)
			}
		}
	}
}
