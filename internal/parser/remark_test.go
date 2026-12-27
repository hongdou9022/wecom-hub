package parser

import (
	"strings"
	"testing"

	"github.com/hongdou9022/wecom-hub/internal/store"
)

func TestResolveUserAndReminderWithRemarkName(t *testing.T) {
	us := []store.User{
		{UserID: "zhangsan", Name: "张三", RemarkName: "三哥"},
		{UserID: "lisi", Name: "李四"},
	}
	uid, name, err := ResolveUser("三哥", us)
	if err != nil || uid != "zhangsan" || name != "三哥" {
		t.Fatalf("remark resolve uid=%q name=%q err=%v", uid, name, err)
	}
	uid, name, err = ResolveUser("@张三", us)
	if err != nil || uid != "zhangsan" || name != "三哥" {
		t.Fatalf("original resolve uid=%q name=%q err=%v", uid, name, err)
	}
	uid, name, err = ResolveUser("ZHANGSAN", us)
	if err != nil || uid != "zhangsan" || name != "三哥" {
		t.Fatalf("userid resolve uid=%q name=%q err=%v", uid, name, err)
	}
	_, _, err = ResolveUser("不存在", us)
	if err == nil || !strings.Contains(err.Error(), "三哥") || strings.Contains(err.Error(), "张三") {
		t.Fatalf("hint err=%v", err)
	}

	cmd, err := ParseReminder("三哥 明天 9:00 吃药", "me", "我", us, now)
	if err != nil {
		t.Fatal(err)
	}
	if cmd.TargetUserID != "zhangsan" || cmd.TargetName != "三哥" || cmd.Content != "吃药" {
		t.Fatalf("cmd=%+v", cmd)
	}
	cmd, err = ParseReminder("张三 明天 9:00 吃药", "me", "我", us, now)
	if err != nil {
		t.Fatal(err)
	}
	if cmd.TargetUserID != "zhangsan" || cmd.TargetName != "三哥" {
		t.Fatalf("original cmd=%+v", cmd)
	}
}
