package routine

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/magicwubiao/magic-bot/internal/store"
	"github.com/magicwubiao/magic-bot/internal/tool"
)

func quietLogger() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }

func testDB(t *testing.T) *store.DB {
	t.Helper()
	db, err := store.Open(filepath.Join(t.TempDir(), "routine.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

func TestCronNext(t *testing.T) {
	loc := time.UTC
	cases := []struct {
		expr string
		from time.Time
		want time.Time
	}{
		{"0 9 * * 1-5", time.Date(2024, 1, 5, 9, 0, 0, 0, loc), time.Date(2024, 1, 8, 9, 0, 0, 0, loc)},
		{"0 9 * * 1-5", time.Date(2024, 1, 5, 8, 59, 30, 0, loc), time.Date(2024, 1, 5, 9, 0, 0, 0, loc)},
		{"@daily", time.Date(2024, 1, 1, 10, 0, 0, 0, loc), time.Date(2024, 1, 2, 0, 0, 0, 0, loc)},
		{"@hourly", time.Date(2024, 1, 1, 10, 30, 0, 0, loc), time.Date(2024, 1, 1, 11, 0, 0, 0, loc)},
		{"*/15 * * * *", time.Date(2024, 1, 1, 10, 7, 0, 0, loc), time.Date(2024, 1, 1, 10, 15, 0, 0, loc)},
		{"0 0 1 * *", time.Date(2024, 1, 15, 0, 0, 0, 0, loc), time.Date(2024, 2, 1, 0, 0, 0, 0, loc)},
		{"0 12 * * 0", time.Date(2024, 1, 7, 12, 0, 0, 0, loc), time.Date(2024, 1, 14, 12, 0, 0, 0, loc)},
		{"0 12 * * 7", time.Date(2024, 1, 7, 12, 0, 0, 0, loc), time.Date(2024, 1, 14, 12, 0, 0, 0, loc)},
		{"30 6 1,15 * *", time.Date(2024, 1, 2, 0, 0, 0, 0, loc), time.Date(2024, 1, 15, 6, 30, 0, 0, loc)},
		{"5-10/2 * * * *", time.Date(2024, 1, 1, 10, 11, 0, 0, loc), time.Date(2024, 1, 1, 11, 5, 0, 0, loc)},
	}
	for _, c := range cases {
		got, err := NextCron(c.expr, c.from)
		if err != nil {
			t.Errorf("%q from %s: %v", c.expr, c.from, err)
			continue
		}
		if !got.Equal(c.want) {
			t.Errorf("%q from %s: got %s want %s", c.expr, c.from, got, c.want)
		}
	}
	for _, bad := range []string{"", "1 2 3", "61 * * * *", "* * * * 9", "hello", "*/0 * * * *", "5-1 * * * *"} {
		if _, err := ParseCron(bad); err == nil {
			t.Errorf("ParseCron(%q) should fail", bad)
		}
	}
}

func TestServiceTriggerDeliversAndRecords(t *testing.T) {
	db := testDB(t)
	svc := New(db, quietLogger())
	svc.now = func() time.Time { return time.Date(2024, 1, 1, 9, 0, 0, 0, time.UTC) }

	var (
		mu        sync.Mutex
		gotConv   string
		gotPrompt string
		delivered []string
	)
	svc.SetRunner(func(_ context.Context, botName, convID, text string) (string, error) {
		mu.Lock()
		defer mu.Unlock()
		gotConv = botName + "|" + convID
		gotPrompt = text
		return "summary for " + text, nil
	})
	svc.SetDeliver(func(_ context.Context, platform, channelID, text string) error {
		mu.Lock()
		defer mu.Unlock()
		delivered = append(delivered, platform+"|"+channelID+"|"+text)
		return nil
	})

	r := &store.Routine{Bot: "assistant", Name: "Morning report", Prompt: "summarize {{event}}: {{payload}}",
		Event: "github.push", Platform: "telegram", ChannelID: "42", Enabled: true}
	if err := svc.Create(context.Background(), r); err != nil {
		t.Fatalf("create: %v", err)
	}
	if !strings.HasPrefix(r.ID, "rt-") {
		t.Errorf("routine id = %q", r.ID)
	}
	if r.NextRunAt != nil {
		t.Errorf("event-only routine should have no next run, got %v", r.NextRunAt)
	}

	run, err := svc.Trigger(context.Background(), r, "manual", "github.push", "")
	if err != nil {
		t.Fatalf("trigger: %v", err)
	}
	if run.Status != "ok" {
		t.Fatalf("run status = %q (err %q)", run.Status, run.Error)
	}
	mu.Lock()
	defer mu.Unlock()
	if gotConv != "assistant|routine:"+r.ID {
		t.Errorf("runner conv = %q", gotConv)
	}
	if !strings.Contains(gotPrompt, "github.push") {
		t.Errorf("prompt not expanded: %q", gotPrompt)
	}
	if len(delivered) != 1 || delivered[0] != "telegram|42|summary for "+gotPrompt {
		t.Errorf("delivered = %#v", delivered)
	}

	runs, err := db.ListRoutineRuns(context.Background(), r.ID, 10)
	if err != nil {
		t.Fatalf("list runs: %v", err)
	}
	if len(runs) != 1 || runs[0].Status != "ok" || !strings.Contains(runs[0].Output, "summary") {
		t.Errorf("runs = %+v", runs)
	}
}

func TestDryRunDoesNotDeliver(t *testing.T) {
	db := testDB(t)
	svc := New(db, quietLogger())
	svc.SetRunner(func(context.Context, string, string, string) (string, error) { return "out", nil })
	deliverCalled := false
	svc.SetDeliver(func(context.Context, string, string, string) error {
		deliverCalled = true
		return nil
	})
	r := &store.Routine{Bot: "assistant", Name: "dry", Prompt: "hi", Event: "manual.test", DryRun: true, Platform: "http", ChannelID: "console", Enabled: true}
	if err := svc.Create(context.Background(), r); err != nil {
		t.Fatal(err)
	}
	run, err := svc.Trigger(context.Background(), r, "manual", "", "")
	if err != nil {
		t.Fatal(err)
	}
	if run.Status != "dry_run" {
		t.Errorf("status = %q, want dry_run", run.Status)
	}
	if deliverCalled {
		t.Error("dry run must not deliver")
	}
}

func TestIdempotentEventRuns(t *testing.T) {
	db := testDB(t)
	svc := New(db, quietLogger())
	svc.SetRunner(func(context.Context, string, string, string) (string, error) { return "ok", nil })
	r := &store.Routine{Bot: "assistant", Name: "events", Prompt: "run", Event: "github.*", Enabled: true}
	if err := svc.Create(context.Background(), r); err != nil {
		t.Fatal(err)
	}
	// Fire through the service; the run happens asynchronously.
	n, err := svc.Emit(context.Background(), "github.push", `{"ref":"main"}`, "delivery-1")
	if err != nil || n != 1 {
		t.Fatalf("Emit = (%d, %v), want (1, nil)", n, err)
	}
	deadline := time.Now().Add(3 * time.Second)
	for {
		runs, _ := db.ListRoutineRuns(context.Background(), r.ID, 10)
		if len(runs) == 1 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("event run did not complete")
		}
		time.Sleep(10 * time.Millisecond)
	}
	// Same idempotency key must be rejected.
	if _, err := svc.Trigger(context.Background(), r, "event", "github.push", r.ID+":delivery-1"); !errors.Is(err, store.ErrConflict) {
		t.Errorf("duplicate trigger err = %v, want ErrConflict", err)
	}
	// A different event name does not match.
	if n, _ := svc.Emit(context.Background(), "slack.message", "", ""); n != 0 {
		t.Errorf("Emit mismatch matched %d", n)
	}
}

func TestCronTickFiresDueRoutine(t *testing.T) {
	db := testDB(t)
	svc := New(db, quietLogger())
	base := time.Date(2024, 3, 1, 8, 59, 0, 0, time.UTC)
	svc.now = func() time.Time { return base }
	ran := make(chan string, 2)
	svc.SetRunner(func(_ context.Context, _, _, text string) (string, error) {
		ran <- text
		return "done", nil
	})
	r := &store.Routine{Bot: "assistant", Name: "daily", Prompt: "daily report", Cron: "0 9 * * *", Enabled: true}
	if err := svc.Create(context.Background(), r); err != nil {
		t.Fatal(err)
	}
	if r.NextRunAt == nil || !r.NextRunAt.Equal(time.Date(2024, 3, 1, 9, 0, 0, 0, time.UTC)) {
		t.Fatalf("next_run_at = %v", r.NextRunAt)
	}
	// Not due yet.
	svc.Tick(context.Background())
	select {
	case text := <-ran:
		t.Fatalf("routine fired early: %q", text)
	case <-time.After(30 * time.Millisecond):
	}
	// Move clock past the scheduled time.
	svc.now = func() time.Time { return time.Date(2024, 3, 1, 9, 0, 5, 0, time.UTC) }
	svc.Tick(context.Background())
	select {
	case text := <-ran:
		if text != "daily report" {
			t.Errorf("prompt = %q", text)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("due routine did not fire")
	}
	got, err := db.RoutineByID(context.Background(), r.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.NextRunAt == nil || !got.NextRunAt.Equal(time.Date(2024, 3, 2, 9, 0, 0, 0, time.UTC)) {
		t.Errorf("next_run_at after tick = %v", got.NextRunAt)
	}
}

func TestCreateValidation(t *testing.T) {
	svc := New(testDB(t), quietLogger())
	if err := svc.Create(context.Background(), &store.Routine{Name: "x", Cron: "* * * * *"}); err == nil {
		t.Error("missing prompt should fail")
	}
	if err := svc.Create(context.Background(), &store.Routine{Name: "x", Prompt: "hi"}); err == nil {
		t.Error("missing trigger should fail")
	}
	if err := svc.Create(context.Background(), &store.Routine{Name: "x", Prompt: "hi", Cron: "nope"}); err == nil {
		t.Error("bad cron should fail")
	}
}

func findTool(t *testing.T, tools []tool.Tool, name string) tool.Tool {
	t.Helper()
	for _, tl := range tools {
		if tl.Name() == name {
			return tl
		}
	}
	t.Fatalf("tool %q not found", name)
	return nil
}

func TestTools(t *testing.T) {
	db := testDB(t)
	svc := New(db, quietLogger())
	svc.SetRunner(func(_ context.Context, _, _, text string) (string, error) { return "ran:" + text, nil })
	tools := svc.Tools()
	ctx := tool.WithTurn(context.Background(), tool.Turn{BotName: "assistant", Platform: "telegram", ChannelID: "c1", UserID: "7"})

	create := findTool(t, tools, "routine_create")
	out, err := create.Execute(ctx, json.RawMessage(`{"name":"digest","prompt":"digest {{event}}","cron":"@daily"}`))
	if err != nil {
		t.Fatalf("routine_create: %v", err)
	}
	if !strings.Contains(out, "已创建例行任务") {
		t.Errorf("create output = %q", out)
	}
	list := findTool(t, tools, "routine_list")
	out, err = list.Execute(ctx, json.RawMessage(`{}`))
	if err != nil || !strings.Contains(out, "digest") {
		t.Errorf("routine_list = (%q, %v)", out, err)
	}
	rs, _ := db.ListRoutinesByBot(context.Background(), "assistant")
	if len(rs) != 1 || rs[0].Platform != "telegram" || rs[0].ChannelID != "c1" {
		t.Fatalf("stored routine = %+v", rs)
	}
	runNow := findTool(t, tools, "routine_run")
	out, err = runNow.Execute(ctx, json.RawMessage(`{"id":"`+rs[0].ID+`"}`))
	if err != nil || !strings.Contains(out, "ran:digest") {
		t.Errorf("routine_run = (%q, %v)", out, err)
	}
	del := findTool(t, tools, "routine_delete")
	if _, err := del.Execute(ctx, json.RawMessage(`{"id":"`+rs[0].ID+`"}`)); err != nil {
		t.Errorf("routine_delete: %v", err)
	}
	if _, err := db.RoutineByID(context.Background(), rs[0].ID); err == nil {
		t.Error("routine should be deleted")
	}
}

func TestToolsOwnerIsolation(t *testing.T) {
	db := testDB(t)
	svc := New(db, quietLogger())
	svc.SetRunner(func(_ context.Context, _, _, text string) (string, error) { return "ran:" + text, nil })
	tools := svc.Tools()
	as := func(uid string) context.Context {
		return tool.WithTurn(context.Background(), tool.Turn{BotName: "assistant", Platform: "http", ChannelID: "default", UserID: uid})
	}
	create := findTool(t, tools, "routine_create")
	if _, err := create.Execute(as("7"), json.RawMessage(`{"name":"mine","prompt":"hello","cron":"@daily"}`)); err != nil {
		t.Fatalf("create: %v", err)
	}
	rs, _ := db.ListRoutinesByOwnerBot(context.Background(), 7, "assistant")
	if len(rs) != 1 {
		t.Fatalf("owner 7 routines = %d", len(rs))
	}
	id := rs[0].ID
	// Owner 8 cannot list, run or delete owner 7's routine.
	list := findTool(t, tools, "routine_list")
	if out, err := list.Execute(as("8"), json.RawMessage(`{}`)); err != nil || strings.Contains(out, "mine") || strings.Contains(out, id) {
		t.Errorf("owner 8 sees other routines: %q (%v)", out, err)
	}
	runNow := findTool(t, tools, "routine_run")
	if _, err := runNow.Execute(as("8"), json.RawMessage(`{"id":"`+id+`"}`)); err == nil {
		t.Error("owner 8 should not run owner 7's routine")
	}
	del := findTool(t, tools, "routine_delete")
	if _, err := del.Execute(as("8"), json.RawMessage(`{"id":"`+id+`"}`)); err == nil {
		t.Error("owner 8 should not delete owner 7's routine")
	}
	if _, err := db.RoutineByID(context.Background(), id); err != nil {
		t.Fatal("routine was deleted by another owner")
	}
}
