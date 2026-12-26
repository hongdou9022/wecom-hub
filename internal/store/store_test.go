package store

import (
	"path/filepath"
	"testing"
	"time"
)

func openTest(t *testing.T) *Store {
	t.Helper()
	st, err := Open(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	return st
}

func TestH5UsersSyncAndPIN(t *testing.T) {
	st := openTest(t)
	if err := st.SyncH5Users([]User{{UserID: "a", Name: "甲"}, {UserID: "b", Name: "乙"}}, []string{"a"}); err != nil {
		t.Fatal(err)
	}
	rows := map[string]H5User{}
	for _, u := range st.ListH5Users() {
		rows[u.UserID] = u
	}
	if !rows["a"].IsAdmin || rows["b"].IsAdmin || rows["a"].PinHash != "" {
		t.Fatalf("rows=%+v", rows)
	}
	if !st.SetH5PIN("a", "hash", "salt") {
		t.Fatal("set pin")
	}
	if err := st.SyncH5Users([]User{{UserID: "a", Name: "甲改名"}, {UserID: "c", Name: "丙"}}, []string{"a"}); err != nil {
		t.Fatal(err)
	}
	u := st.GetH5User("a")
	if u == nil || u.Name != "甲改名" || u.PinHash != "hash" {
		t.Fatalf("u=%+v", u)
	}
	if st.GetH5User("c") == nil {
		t.Fatal("c missing")
	}
}

func TestReminderPermissionsAndHistory(t *testing.T) {
	st := openTest(t)
	rid, err := st.AddReminder(AddReminderParams{Creator: "a", TargetUserID: "b", TargetName: "乙", Content: "x", DueAt: 1})
	if err != nil {
		t.Fatal(err)
	}
	if st.CancelReminder(rid, "c", false) {
		t.Fatal("c should not cancel")
	}
	if !st.CancelReminder(rid, "c", true) {
		t.Fatal("admin should cancel")
	}
	if len(st.ListPendingReminders("", 0)) != 0 {
		t.Fatal("pending should be empty")
	}
	recent := st.ListRecentReminders("a", 40)
	if len(recent) != 1 || recent[0].Status != "cancelled" {
		t.Fatalf("recent=%+v", recent)
	}
	if got := st.ListRecentReminders("b", 40); len(got) != 0 {
		t.Fatalf("b recent=%+v", got)
	}
}

func TestReminderSnoozePauseConfirm(t *testing.T) {
	st := openTest(t)
	future := time.Now().Unix() + 3600
	rid, err := st.AddReminder(AddReminderParams{Creator: "a", TargetUserID: "b", TargetName: "乙", Content: "x", DueAt: future, Repeat: "daily"})
	if err != nil {
		t.Fatal(err)
	}
	if !st.PauseReminder(rid) || st.GetReminder(rid).Status != "paused" {
		t.Fatal("pause")
	}
	if !st.ResumeReminder(rid, future+60) || st.GetReminder(rid).Status != "pending" {
		t.Fatal("resume")
	}
	if !st.UpdateReminder(rid, "b", "乙", "y", future+120, "weekly") {
		t.Fatal("update")
	}
	row := st.GetReminder(rid)
	if row == nil || row.Content != "y" || row.Repeat != "weekly" || row.ConfirmToken == "" {
		t.Fatalf("row=%+v", row)
	}
	token := row.ConfirmToken
	st.MarkSent(rid, future)
	found, err := st.GetByConfirmToken(token)
	if err != nil || found == nil || found.ID != rid {
		t.Fatalf("found=%+v err=%v", found, err)
	}
	if !st.MarkConfirmed(rid, time.Now().Unix()) {
		t.Fatal("first confirm should succeed")
	}
	if st.MarkConfirmed(rid, time.Now().Unix()) {
		t.Fatal("second confirm should fail")
	}
}

func TestTodosTemplatesAudit(t *testing.T) {
	st := openTest(t)
	tpls := st.ListTemplates()
	if len(tpls) < 5 {
		t.Fatalf("templates=%d", len(tpls))
	}
	sys := tpls[0]
	if ok, _ := st.DeleteTemplate(sys.ID, "u1", false); ok {
		t.Fatal("non-admin should not delete system template")
	}
	if ok, _ := st.DeleteTemplate(sys.ID, "u1", true); !ok {
		t.Fatal("admin should delete system template")
	}
	tid, _ := st.AddTemplate("自定义", "内容", "u1")
	if ok, _ := st.DeleteTemplate(tid, "u2", false); ok {
		t.Fatal("u2 should not delete")
	}
	if ok, _ := st.DeleteTemplate(tid, "u1", false); !ok {
		t.Fatal("u1 should delete")
	}
	todoID, _ := st.AddTodo(AddTodoParams{Creator: "u1", Title: "买菜", AssigneeUserID: "u2", AssigneeName: "乙", DueDate: "2026-12-25"})
	if rows := st.ListTodos(true); len(rows) == 0 || rows[0].Title != "买菜" {
		t.Fatalf("todos=%+v", rows)
	}
	updated, _ := st.ToggleTodo(todoID, "u2")
	if updated == nil || !updated.Done || updated.DoneBy != "u2" {
		t.Fatalf("updated=%+v", updated)
	}
	if len(st.ListTodos(true)) != 0 {
		t.Fatal("open todos should be empty")
	}
	if ok, _ := st.DeleteTodo(todoID, "u2", false); ok {
		t.Fatal("u2 should not delete")
	}
	if ok, _ := st.DeleteTodo(todoID, "u1", false); !ok {
		t.Fatal("u1 should delete")
	}
	st.AddLog("u1", "todo_add", "x")
	if logs := st.ListLogs(10); len(logs) == 0 || logs[0].Action != "todo_add" {
		t.Fatalf("logs=%+v", logs)
	}
	_ = st.SetSetting("weather_time", "08:15")
	if st.GetSettingOr("weather_time", "") != "08:15" {
		t.Fatal("setting")
	}
}

func TestWXBindings(t *testing.T) {
	st := openTest(t)
	if _, ok := st.LookupWXUser("openid-1"); ok {
		t.Fatal("unexpected initial binding")
	}
	if err := st.BindWX("openid-1", "alice"); err != nil {
		t.Fatal(err)
	}
	if uid, ok := st.LookupWXUser("openid-1"); !ok || uid != "alice" {
		t.Fatalf("lookup=%q,%v", uid, ok)
	}
	if !st.ListWXBoundUsers()["alice"] {
		t.Fatal("alice should be bound")
	}
	// 同一成员换绑新微信：旧 openid 解绑
	if err := st.BindWX("openid-2", "alice"); err != nil {
		t.Fatal(err)
	}
	if _, ok := st.LookupWXUser("openid-1"); ok {
		t.Fatal("old openid should be replaced")
	}
	if uid, ok := st.LookupWXUser("openid-2"); !ok || uid != "alice" {
		t.Fatalf("new lookup=%q,%v", uid, ok)
	}
	// 已绑定其他成员的 openid 不能被再次绑定
	if err := st.BindWX("openid-2", "bob"); err == nil {
		t.Fatal("rebinding openid to another user should fail")
	}
	if !st.UnbindWXByUserID("alice") {
		t.Fatal("unbind should remove binding")
	}
	if _, ok := st.LookupWXUser("openid-2"); ok {
		t.Fatal("binding should be gone")
	}
	if st.UnbindWXByUserID("alice") {
		t.Fatal("second unbind should report false")
	}
}
