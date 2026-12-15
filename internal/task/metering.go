package task

import (
	"encoding/json"
	"strings"

	"github.com/amuxos/amux/internal/adapter"
)

// RunMetering is a per-Turn snapshot. A nil Tokens or absent Calls means
// unmeasured. A measured zero-token Turn still has a non-nil Tokens.
type RunMetering struct {
	Model  string       `json:"model,omitempty"`
	Tokens *TokenCounts `json:"tokens,omitempty"`
	Calls  int64        `json:"calls,omitempty"`
}

type TokenCounts struct {
	Input  int64 `json:"input"`
	Output int64 `json:"output"`
}

// Bound untrusted counters before doing arithmetic or sending them to JS.
func (c TokenCounts) Valid() bool {
	const maxSafe = 1<<53 - 1
	return c.Input >= 0 && c.Output >= 0 && c.Input <= maxSafe-c.Output
}

type usageFrame struct {
	Input            *int64  `json:"input_tokens"`
	Output           *int64  `json:"output_tokens"`
	CumulativeInput  *int64  `json:"cumulative_input_tokens"`
	CumulativeOutput *int64  `json:"cumulative_output_tokens"`
	CacheRead        int64   `json:"cache_read_input_tokens"`
	CacheWrite       int64   `json:"cache_creation_input_tokens"`
	Calls            int64   `json:"observed_calls"`
	ObservedModel    *string `json:"observed_model"`
}

func tokenPair(in, out *int64) *TokenCounts {
	if in == nil || out == nil {
		return nil
	}
	c := TokenCounts{*in, *out}
	if !c.Valid() {
		return nil
	}
	return &c
}

func usesClaudeSDK(agent string) bool {
	a, err := adapter.Get(agent)
	return err == nil && a.Capabilities().Protocol == adapter.ProtocolClaudeSDKSidecar
}

func (u usageFrame) claudeTokens() *TokenCounts {
	c := tokenPair(u.Input, u.Output)
	// Claude's input excludes cache reads/writes. Codex's input already
	// includes cache hits, and its output includes reasoning.
	if c == nil || !(TokenCounts{u.CacheRead, u.CacheWrite}).Valid() {
		return nil
	}
	c.Input += u.CacheRead + u.CacheWrite
	if !c.Valid() {
		return nil
	}
	return c
}

// turnMeter only receives events after the runner's exact TurnID filter.
// Never look at an earlier task: mailbox prompts can run between two tasks.
type turnMeter struct {
	RunMetering
	previous *TokenCounts
	invalid  bool
}

func (m *turnMeter) observe(agent string, raw []byte) {
	if m.invalid {
		return
	}
	var u usageFrame
	if json.Unmarshal(raw, &u) != nil {
		m.invalid = true
		return
	}
	if usesClaudeSDK(agent) {
		m.Tokens = u.claudeTokens()
		if u.Calls > 0 && u.Calls <= 1<<53-1 {
			m.Calls = u.Calls
		}
		if u.ObservedModel != nil {
			m.Model = *u.ObservedModel
		}
		return
	}
	cumulative := tokenPair(u.CumulativeInput, u.CumulativeOutput)
	// ACP prompt counters have no guaranteed scope. Codex-compatible
	// providers also expose the standardized thread counters.
	if cumulative == nil && !adapter.IsCodexCompatible(agent) {
		return
	}
	last := tokenPair(u.Input, u.Output)
	if (u.CumulativeInput != nil || u.CumulativeOutput != nil) && cumulative == nil {
		m.invalid = true
		return
	}
	if m.Tokens == nil {
		if last == nil || cumulative != nil && (last.Input > cumulative.Input || last.Output > cumulative.Output) {
			m.invalid = true
			return
		}
		m.Tokens = last
		m.previous = cumulative
		m.Calls = 1
		return
	}
	if cumulative == nil || m.previous == nil {
		// With no thread counter a repeated final snapshot is still one
		// observation. Distinct snapshots cannot safely be summed.
		if cumulative != nil || m.previous != nil || last == nil || *last != *m.Tokens {
			m.invalid = true
		}
		return
	}
	if *cumulative == *m.previous {
		return
	}
	delta := TokenCounts{cumulative.Input - m.previous.Input, cumulative.Output - m.previous.Output}
	if !delta.Valid() || last != nil && (last.Input > delta.Input || last.Output > delta.Output) {
		m.invalid = true
		return
	}
	m.Tokens.Input += delta.Input
	m.Tokens.Output += delta.Output
	m.previous = cumulative
	m.Calls++
}

func (m *turnMeter) finish(red *Redactor) *RunMetering {
	if m.invalid {
		m.Tokens = nil
		m.Calls = 0
	}
	m.Model = redactStr(red, strings.TrimSpace(m.Model))
	if len(m.Model) > 256 || strings.ContainsAny(m.Model, "\r\n\x00") {
		m.Model = ""
	}
	return &m.RunMetering
}

// Metering also handles records from before per-Turn metering. Only a
// fresh ephemeral child has a thread total known to start at zero.
func (t *TaskRun) Metering() *RunMetering {
	if t.Result == nil {
		return nil
	}
	if t.Result.Metering != nil {
		return t.Result.Metering
	}
	var u usageFrame
	if json.Unmarshal(t.Result.UsageJson, &u) != nil {
		return nil
	}
	var tokens *TokenCounts
	switch {
	case usesClaudeSDK(t.AgentType):
		tokens = u.claudeTokens()
	case t.Mode == ModeEphemeral:
		tokens = tokenPair(u.CumulativeInput, u.CumulativeOutput)
	}
	if tokens == nil {
		return nil
	}
	return &RunMetering{Tokens: tokens}
}
