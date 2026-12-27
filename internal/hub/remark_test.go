package hub

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/hongdou9022/wecom-hub/internal/store"
)

func TestRemarkNameAcrossCommandsAndScheduling(t *testing.T) {
	e := newEnv(t, nil)
	defer e.st.Close()
	ctx := context.Background()
	e.h.NowFunc = func() time.Time { return time.Date(2026, 12, 24, 15, 0, 0, 0, e.h.Loc) }
	e.h.OnAuthenticated(ctx)
	if !e.st.SetH5Remark("a", "老甲") || !e.st.SetH5Remark("b", "小王") {
		t.Fatal("set remarks")
	}
	users, err := e.h.ListUsers(ctx, false)
	if err != nil {
		t.Fatal(err)
	}
	var gotA, gotB store.User
	for _, u := range users {
		if u.UserID == "a" {
			gotA = u
		}
		if u.UserID == "b" {
			gotB = u
		}
	}
	if gotA.DisplayName() != "老甲" || gotA.Name != "甲" || gotB.DisplayName() != "小王" || gotB.Name != "乙" {
		t.Fatalf("users a=%+v b=%+v", gotA, gotB)
	}
	reply := func() string { return e.bot.replies[len(e.bot.replies)-1] }

	e.h.OnText(ctx, textFrame("a", "发 小王 今晚回家吃饭"))
	if !strings.Contains(reply(), "已发送给 小王") || len(e.app.sent) == 0 {
		t.Fatalf("send by remark reply=%q sent=%v", reply(), e.app.sent)
	}
	last := e.app.sent[len(e.app.sent)-1]
	if last[0] != "b" || !strings.Contains(last[1], "老甲 的消息") {
		t.Fatalf("send message=%v", last)
	}
	e.h.OnText(ctx, textFrame("a", "发 乙 用原名也能发"))
	if !strings.Contains(reply(), "已发送给 小王") || e.app.sent[len(e.app.sent)-1][0] != "b" {
		t.Fatalf("send by original reply=%q sent=%v", reply(), e.app.sent)
	}

	e.h.OnText(ctx, textFrame("a", "提醒 小王 明天 9:00 吃药"))
	var med *store.Reminder
	for _, r := range e.st.ListPendingReminders("", 20) {
		if r.Content == "吃药" {
			rr := r
			med = &rr
		}
	}
	if med == nil || med.TargetUserID != "b" || med.TargetName != "小王" {
		t.Fatalf("reminder=%+v", med)
	}
	e.h.OnText(ctx, textFrame("a", "待办 小王 交房租"))
	todos := e.st.ListTodos(false)
	if len(todos) == 0 || todos[0].AssigneeUserID != "b" || todos[0].AssigneeName != "小王" {
		t.Fatalf("todos=%+v", todos)
	}

	// 旧快照里记录的是原微信名，列表展示应按当前备注名覆盖
	old, _ := e.st.AddReminder(store.AddReminderParams{Creator: "a", TargetUserID: "b", TargetName: "乙", Content: "旧提醒", DueAt: e.h.Now().Add(time.Hour).Unix()})
	_, _ = e.st.AddTodo(store.AddTodoParams{Creator: "a", Title: "旧待办", AssigneeUserID: "b", AssigneeName: "乙"})
	remList := e.h.FormatReminderList("a")
	if !strings.Contains(remList, "→ 小王：旧提醒") || strings.Contains(remList, "→ 乙：") {
		t.Fatalf("reminder list=%q", remList)
	}
	todoList := e.h.FormatTodoList()
	if !strings.Contains(todoList, "→ 小王") || strings.Contains(todoList, "→ 乙") {
		t.Fatalf("todo list=%q", todoList)
	}
	_ = e.st.CancelReminder(old, "a", true)

	// 到点提醒：创建者通知使用当前备注名
	e.app.sent = nil
	due := e.h.Now().Unix() - 1
	_, _ = e.st.AddReminder(store.AddReminderParams{Creator: "a", TargetUserID: "b", TargetName: "乙", Content: "到点吃药", DueAt: due})
	e.h.ProcessDue(ctx)
	foundCreator := false
	for _, m := range e.app.sent {
		if m[0] == "a" && strings.Contains(m[1], "收件人：小王") {
			foundCreator = true
		}
		if strings.Contains(m[1], "收件人：乙") {
			t.Fatalf("stale target name in sent=%v", m)
		}
	}
	if !foundCreator {
		t.Fatalf("creator notice missing remark name: %v", e.app.sent)
	}

	// 待办提醒：指派人和抄送创建者都显示当前备注名
	e.app.sent = nil
	now := e.h.Now()
	dueDate := now.Add(-5 * time.Minute).Format("2006-01-02")
	remind := now.Add(-5 * time.Minute).Format("15:04")
	_, _ = e.st.AddTodo(store.AddTodoParams{Creator: "a", Title: "到点待办", AssigneeUserID: "b", AssigneeName: "乙", DueDate: dueDate, RemindTime: remind})
	e.h.ProcessTodos(ctx)
	var assigneeMsg, creatorMsg string
	for _, m := range e.app.sent {
		if m[0] == "b" && strings.Contains(m[1], "到点待办") {
			assigneeMsg = m[1]
		}
		if m[0] == "a" && strings.Contains(m[1], "到点待办") {
			creatorMsg = m[1]
		}
	}
	if !strings.Contains(assigneeMsg, "指派给：小王") || !strings.Contains(creatorMsg, "已提醒 小王") {
		t.Fatalf("todo messages assignee=%q creator=%q", assigneeMsg, creatorMsg)
	}

	// 清空备注后恢复原微信名
	if !e.st.SetH5Remark("b", "") {
		t.Fatal("clear remark")
	}
	_, _ = e.st.AddReminder(store.AddReminderParams{Creator: "a", TargetUserID: "b", TargetName: "乙", Content: "清空后备注", DueAt: e.h.Now().Add(2 * time.Hour).Unix()})
	if list := e.h.FormatReminderList("a"); !strings.Contains(list, "→ 乙：清空后备注") {
		t.Fatalf("cleared reminder list=%q", list)
	}
	users, _ = e.h.ListUsers(ctx, false)
	for _, u := range users {
		if u.UserID == "b" && u.DisplayName() != "乙" {
			t.Fatalf("cleared display=%q", u.DisplayName())
		}
	}
}
