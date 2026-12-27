package web_test

import (
	"strings"
	"testing"
	"time"

	"github.com/hongdou9022/wecom-hub/internal/store"
)

func TestMemberRemarkAPIAndDisplayOverlay(t *testing.T) {
	e := newEnv(t)
	e.login("a", "654321")

	// 设置备注名（自动 trim）
	status, data, raw, _ := e.do("POST", "/h5/api/admin/users/b/remark", map[string]any{"remark": " 小王 "})
	if status != 200 || data["name"] != "小王" || data["original_name"] != "乙" || data["remark_name"] != "小王" {
		t.Fatalf("set remark status=%d raw=%s", status, raw)
	}
	// 校验：超长、控制字符、成员不存在
	status, _, _, _ = e.do("POST", "/h5/api/admin/users/b/remark", map[string]any{"remark": strings.Repeat("字", 21)})
	if status != 400 {
		t.Fatalf("long remark status=%d", status)
	}
	status, _, _, _ = e.do("POST", "/h5/api/admin/users/b/remark", map[string]any{"remark": "小\n王"})
	if status != 400 {
		t.Fatalf("control remark status=%d", status)
	}
	status, _, _, _ = e.do("POST", "/h5/api/admin/users/ghost/remark", map[string]any{"remark": "x"})
	if status != 404 {
		t.Fatalf("missing target status=%d", status)
	}

	// 管理员成员页与公开成员列表都返回显示名 + 原微信名
	status, data, _, _ = e.do("GET", "/h5/api/admin/users", nil)
	if status != 200 {
		t.Fatalf("admin users status=%d", status)
	}
	var adminB map[string]any
	for _, row := range asList(data["users"]) {
		if asMap(row)["userid"] == "b" {
			adminB = asMap(row)
		}
	}
	if adminB == nil || adminB["name"] != "小王" || adminB["original_name"] != "乙" || adminB["remark_name"] != "小王" {
		t.Fatalf("admin b=%v", adminB)
	}
	_, data, _, _ = e.do("GET", "/h5/api/members", nil)
	var memberB map[string]any
	for _, row := range asList(data["members"]) {
		if asMap(row)["userid"] == "b" {
			memberB = asMap(row)
		}
	}
	if memberB == nil || memberB["name"] != "小王" {
		t.Fatalf("member b=%v", memberB)
	}

	// 新创建提醒/待办写入当前备注名
	due := e.h.Now().Add(2 * time.Hour).Format("2006-01-02T15:04")
	status, _, raw, _ = e.do("POST", "/h5/api/reminders", map[string]any{"target_userid": "b", "due": due, "content": "吃药"})
	if status != 200 {
		t.Fatalf("create reminder status=%d raw=%s", status, raw)
	}
	_, data, _, _ = e.do("GET", "/h5/api/reminders?all=1", nil)
	for _, row := range asList(data["reminders"]) {
		r := asMap(row)
		if r["content"] == "吃药" && r["target_name"] != "小王" {
			t.Fatalf("new reminder target_name=%v", r["target_name"])
		}
	}
	status, data, raw, _ = e.do("POST", "/h5/api/todos", map[string]any{"title": "交房租", "assignee_userid": "b"})
	if status != 200 || asMap(data["todo"])["assignee_name"] != "小王" {
		t.Fatalf("create todo status=%d raw=%s", status, raw)
	}

	// 旧快照存储原微信名，接口展示按 userid 覆盖为当前备注名
	_, _ = e.st.AddReminder(store.AddReminderParams{Creator: "a", TargetUserID: "b", TargetName: "乙", Content: "旧提醒", DueAt: e.h.Now().Add(3 * time.Hour).Unix()})
	_, _ = e.st.AddTodo(store.AddTodoParams{Creator: "a", Title: "旧待办", AssigneeUserID: "b", AssigneeName: "乙"})
	_, data, _, _ = e.do("GET", "/h5/api/reminders?all=1", nil)
	foundOldRem := false
	for _, row := range asList(data["reminders"]) {
		r := asMap(row)
		if r["content"] == "旧提醒" {
			foundOldRem = true
			if r["target_name"] != "小王" {
				t.Fatalf("old reminder target_name=%v", r["target_name"])
			}
		}
	}
	if !foundOldRem {
		t.Fatal("old reminder missing")
	}
	_, data, _, _ = e.do("GET", "/h5/api/todos", nil)
	foundOldTodo := false
	for _, row := range asList(data["todos"]) {
		td := asMap(row)
		if td["title"] == "旧待办" {
			foundOldTodo = true
			if td["assignee_name"] != "小王" {
				t.Fatalf("old todo assignee_name=%v", td["assignee_name"])
			}
		}
	}
	if !foundOldTodo {
		t.Fatal("old todo missing")
	}

	// 日志记录备注修改
	_, data, _, _ = e.do("GET", "/h5/api/logs", nil)
	foundLog := false
	for _, row := range asList(data["logs"]) {
		l := asMap(row)
		if l["action"] == "remark_set" && strings.Contains(l["action_label"].(string), "备注") {
			foundLog = true
		}
	}
	if !foundLog {
		t.Fatalf("remark log missing: %v", data)
	}

	// 清空备注恢复原微信名
	status, data, raw, _ = e.do("POST", "/h5/api/admin/users/b/remark", map[string]any{"remark": ""})
	if status != 200 || data["name"] != "乙" || data["remark_name"] != "" {
		t.Fatalf("clear remark status=%d raw=%s", status, raw)
	}
	_, data, _, _ = e.do("GET", "/h5/api/reminders?all=1", nil)
	for _, row := range asList(data["reminders"]) {
		if asMap(row)["content"] == "旧提醒" && asMap(row)["target_name"] != "乙" {
			t.Fatalf("cleared reminder target_name=%v", asMap(row)["target_name"])
		}
	}

	// 普通成员不能设置备注
	status, _, _, _ = e.do("POST", "/h5/api/admin/users/b/pin", map[string]any{"pin": "246810"})
	if status != 200 {
		t.Fatalf("reset b pin status=%d", status)
	}
	e.clearCookies()
	e.login("b", "246810")
	status, _, _, _ = e.do("POST", "/h5/api/admin/users/b/remark", map[string]any{"remark": "自己改"})
	if status != 403 {
		t.Fatalf("member set remark status=%d", status)
	}
}
