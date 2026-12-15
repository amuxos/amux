package cli

import (
	"context"
	"encoding/json"
	"net/url"
	"sort"
	"strings"
	"time"

	"github.com/amuxos/amux/internal/task"
	pb "github.com/amuxos/amux/internal/transport/pbgen"
)

type taskUsage struct {
	Input        int64 `json:"input_tokens"`
	Output       int64 `json:"output_tokens"`
	Total        int64 `json:"total_tokens"`
	Calls        int64 `json:"calls"`
	TokenSamples int   `json:"token_samples"`
	CallSamples  int   `json:"call_samples"`
}

func (u *taskUsage) add(m *task.RunMetering) {
	if m == nil {
		return
	}
	if t := m.Tokens; t != nil && t.Valid() {
		u.Input += t.Input
		u.Output += t.Output
		u.Total += t.Input + t.Output
		u.TokenSamples++
	}
	if m.Calls > 0 && m.Calls <= 1<<53-1 {
		u.Calls += m.Calls
		u.CallSamples++
	}
}

type taskModelStatistics struct {
	Model string    `json:"model"`
	Tasks int       `json:"tasks"`
	Usage taskUsage `json:"usage"`
}

type taskStatisticsBucket struct {
	Usage  taskUsage `json:"usage"`
	Start  time.Time `json:"start"`
	Total  int       `json:"total"`
	Failed int       `json:"failed"`
}

type taskFailureLink struct {
	ID          string      `json:"id"`
	Status      task.Status `json:"status"`
	Profile     string      `json:"profile,omitempty"`
	RequestedAt time.Time   `json:"requested_at"`
}

type taskStatistics struct {
	Usage           taskUsage              `json:"usage"`
	Models          []*taskModelStatistics `json:"models"`
	ModelSamples    int                    `json:"model_samples"`
	Start           time.Time              `json:"start"`
	End             time.Time              `json:"end"`
	Total           int                    `json:"total"`
	Succeeded       int                    `json:"succeeded"`
	Failed          int                    `json:"failed"`
	TimedOut        int                    `json:"timed_out"`
	Cancelled       int                    `json:"cancelled"`
	Unfinished      int                    `json:"unfinished"`
	DurationSamples int                    `json:"duration_samples"`
	P50Millis       *int64                 `json:"p50_ms"`
	P95Millis       *int64                 `json:"p95_ms"`
	Buckets         []taskStatisticsBucket `json:"buckets"`
	Failures        []taskFailureLink      `json:"recent_failures"`
}

func (b *consoleBackend) consoleStatistics(ctx context.Context, query url.Values) (map[string]any, error) {
	window, step := 24*time.Hour, time.Hour
	switch query.Get("range") {
	case "", "24h":
	case "7d":
		window, step = 7*24*time.Hour, 24*time.Hour
	case "30d":
		window, step = 30*24*time.Hour, 24*time.Hour
	default:
		return nil, consoleInvalid("invalid_field", "range")
	}
	if b.tasks == nil {
		return nil, consoleInvalid("backend_unavailable", "")
	}
	end := time.Now().UTC()
	start := end.Add(-window)
	resp, err := b.tasks.ListSubtasks(ctx, &pb.ListSubtasksRequest{StatisticsSinceUnix: start.Unix()})
	if err != nil {
		return nil, err
	}
	if resp == nil {
		return nil, consoleInvalid("backend_response_invalid", "")
	}
	report, err := summarizeTaskStatistics(resp.TasksJson, start, end, step)
	if err != nil {
		return nil, err
	}
	return map[string]any{"report": report, "reporting_runtimes": resp.ReportingRuntimes, "connected_runtimes": resp.ConnectedRuntimes}, nil
}

func summarizeTaskStatistics(rows [][]byte, start, end time.Time, step time.Duration) (*taskStatistics, error) {
	report := &taskStatistics{Start: start, End: end, Failures: []taskFailureLink{}}
	for at := start; at.Before(end); at = at.Add(step) {
		report.Buckets = append(report.Buckets, taskStatisticsBucket{Start: at})
	}
	var durations []int64
	models := make(map[string]*taskModelStatistics)
	for _, raw := range rows {
		var run task.RunStatistic
		if err := json.Unmarshal(raw, &run); err != nil || run.ID == "" {
			return nil, consoleInvalid("backend_response_invalid", "")
		}
		// Older Runtimes can return their full task list. Apply the exact
		// half-open window here for both old and second-resolution stores.
		if run.RequestedAt.Before(start) || !run.RequestedAt.Before(end) {
			continue
		}
		bucket := &report.Buckets[run.RequestedAt.Sub(start)/step]
		bucket.Total++
		report.Total++
		model := ""
		if run.Metering != nil {
			model = strings.TrimSpace(run.Metering.Model)
		}
		if model != "" {
			report.ModelSamples++
		}
		group := models[model]
		if group == nil {
			group = &taskModelStatistics{Model: model}
			models[model] = group
			report.Models = append(report.Models, group)
		}
		group.Tasks++
		group.Usage.add(run.Metering)
		bucket.Usage.add(run.Metering)
		report.Usage.add(run.Metering)
		switch run.Status {
		case task.StatusSucceeded:
			report.Succeeded++
		case task.StatusFailed, task.StatusTimedOut:
			report.Failed++
			bucket.Failed++
			if run.Status == task.StatusTimedOut {
				report.TimedOut++
			}
			profile := run.AgentProfile
			if profile == "" {
				profile = run.AgentType
			}
			report.Failures = append(report.Failures, taskFailureLink{ID: run.ID, Status: run.Status, Profile: profile, RequestedAt: run.RequestedAt})
		case task.StatusCancelled:
			report.Cancelled++
		default:
			report.Unfinished++
		}
		if run.Status.IsTerminal() && !run.StartedAt.IsZero() && !run.FinishedAt.Before(run.StartedAt) {
			durations = append(durations, run.FinishedAt.Sub(run.StartedAt).Milliseconds())
		}
	}
	sort.Slice(report.Models, func(i, j int) bool {
		a, b := report.Models[i], report.Models[j]
		if a.Usage.Total != b.Usage.Total {
			return a.Usage.Total > b.Usage.Total
		}
		if a.Usage.Calls != b.Usage.Calls {
			return a.Usage.Calls > b.Usage.Calls
		}
		if a.Tasks != b.Tasks {
			return a.Tasks > b.Tasks
		}
		return a.Model < b.Model
	})
	sort.Slice(report.Failures, func(i, j int) bool {
		if report.Failures[i].RequestedAt.Equal(report.Failures[j].RequestedAt) {
			return report.Failures[i].ID < report.Failures[j].ID
		}
		return report.Failures[i].RequestedAt.After(report.Failures[j].RequestedAt)
	})
	report.Failures = report.Failures[:min(5, len(report.Failures))]
	report.DurationSamples = len(durations)
	if n := len(durations); n > 0 {
		sort.Slice(durations, func(i, j int) bool { return durations[i] < durations[j] })
		report.P50Millis = &durations[(n*50-1)/100]
		report.P95Millis = &durations[(n*95-1)/100]
	}
	return report, nil
}
