package task

import (
	"context"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/amuxos/amux/internal/store"
)

// TestSQLStoreRoundTrip exercises the tasks table (migration 7) and the
// TaskRun <-> TaskRow mapping, including the JSON-marshaled result blob.
func TestSQLStoreRoundTrip(t *testing.T) {
	db, err := store.Open(filepath.Join(t.TempDir(), "runtime.db"))
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	defer db.Close()

	s := NewSQLStore(db)
	now := time.Unix(1700000000, 0)
	run := &TaskRun{
		ID:                "task-1",
		ParentSessionID:   "psess",
		ParentTaskID:      "parent-task",
		ParentTurnID:      "parent-turn",
		TurnID:            "child-turn",
		Mode:              ModePersistent,
		AgentInstanceID:   "agent-1",
		AgentType:         "claude",
		AgentProfile:      "team/reviewer",
		TargetID:          "local",
		ChildSessionId:    "child-1",
		ChildSessionName:  "sess-1",
		IsolationMode:     IsolationPrivateHome,
		CredentialProfile: "claude-short",
		CredentialProfiles: []string{
			"github",
			"slack",
		},
		PermissionPolicy:  PolicyAllow,
		WorkspacePolicy:   WorkspaceGitWorktree,
		ResultGranularity: GranularitySummary,
		SecurityLevel:     "weak",
		Status:            StatusSucceeded,
		Task:              "do the thing",
		TimeoutSeconds:    120,
		RequestedAt:       now,
		StartedAt:         now.Add(time.Second),
		FinishedAt:        now.Add(2 * time.Second),
		Result: &TaskResult{
			Status:       ResultOK,
			Summary:      "done",
			ChangedFiles: []ChangedFile{{Path: "a.go", ChangeType: ChangeModified}},
		},
	}
	if err := s.Save(run); err != nil {
		t.Fatalf("save: %v", err)
	}

	stats, err := s.StatisticsSince(t.Context(), now)
	if err != nil || len(stats) != 1 || stats[0].ID != run.ID || stats[0].ParentSessionID != run.ParentSessionID ||
		stats[0].AgentProfile != run.AgentProfile || !stats[0].FinishedAt.Equal(run.FinishedAt) {
		t.Fatalf("statistics projection: %+v, %v", stats, err)
	}
	if later, err := s.StatisticsSince(t.Context(), now.Add(time.Second)); err != nil || len(later) != 0 {
		t.Fatalf("statistics after submission: %+v, %v", later, err)
	}

	got, err := s.Get("task-1")
	if err != nil {
		t.Fatalf("get: %v", err)
	}
	if got.AgentType != "claude" || got.AgentProfile != "team/reviewer" || got.Status != StatusSucceeded || got.WorkspacePolicy != WorkspaceGitWorktree {
		t.Fatalf("mismatch: %+v", got)
	}
	if got.AgentInstanceID != run.AgentInstanceID || got.ParentTaskID != "parent-task" || got.ParentTurnID != "parent-turn" || got.TurnID != "child-turn" {
		t.Fatalf("turn provenance not round-tripped: %+v", got)
	}
	if got.Result == nil || got.Result.Summary != "done" || len(got.Result.ChangedFiles) != 1 {
		t.Fatalf("result not round-tripped: %+v", got.Result)
	}
	if !equalStrings(got.CredentialProfiles, []string{"github", "slack"}) {
		t.Fatalf("credential_profiles = %v, want [github slack]", got.CredentialProfiles)
	}
	if !got.RequestedAt.Equal(now) {
		t.Fatalf("requested_at = %v want %v", got.RequestedAt, now)
	}

	// Update in place (ON CONFLICT path).
	run.Status = StatusFailed
	run.Error = "boom"
	if err := s.Save(run); err != nil {
		t.Fatalf("resave: %v", err)
	}
	got, _ = s.Get("task-1")
	if got.Status != StatusFailed || got.Error != "boom" {
		t.Fatalf("update not applied: %+v", got)
	}

	list, err := s.List()
	if err != nil || len(list) != 1 {
		t.Fatalf("list: %v len=%d", err, len(list))
	}

	if err := s.Delete("task-1"); err != nil {
		t.Fatalf("delete: %v", err)
	}
	if _, err := s.Get("task-1"); err == nil {
		t.Fatal("expected not-found after delete")
	}
}

// TestSQLStoreDoesNotPersistFullTranscript guards the json:"-" decision on
// TaskResult.FullTranscript: a full transcript is large and lives in the task
// event log, so it must never round-trip through the store result_json column.
func TestSQLStoreDoesNotPersistFullTranscript(t *testing.T) {
	db, err := store.Open(filepath.Join(t.TempDir(), "runtime.db"))
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	defer db.Close()
	s := NewSQLStore(db)
	run := &TaskRun{
		ID:        "task-ft",
		AgentType: "claude",
		Status:    StatusSucceeded,
		Result: &TaskResult{
			Status:         ResultOK,
			Summary:        "done",
			FullTranscript: "the entire agent transcript that must not persist",
			DetailsRef:     "task-ft",
		},
	}
	if err := s.Save(run); err != nil {
		t.Fatalf("save: %v", err)
	}
	got, err := s.Get("task-ft")
	if err != nil {
		t.Fatalf("get: %v", err)
	}
	if got.Result == nil {
		t.Fatal("result missing")
	}
	if got.Result.FullTranscript != "" {
		t.Fatalf("full_transcript must not persist: %q", got.Result.FullTranscript)
	}
	if got.Result.Summary != "done" || got.Result.DetailsRef != "task-ft" {
		t.Fatalf("other result fields must round-trip: %+v", got.Result)
	}
}

// TestSessionOwnerTaskIdPersists verifies migration 6 added owner_task_id and
// that it round-trips through the session store.
func TestSessionOwnerTaskIdPersists(t *testing.T) {
	db, err := store.Open(filepath.Join(t.TempDir(), "runtime.db"))
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	defer db.Close()

	row := store.SessionRow{
		ID:          "s1",
		Name:        "child",
		AgentType:   "claude",
		State:       "running",
		OwnerTaskId: "task-1",
		CreatedAt:   1,
		UpdatedAt:   1,
	}
	if err := db.SaveSession(row); err != nil {
		t.Fatalf("save session: %v", err)
	}
	rows, err := db.AllSessions()
	if err != nil {
		t.Fatalf("all sessions: %v", err)
	}
	if len(rows) != 1 || rows[0].OwnerTaskId != "task-1" {
		t.Fatalf("owner_task_id not persisted: %+v", rows)
	}
}

func TestIDsByParentPagesOnlyRequestedSession(t *testing.T) {
	db, err := store.Open(filepath.Join(t.TempDir(), "tasks.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	for name, s := range map[string]Store{"memory": NewMemStore(), "sqlite": NewSQLStore(db)} {
		t.Run(name, func(t *testing.T) {
			for _, r := range []*TaskRun{{ID: "b", ParentSessionID: "other"}, {ID: "c", ParentSessionID: "wanted"}, {ID: "a", ParentSessionID: "wanted"}, {ID: "d", ParentSessionID: "wanted"}} {
				if err := s.Save(r); err != nil {
					t.Fatal(err)
				}
			}
			first, err := s.IDsByParent(context.Background(), "wanted", "", 2)
			if err != nil || !slices.Equal(first, []string{"a", "c"}) {
				t.Fatalf("first page %q: %v", first, err)
			}
			next, err := s.IDsByParent(context.Background(), "wanted", "c", 2)
			if err != nil || !slices.Equal(next, []string{"d"}) {
				t.Fatalf("next page %q: %v", next, err)
			}
		})
	}
}

func TestBackgroundRunsSurviveUpgradeAndRestart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "runtime.db")
	db, err := store.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	s := NewSQLStore(db)
	// Simulate a retained task on a database predating instance provenance.
	if err := s.Save(&TaskRun{ID: "legacy", ParentSessionID: "p", Mode: ModePersistent, ChildSessionName: "instance-do-not-guess"}); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("ALTER TABLE tasks DROP COLUMN agent_instance_id"); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	db, err = store.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	s = NewSQLStore(db)
	if got, err := s.Get("legacy"); err != nil || got.AgentInstanceID != "" {
		t.Fatalf("legacy=%+v err=%v", got, err)
	}
	for _, row := range []TaskRun{
		{ID: "z", AgentInstanceID: "i", ParentSessionID: "p", Mode: ModePersistent, Task: "compare  pricing\nGH_TOKEN=secret", Status: StatusRunning},
		{ID: "a", AgentInstanceID: "i", ParentSessionID: "p", Mode: ModePersistent, Task: strings.Repeat("需", 150), Status: StatusPending},
		{ID: "other", AgentInstanceID: "j", ParentSessionID: "other", Mode: ModePersistent, Task: "other account"},
		{ID: "temporary", ParentSessionID: "p", Mode: ModeEphemeral, Task: "one shot"},
	} {
		row.RequestedAt = time.Unix(12, 0)
		if err := s.Save(&row); err != nil {
			t.Fatal(err)
		}
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	db, err = store.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	s = NewSQLStore(db)
	rows, err := s.BackgroundRuns(t.Context(), "p")
	if err != nil || len(rows) != 2 || rows[0].ID != "z" || rows[0].AgentInstanceID != "i" || rows[1].ID != "a" ||
		rows[0].Preview != "compare pricing [REDACTED]" || len([]rune(rows[1].Preview)) != 121 {
		t.Fatalf("projection=%+v err=%v", rows, err)
	}
	if run, err := s.Get("a"); err != nil || run.AgentInstanceID != "i" {
		t.Fatalf("reopened=%+v err=%v", run, err)
	}
	if rows, err := s.BackgroundRuns(t.Context(), ""); err != nil || len(rows) != 0 {
		t.Fatal(rows, err)
	}
}
