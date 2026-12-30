package tool

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/magicwubiao/magic-bot/internal/schedule"
)

func TestParseWhen(t *testing.T) {
	now := time.Date(2026, 12, 30, 10, 0, 0, 0, time.Local)

	cases := []struct {
		in   string
		want time.Time
	}{
		{"10m", now.Add(10 * time.Minute)},
		{"2h", now.Add(2 * time.Hour)},
		{"11:00", time.Date(2026, 12, 30, 11, 0, 0, 0, time.Local)},
		{"09:00", time.Date(2026, 12, 31, 9, 0, 0, 0, time.Local)},
		{"2026-12-31 09:00", time.Date(2026, 12, 31, 9, 0, 0, 0, time.Local)},
		{"2026-12-31T09:30:00+08:00", time.Date(2026, 12, 31, 9, 30, 0, 0, time.FixedZone("", 8*3600))},
	}
	for _, tc := range cases {
		got, err := parseWhen(tc.in, now)
		if err != nil {
			t.Errorf("parseWhen(%q) err: %v", tc.in, err)
			continue
		}
		if !got.Equal(tc.want) {
			t.Errorf("parseWhen(%q) = %v, want %v", tc.in, got, tc.want)
		}
	}

	for _, bad := range []string{"", "0s", "-5m", "next monday", "25:99"} {
		if _, err := parseWhen(bad, now); err == nil {
			t.Errorf("parseWhen(%q) should fail", bad)
		}
	}
}

func TestRemindToolsFlow(t *testing.T) {
	sched, err := schedule.New(filepath.Join(t.TempDir(), "schedules.json"), discardLogger())
	if err != nil {
		t.Fatal(err)
	}
	reg := NewRegistry(discardLogger())
	for _, tl := range RemindTools(sched) {
		reg.Register(tl)
	}
	ctx := WithTurn(context.Background(), Turn{BotName: "a", Platform: "telegram", ChannelID: "42", ConvID: "telegram:42"})

	out := reg.Execute(ctx, "remind", json.RawMessage(`{"when":"10m","text":"喝水"}`))
	if !strings.Contains(out, "已设置提醒") {
		t.Fatalf("remind = %q", out)
	}
	jobs := sched.List("a", "telegram", "42")
	if len(jobs) != 1 || jobs[0].Text != "喝水" {
		t.Fatalf("jobs = %+v", jobs)
	}
	if d := time.Until(jobs[0].DueAt); d < 9*time.Minute || d > 11*time.Minute {
		t.Errorf("due in %v, want ~10m", d)
	}

	// No turn context -> error result for the model.
	if out := reg.Execute(context.Background(), "remind", json.RawMessage(`{"when":"10m","text":"x"}`)); !strings.HasPrefix(out, "error:") {
		t.Errorf("remind without turn = %q, want error", out)
	}

	list := reg.Execute(ctx, "list_reminders", nil)
	if !strings.Contains(list, "喝水") || !strings.Contains(list, jobs[0].ID) {
		t.Errorf("list = %q", list)
	}

	bad := reg.Execute(ctx, "cancel_reminder", json.RawMessage(`{"id":"r-nope"}`))
	if !strings.HasPrefix(bad, "error:") {
		t.Errorf("cancel unknown = %q", bad)
	}
	okOut := reg.Execute(ctx, "cancel_reminder", json.RawMessage(fmt.Sprintf(`{"id":%q}`, jobs[0].ID)))
	if !strings.Contains(okOut, "已取消提醒") {
		t.Errorf("cancel = %q", okOut)
	}
	if got := reg.Execute(ctx, "list_reminders", nil); !strings.Contains(got, "没有待触发的提醒") {
		t.Errorf("list after cancel = %q", got)
	}
}
