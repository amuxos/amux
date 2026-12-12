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
