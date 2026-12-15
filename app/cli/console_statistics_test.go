package cli

import (
	"encoding/json"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/amuxos/amux/internal/task"
)

func TestConsoleStatisticsCohortAndPercentiles(t *testing.T) {
	start := time.Date(2026, 1, 2, 12, 30, 0, 0, time.UTC)
	end := start.Add(24 * time.Hour)
	var rows [][]byte
	add := func(id string, status task.Status, at, began, finished time.Time) {
		raw, err := json.Marshal(task.TaskRun{ID: id, Status: status, RequestedAt: at, StartedAt: began, FinishedAt: finished, Task: "private prompt", Error: "private error"})
		if err != nil {
			t.Fatal(err)
		}
		rows = append(rows, raw)
	}
	add("too-early", task.StatusFailed, start.Add(-time.Nanosecond), start, end)
	add("too-late", task.StatusFailed, end, end, end)
	add("ok", task.StatusSucceeded, start, start, start.Add(time.Second))
	add("timeout", task.StatusTimedOut, start.Add(time.Hour), start.Add(time.Hour), start.Add(time.Hour+8*time.Second))
	add("bad", task.StatusFailed, end.Add(-time.Second), time.Time{}, end)
	add("cancel", task.StatusCancelled, start, start, start)
	add("reversed", task.StatusCancelled, start, end, start)
	add("waiting", task.StatusWaitingPermission, start, start, time.Time{})
	report, err := summarizeTaskStatistics(rows, start, end, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if report.Total != 6 || report.Succeeded != 1 || report.Failed != 2 || report.TimedOut != 1 || report.Cancelled != 2 || report.Unfinished != 1 {
		t.Fatalf("outcomes: %+v", report)
	}
	if report.DurationSamples != 3 || *report.P50Millis != 1000 || *report.P95Millis != 8000 {
		t.Fatalf("durations: %+v", report)
	}
	if len(report.Buckets) != 24 || report.Buckets[0].Total != 4 || report.Buckets[1].Failed != 1 || report.Buckets[2].Total != 0 || report.Buckets[23].Failed != 1 {
		t.Fatalf("buckets: %v", report.Buckets)
	}
	if len(report.Failures) != 2 || report.Failures[0].ID != "bad" || report.Failures[1].ID != "timeout" {
		t.Fatalf("failures: %v", report.Failures)
	}
	body, _ := json.Marshal(report)
	if strings.Contains(string(body), "private") || strings.Contains(string(body), "execution_identity") {
		t.Fatalf("unexpected detail in report: %s", body)
	}
}

func TestConsoleStatisticsRangesAndEmptySample(t *testing.T) {
	consoleTestOperator(t)
	b := &consoleBackend{tasks: &consoleOverviewTasks{}}
	for window, count := range map[string]int{"": 24, "24h": 24, "7d": 7, "30d": 30} {
		value, err := b.Snapshot(t.Context(), "statistics", url.Values{"range": {window}})
		if err != nil {
			t.Fatal(err)
		}
		r := value.(map[string]any)["report"].(*taskStatistics)
		if r.P50Millis != nil || r.P95Millis != nil || len(r.Buckets) != count || r.Total != 0 {
			t.Fatalf("%q: %+v", window, r)
		}
	}
	if _, err := b.Snapshot(t.Context(), "statistics", url.Values{"range": {"all"}}); err == nil {
		t.Fatal("accepted unbounded range")
	}
	b.tasks = &consoleOverviewTasks{raw: [][]byte{[]byte("invalid")}}
	if _, err := b.Snapshot(t.Context(), "statistics", nil); err == nil {
		t.Fatal("invalid history reported as empty")
	}
}

func TestConsoleStatisticsModelUsage(t *testing.T) {
	start := time.Unix(1000, 0)
	var rows [][]byte
	add := func(id, model string, hour int, calls int64, tokens *task.TokenCounts) {
		r := task.RunStatistic{ID: id, Status: task.StatusSucceeded, RequestedAt: start.Add(time.Duration(hour) * time.Hour), Metering: &task.RunMetering{Model: model, Calls: calls, Tokens: tokens}}
		raw, _ := json.Marshal(r)
		rows = append(rows, raw)
	}
	add("outside", "hidden", 2, 9, &task.TokenCounts{Input: 123})
	add("a", "alpha", 0, 2, &task.TokenCounts{Input: 20, Output: 5})
	add("b", "beta", 1, 1, &task.TokenCounts{Input: 50, Output: 10})
	add("c", "alpha", 1, 1, &task.TokenCounts{})
	add("d", "", 1, 0, &task.TokenCounts{Input: 5, Output: 2})
	add("e", "", 0, 0, nil)
	add("f", "model-only", 0, 0, &task.TokenCounts{Output: -5})
	r, err := summarizeTaskStatistics(rows, start, start.Add(2*time.Hour), time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if r.Total != 6 || r.ModelSamples != 4 || r.Usage != (taskUsage{Input: 75, Output: 17, Total: 92, Calls: 4, TokenSamples: 4, CallSamples: 3}) {
		t.Fatalf("usage: %+v", r)
	}
	if len(r.Models) != 4 || r.Models[0].Model != "beta" || r.Models[1].Tasks != 2 || r.Models[1].Usage.TokenSamples != 2 || r.Models[2].Model != "" || r.Models[2].Usage.Total != 7 || r.Models[3].Usage.TokenSamples != 0 {
		t.Fatalf("model aggregation: %+v", r.Models)
	}
	if r.Buckets[0].Usage.Total != 25 || r.Buckets[1].Usage.Total != 67 || r.Buckets[1].Usage.Calls != 2 {
		t.Fatalf("interval aggregation: %+v", r.Buckets)
	}
}
