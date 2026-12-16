package task

import (
	"context"
	"strings"
	"time"

	"github.com/amuxos/amux/internal/principal"
	"github.com/amuxos/amux/internal/store"
)

// BackgroundRun is the small projection used to recover work after context
// compaction. Only the Hub needs identity for authorization. Do not include
// results, tool output, credential references, or a complete transcript.
type BackgroundRun struct {
	ID                string                      `json:"id"`
	AgentInstanceID   string                      `json:"agent_instance_id"`
	ParentSessionID   string                      `json:"parent_session_id"`
	ExecutionIdentity principal.ExecutionIdentity `json:"execution_identity"`
	Status            Status                      `json:"status"`
	RequestedAt       time.Time                   `json:"requested_at"`
	Preview           string                      `json:"preview"`
}

func backgroundRun(t *TaskRun) BackgroundRun {
	preview := strings.Join(strings.Fields(NewRedactor().String(t.Task)), " ")
	if chars := []rune(preview); len(chars) > 120 {
		preview = string(chars[:120]) + "…"
	}
	return BackgroundRun{ID: t.ID, AgentInstanceID: t.AgentInstanceID, ParentSessionID: t.ParentSessionID,
		ExecutionIdentity: t.ExecutionIdentity, Status: t.Status, RequestedAt: t.RequestedAt, Preview: preview}
}

func (r *Runner) BackgroundRuns(ctx context.Context, parent string) ([]BackgroundRun, error) {
	return r.opts.Store.BackgroundRuns(ctx, parent)
}

func (m *MemStore) BackgroundRuns(ctx context.Context, parent string) ([]BackgroundRun, error) {
	runs, err := m.List()
	if err != nil {
		return nil, err
	}
	var out []BackgroundRun
	for _, run := range runs {
		if parent != "" && run.ParentSessionID == parent && run.Mode == ModePersistent && run.AgentInstanceID != "" {
			out = append(out, backgroundRun(run))
		}
	}
	return out, ctx.Err()
}

func (s *SQLStore) BackgroundRuns(ctx context.Context, parent string) ([]BackgroundRun, error) {
	// requested_at has second precision. Keep admission order for runs within
	// one second, including multiple follow-ups on a busy instance.
	rows, err := s.db.QueryContext(ctx, `SELECT id, agent_instance_id, parent_session_id,
        execution_identity_json, isolation_backend, status, requested_at, task
        FROM tasks WHERE parent_session_id=? AND parent_session_id<>'' AND mode='persistent'
        AND agent_instance_id<>'' ORDER BY requested_at,rowid`, parent)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []BackgroundRun
	for rows.Next() {
		var r store.TaskRow
		if err := rows.Scan(&r.ID, &r.AgentInstanceID, &r.ParentSessionID, &r.ExecutionIdentity,
			&r.IsolationBackend, &r.Status, &r.RequestedAt, &r.Task); err != nil {
			return nil, err
		}
		run, err := fromTaskRow(r)
		if err != nil {
			return nil, err
		}
		out = append(out, backgroundRun(run))
	}
	return out, rows.Err()
}
