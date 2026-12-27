package hub

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/hongdou9022/wecom-hub/internal/store"
)

func TestDailyBriefDefaultsEmptySkipAndSend(t *testing.T) {
	e := newEnv(t, nil)
	defer e.st.Close()
	ctx := context.Background()
	now := time.Date(2026, 12, 27, 7, 0, 0, 0, e.h.Loc)
	e.h.NowFunc = func() time.Time { return now }
	e.h.OnAuthenticated(ctx)

	def := e.h.GetDailyBriefSetting("a")
	if def.Enabled || def.Time != "07:30" || !def.IncludeReminders || !def.IncludeTodos || !def.IncludeAnniversaries {
		t.Fatalf("default brief setting=%+v", def)
	}
	// 默认关闭：调度器到点也不能发送
	e.h.ProcessDailyBrief(ctx)
	if len(e.app.sent) != 0 {
		t.Fatalf("default-disabled brief must not send: %v", e.app.sent)
	}

	// 非法时间/空内容组合被拒绝
	if _, err := e.h.SaveDailyBriefSetting("a", DailyBriefSetting{Enabled: true, Time: "25:99"}); err == nil {
		t.Fatal("bad time should fail")
	}
	saved, err := e.h.SaveDailyBriefSetting("a", DailyBriefSetting{
		Enabled: true, Time: "07:30",
		IncludeReminders: true, IncludeTodos: true, IncludeAnniversaries: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if saved.NextAt != time.Date(2026, 12, 27, 7, 30, 0, 0, e.h.Loc).Unix() {
		t.Fatalf("next_at=%d", saved.NextAt)
	}

	// 到点但当天没有内容：不推送，并顺延到次日 07:30
	now = time.Date(2026, 12, 27, 7, 31, 0, 0, e.h.Loc)
	e.h.ProcessDailyBrief(ctx)
	if len(e.app.sent) != 0 {
		t.Fatalf("empty brief must not send: %v", e.app.sent)
	}
	afterSkip := e.h.GetDailyBriefSetting("a")
	wantNextDay := time.Date(2026, 12, 28, 7, 30, 0, 0, e.h.Loc).Unix()
	if afterSkip.NextAt != wantNextDay {
		t.Fatalf("empty skip next_at=%d want=%d", afterSkip.NextAt, wantNextDay)
	}

	// 写入今日内容：本人提醒、指派给本人的今日/逾期待办、未指派且本人创建的今日待办、今日纪念日
	rid, err := e.st.AddReminder(store.AddReminderParams{
		Creator: "a", TargetUserID: "a", TargetName: "甲", Content: "十点开会",
		DueAt: time.Date(2026, 12, 27, 10, 0, 0, 0, e.h.Loc).Unix(),
	})
	if err != nil {
		t.Fatal(err)
	}
	_ = rid
	if _, err := e.st.AddTodo(store.AddTodoParams{Creator: "a", Title: "交房租", AssigneeUserID: "a", AssigneeName: "甲", DueDate: "2026-12-27"}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.st.AddTodo(store.AddTodoParams{Creator: "b", Title: "买菜", AssigneeUserID: "a", AssigneeName: "甲", DueDate: "2026-12-26"}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.st.AddTodo(store.AddTodoParams{Creator: "a", Title: "取快递", DueDate: "2026-12-27"}); err != nil {
		t.Fatal(err)
	}
	// 不应进入简报的条目
	if _, err := e.st.AddTodo(store.AddTodoParams{Creator: "a", Title: "明天的待办", DueDate: "2026-12-28"}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.st.AddTodo(store.AddTodoParams{Creator: "a", Title: "指派给乙的待办", AssigneeUserID: "b", AssigneeName: "乙", DueDate: "2026-12-27"}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.st.AddReminder(store.AddReminderParams{Creator: "a", TargetUserID: "b", TargetName: "乙", Content: "乙的提醒", DueAt: time.Date(2026, 12, 27, 11, 0, 0, 0, e.h.Loc).Unix()}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.st.AddAnniversary(store.AddAnniversaryParams{Title: "结婚纪念日", Date: "2026-12-27", Kind: "anniversary", Creator: "a", CalendarType: "solar"}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.st.AddAnniversary(store.AddAnniversaryParams{Title: "乙的生日", Date: "2026-12-27", Kind: "birthday", Creator: "b", CalendarType: "solar"}); err != nil {
		t.Fatal(err)
	}

	text, ok := e.h.BuildDailyBrief("a")
	if !ok {
		t.Fatal("expected brief content for a")
	}
	for _, want := range []string{"每日简报", "十点开会", "交房租", "买菜", "取快递", "结婚纪念日"} {
		if !strings.Contains(text, want) {
			t.Fatalf("brief missing %q:\n%s", want, text)
		}
	}
	for _, unwanted := range []string{"乙的提醒", "明天的待办", "指派给乙的待办", "乙的生日"} {
		if strings.Contains(text, unwanted) {
			t.Fatalf("brief should not contain %q:\n%s", unwanted, text)
		}
	}

	// 模拟到达设定时间：通过自建应用发送一次，并记录 brief_sent
	s := e.h.GetDailyBriefSetting("a")
	s.NextAt = now.Unix()
	if err := e.h.saveDailyBriefSettingRaw("a", s); err != nil {
		t.Fatal(err)
	}
	e.h.ProcessDailyBrief(ctx)
	if len(e.app.sent) != 1 || e.app.sent[0][0] != "a" || !strings.Contains(e.app.sent[0][1], "每日简报") {
		t.Fatalf("sent=%v", e.app.sent)
	}
	sentSetting := e.h.GetDailyBriefSetting("a")
	if sentSetting.NextAt != wantNextDay {
		t.Fatalf("after send next_at=%d want=%d", sentSetting.NextAt, wantNextDay)
	}
	foundLog := false
	for _, l := range e.st.ListLogs(20) {
		if l.Action == "brief_sent" {
			foundLog = true
			break
		}
	}
	if !foundLog {
		t.Fatal("missing brief_sent log")
	}

	// 发送失败：延后 10 分钟，不写成功日志
	e.app.fail = true
	e.app.sent = nil
	s = e.h.GetDailyBriefSetting("a")
	s.NextAt = now.Unix()
	if err := e.h.saveDailyBriefSettingRaw("a", s); err != nil {
		t.Fatal(err)
	}
	e.h.ProcessDailyBrief(ctx)
	if got := e.h.GetDailyBriefSetting("a").NextAt; got != now.Unix()+600 {
		t.Fatalf("failure retry next_at=%d want=%d", got, now.Unix()+600)
	}
	if len(e.app.sent) != 0 {
		t.Fatalf("failed send should not record sent: %v", e.app.sent)
	}

	// 关闭后即使 next_at 到点也不发送
	e.app.fail = false
	off, err := e.h.SaveDailyBriefSetting("a", DailyBriefSetting{Enabled: false, Time: "07:30", IncludeReminders: true})
	if err != nil {
		t.Fatal(err)
	}
	if off.NextAt != 0 {
		t.Fatalf("disabled next_at=%d", off.NextAt)
	}
	e.h.NowFunc = func() time.Time { return wantNextDayTime(e.h.Loc) }
	e.h.ProcessDailyBrief(ctx)
	if len(e.app.sent) != 0 {
		t.Fatalf("disabled user must not send: %v", e.app.sent)
	}
}

func wantNextDayTime(loc *time.Location) time.Time {
	return time.Date(2026, 12, 28, 7, 31, 0, 0, loc)
}

func TestWXMPNoticeCommand(t *testing.T) {
	e := newEnv(t, nil)
	defer e.st.Close()
	ctx := context.Background()
	e.h.NowFunc = func() time.Time { return time.Date(2026, 12, 27, 10, 0, 0, 0, e.h.Loc) }

	if got := e.h.HandleWXMPText(ctx, "a", "通知 乙 11:27 你好"); !strings.Contains(got, "已设置通知") || !strings.Contains(got, "乙") || !strings.Contains(got, "你好") {
		t.Fatalf("scheduled notice=%q", got)
	}
	if got := e.h.HandleWXMPText(ctx, "a", "通知 乙 今天 11:27 你好"); !strings.Contains(got, "已设置通知") {
		t.Fatalf("scheduled notice today=%q", got)
	}
	rows := e.st.ListPendingReminders("", 20)
	if len(rows) != 2 || rows[0].TargetUserID != "b" || rows[0].Content != "你好" {
		t.Fatalf("notice reminders=%+v", rows)
	}
	if rows[0].DueAt != time.Date(2026, 12, 27, 11, 27, 0, 0, e.h.Loc).Unix() {
		t.Fatalf("notice due_at=%d", rows[0].DueAt)
	}
	if got := e.h.HandleWXMPText(ctx, "a", "通知 乙 你好"); !strings.Contains(got, "已通知 乙") {
		t.Fatalf("immediate notice=%q", got)
	}
	if len(e.app.sent) != 1 || e.app.sent[0][0] != "b" || !strings.Contains(e.app.sent[0][1], "你好") {
		t.Fatalf("immediate notice sent=%v", e.app.sent)
	}
	before := len(e.st.ListPendingReminders("", 20))
	for _, cmd := range []string{"通知 全员 明天 9:00 大扫除", "通知 明天 9:00 停水", "发 全员 马上开会"} {
		if got := e.h.HandleWXMPText(ctx, "a", cmd); !strings.Contains(got, "暂不支持全员通报") {
			t.Fatalf("cmd %q should refuse broadcast, got %q", cmd, got)
		}
	}
	if got := e.h.HandleWXMPText(ctx, "a", "通知 不存在 11:27 你好"); !strings.Contains(got, "没找到成员") || !strings.Contains(got, "不存在") {
		t.Fatalf("unknown target=%q", got)
	}
	if after := len(e.st.ListPendingReminders("", 20)); after != before {
		t.Fatalf("refused notice created reminders: before=%d after=%d", before, after)
	}
	if got := e.h.HandleWXMPText(ctx, "a", "通知 乙 今天 9:00 你好"); !strings.Contains(got, "时间已经过去了") {
		t.Fatalf("past notice=%q", got)
	}
	if e.app == nil || len(e.app.sent) != 1 {
		t.Fatalf("unexpected sent=%v", e.app.sent)
	}
}

func TestWXMPCommands(t *testing.T) {
	e := newEnv(t, nil)
	defer e.st.Close()
	ctx := context.Background()
	e.h.NowFunc = func() time.Time { return time.Date(2026, 12, 27, 10, 0, 0, 0, e.h.Loc) }

	if got := e.h.HandleWXMPText(ctx, "a", "帮助"); !strings.Contains(got, "公众号指令") || !strings.Contains(got, "稍后") {
		t.Fatalf("help=%q", got)
	}
	if got := e.h.HandleWXMPText(ctx, "a", "ping"); got != "pong 🏓" {
		t.Fatalf("ping=%q", got)
	}
	if got := e.h.HandleWXMPText(ctx, "a", "我是谁"); !strings.Contains(got, "a") || !strings.Contains(got, "管理员") {
		t.Fatalf("who=%q", got)
	}
	if got := e.h.HandleWXMPText(ctx, "a", "发 乙 今晚不回家"); !strings.Contains(got, "已通知 乙") {
		t.Fatalf("send cmd=%q", got)
	}
	if len(e.app.sent) != 1 || e.app.sent[0][0] != "b" || !strings.Contains(e.app.sent[0][1], "今晚不回家") {
		t.Fatalf("send cmd sent=%v", e.app.sent)
	}
	for _, cmd := range []string{"通知 明天 9:00 停水", "通知 全员 明天 9:00 大扫除", "提醒 全员 明天 9:00 大扫除"} {
		if got := e.h.HandleWXMPText(ctx, "a", cmd); !strings.Contains(got, "暂不支持全员通报") {
			t.Fatalf("cmd %q should refuse broadcast, got %q", cmd, got)
		}
	}
	if rows := e.st.ListPendingReminders("", 20); len(rows) != 0 {
		t.Fatalf("refused commands must not create reminders: %+v", rows)
	}

	if got := e.h.HandleWXMPText(ctx, "a", "提醒 我 每天 9:00 喝水"); !strings.Contains(got, "已设置提醒") {
		t.Fatalf("create reminder=%q", got)
	}
	rows := e.st.ListPendingReminders("", 20)
	if len(rows) != 1 || rows[0].TargetUserID != "a" || rows[0].Content != "喝水" {
		t.Fatalf("rows=%+v", rows)
	}
	rid := rows[0].ID
	if got := e.h.HandleWXMPText(ctx, "a", "提醒列表"); !strings.Contains(got, "喝水") {
		t.Fatalf("list reminders=%q", got)
	}
	if got := e.h.HandleWXMPText(ctx, "a", "暂停提醒 "+itoa(rid)); strings.Contains(got, "⚠️") || !strings.Contains(got, "暂停") {
		t.Fatalf("pause=%q", got)
	}
	if got := e.h.HandleWXMPText(ctx, "a", "恢复提醒 "+itoa(rid)); strings.Contains(got, "⚠️") {
		t.Fatalf("resume=%q", got)
	}
	if got := e.h.HandleWXMPText(ctx, "a", "取消提醒 "+itoa(rid)); !strings.Contains(got, "已取消提醒") {
		t.Fatalf("cancel=%q", got)
	}

	if got := e.h.HandleWXMPText(ctx, "a", "待办 给 乙 买菜"); !strings.Contains(got, "指派给 乙") {
		t.Fatalf("add todo=%q", got)
	}
	if got := e.h.HandleWXMPText(ctx, "a", "待办 取快递"); !strings.Contains(got, "全家共享") {
		t.Fatalf("add personal todo=%q", got)
	}
	if got := e.h.HandleWXMPText(ctx, "a", "待办列表"); !strings.Contains(got, "买菜") || !strings.Contains(got, "取快递") {
		t.Fatalf("todo list=%q", got)
	}
	todos := e.st.ListTodos(true)
	if len(todos) != 2 {
		t.Fatalf("todos=%+v", todos)
	}
	var buyID int64
	for _, td := range todos {
		if td.Title == "买菜" {
			buyID = td.ID
		}
	}
	if got := e.h.HandleWXMPText(ctx, "a", "完成 "+itoa(buyID)); !strings.Contains(got, "已完成待办") {
		t.Fatalf("done todo=%q", got)
	}
	if got := e.h.HandleWXMPText(ctx, "a", "删除待办 "+itoa(buyID)); !strings.Contains(got, "已删除待办") {
		t.Fatalf("delete todo=%q", got)
	}
	if got := e.h.HandleWXMPText(ctx, "a", "稍后 10分钟"); !strings.Contains(got, "没有发给你的提醒") {
		t.Fatalf("snooze without sent reminder=%q", got)
	}
	if got := e.h.HandleWXMPText(ctx, "a", "今日"); got == "" {
		t.Fatal("today reply empty")
	}
	if !IsWXMPWeatherCommand("天气") || IsWXMPWeatherCommand("提醒 天气") {
		t.Fatal("weather command detection failed")
	}
	if got := e.h.HandleWXMPText(ctx, "a", "完全未知的指令"); !strings.Contains(got, "没看懂") {
		t.Fatalf("fallback=%q", got)
	}
}
