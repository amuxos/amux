package task

import (
	"context"
	"time"

	"github.com/amuxos/amux/internal/principal"
	"github.com/amuxos/amux/internal/store"
)

// RunStatistic is the list projection for reporting. The Hub needs the same
// provenance as a full TaskRun to apply its execution visibility policy.
type RunStatistic struct {
	Metering          *RunMetering                `json:"metering,omitempty"`
	ID                string                      `json:"id"`
	ParentSessionID   string                      `json:"parent_session_id,omitempty"`
	ExecutionIdentity principal.ExecutionIdentity `json:"execution_identity"`
	AgentProfile      string                      `json:"agent_profile,omitempty"`
	AgentType         string                      `json:"agent_type,omitempty"`
	Status            Status                      `json:"status"`
	RequestedAt       time.Time                   `json:"requested_at"`
	StartedAt         time.Time                   `json:"started_at"`
	FinishedAt        time.Time                   `json:"finished_at"`
}

func statisticOf(t *TaskRun) RunStatistic {
	return RunStatistic{Metering: t.Metering(), ID: t.ID, ParentSessionID: t.ParentSessionID, ExecutionIdentity: t.ExecutionIdentity,
		AgentProfile: t.AgentProfile, AgentType: t.AgentType, Status: t.Status,
		RequestedAt: t.RequestedAt, StartedAt: t.StartedAt, FinishedAt: t.FinishedAt}
}

func (m *MemStore) StatisticsSince(ctx context.Context, since time.Time) ([]RunStatistic, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	var out []RunStatistic
	for _, run := range m.tasks {
		if !run.RequestedAt.Before(since) {
			out = append(out, statisticOf(run))
		}
	}
	return out, ctx.Err()
}

func (s *SQLStore) StatisticsSince(ctx context.Context, since time.Time) ([]RunStatistic, error) {
	// Keep large result bodies and raw events out of the statistics path.
	// Older tasks only have a base64-encoded usage_json snapshot.
	rows, err := s.db.QueryContext(ctx, `SELECT id, parent_session_id, execution_identity_json, isolation_backend,
		agent_profile, agent_type, status, requested_at, started_at, finished_at, mode,
		CASE WHEN json_valid(result_json) THEN
			CASE WHEN json_type(result_json, '$.metering') = 'object'
				THEN json_object('metering', json_extract(result_json, '$.metering'))
				ELSE json_object('usage_json', json_extract(result_json, '$.usage_json')) END
		ELSE '' END FROM tasks WHERE requested_at >= ?`, since.Unix())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []RunStatistic
	for rows.Next() {
		var r store.TaskRow
		if err := rows.Scan(&r.ID, &r.ParentSessionID, &r.ExecutionIdentity, &r.IsolationBackend,
			&r.AgentProfile, &r.AgentType, &r.Status, &r.RequestedAt, &r.StartedAt, &r.FinishedAt, &r.Mode, &r.ResultJSON); err != nil {
			return nil, err
		}
		run, err := fromTaskRow(r) // Includes legacy identity migration, as in List.
		if err != nil {
			return nil, err
		}
		out = append(out, statisticOf(run))
	}
	return out, rows.Err()
}
