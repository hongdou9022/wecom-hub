package parser

import (
	"strings"
	"testing"
	"time"

	"github.com/hongdou9022/wecom-hub/internal/store"
)

var tz = time.FixedZone("CST", 8*3600)
var now = time.Date(2026, 12, 24, 15, 0, 0, 0, tz)

var users = []store.User{
	{UserID: "zhangsan", Name: "张三"},
	{UserID: "lisi", Name: "李四"},
	{UserID: "wangwu", Name: "王五"},
}

func mustTime(t *testing.T, p *ParsedTime, want time.Time) {
	t.Helper()
	if p == nil {
		t.Fatalf("parse_time_prefix returned nil")
	}
	if !p.Due.Equal(want) {
		t.Fatalf("due = %v, want %v", p.Due, want)
	}
}

func TestStripLeadingMentions(t *testing.T) {
	cases := map[string]string{
		"@小云助手 提醒 张三 明天 9:00 交房租": "提醒 张三 明天 9:00 交房租",
		"提醒 张三 明天 9:00 交房租":       "提醒 张三 明天 9:00 交房租",
		"@小云助手 @张三 你好":            "@张三 你好",
	}
	for in, want := range cases {
		if got := StripLeadingMentions(in); got != want {
			t.Errorf("StripLeadingMentions(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestTimePrefixes(t *testing.T) {
	p := ParseTimePrefix("明天 9:00 交房租", now)
	mustTime(t, p, time.Date(2026, 12, 25, 9, 0, 0, 0, tz))
	if p.Rest != "交房租" || p.Repeat != "" {
		t.Errorf("rest=%q repeat=%q", p.Rest, p.Repeat)
	}
	mustTime(t, ParseTimePrefix("今天 18:30 吃饭", now), time.Date(2026, 12, 24, 18, 30, 0, 0, tz))
	mustTime(t, ParseTimePrefix("9:00 开会", now), time.Date(2026, 12, 25, 9, 0, 0, 0, tz))
	p = ParseTimePrefix("20点 开会", now)
	mustTime(t, p, time.Date(2026, 12, 24, 20, 0, 0, 0, tz))
	if p.Rest != "开会" {
		t.Errorf("rest=%q", p.Rest)
	}
	p = ParseTimePrefix("明天 晚上8点 看电影", now)
	mustTime(t, p, time.Date(2026, 12, 25, 20, 0, 0, 0, tz))
	if p.Rest != "看电影" {
		t.Errorf("rest=%q", p.Rest)
	}
	mustTime(t, ParseTimePrefix("2026-12-31 23:30 跨年", now), time.Date(2026, 12, 31, 23, 30, 0, 0, tz))
	mustTime(t, ParseTimePrefix("12月25日 09:00 开会", now), time.Date(2026, 12, 25, 9, 0, 0, 0, tz))
	mustTime(t, ParseTimePrefix("1月1日 08:00 元旦", now), time.Date(2027, 1, 1, 8, 0, 0, 0, tz))
	p = ParseTimePrefix("10分钟后 喝水", now)
	mustTime(t, p, time.Date(2026, 12, 24, 15, 10, 0, 0, tz))
	if p.Rest != "喝水" {
		t.Errorf("rest=%q", p.Rest)
	}
	mustTime(t, ParseTimePrefix("2小时后 取快递", now), time.Date(2026, 12, 24, 17, 0, 0, 0, tz))
	mustTime(t, ParseTimePrefix("半小时后 关火", now), time.Date(2026, 12, 24, 15, 30, 0, 0, tz))
	p = ParseTimePrefix("每天 8:00 吃药", now)
	mustTime(t, p, time.Date(2026, 12, 25, 8, 0, 0, 0, tz))
	if p.Repeat != "daily" || p.Rest != "吃药" {
		t.Errorf("repeat=%q rest=%q", p.Repeat, p.Rest)
	}
	p = ParseTimePrefix("每周 9:00 开周会", now)
	mustTime(t, p, time.Date(2026, 12, 25, 9, 0, 0, 0, tz))
	if p.Repeat != "weekly" || p.Rest != "开周会" {
		t.Errorf("repeat=%q rest=%q", p.Repeat, p.Rest)
	}
	p = ParseTimePrefix("每月 20:00 交房租", now)
	mustTime(t, p, time.Date(2026, 12, 24, 20, 0, 0, 0, tz))
	if p.Repeat != "monthly" || p.Rest != "交房租" {
		t.Errorf("repeat=%q rest=%q", p.Repeat, p.Rest)
	}
	p = ParseTimePrefix("工作日 8:30 打卡", now)
	mustTime(t, p, time.Date(2026, 12, 25, 8, 30, 0, 0, tz))
	if p.Repeat != "workdays" {
		t.Errorf("repeat=%q", p.Repeat)
	}
	sat := time.Date(2026, 12, 26, 7, 0, 0, 0, tz)
	p2 := ParseTimePrefix("工作日 9:00 打卡", sat)
	mustTime(t, p2, time.Date(2026, 12, 28, 9, 0, 0, 0, tz))
	if p2.Repeat != "workdays" {
		t.Errorf("repeat=%q", p2.Repeat)
	}
}

func TestParseReminder(t *testing.T) {
	cmd, err := ParseReminder("张三 明天 9:00 交房租", "me", "我", users, now)
	if err != nil {
		t.Fatal(err)
	}
	if cmd.TargetUserID != "zhangsan" || cmd.TargetName != "张三" || cmd.Content != "交房租" || !cmd.Due.Equal(time.Date(2026, 12, 25, 9, 0, 0, 0, tz)) {
		t.Errorf("cmd = %+v", cmd)
	}
	cmd, err = ParseReminder("@李四 10分钟后 喝水", "me", "我", users, now)
	if err != nil || cmd.TargetUserID != "lisi" || cmd.Content != "喝水" {
		t.Errorf("at target: %+v err=%v", cmd, err)
	}
	cmd, err = ParseReminder("明天 9:00 交房租", "me", "我", users, now)
	if err != nil || cmd.TargetUserID != "me" || cmd.TargetName != "我" {
		t.Errorf("self: %+v err=%v", cmd, err)
	}
	cmd, err = ParseReminder("我 明天 9:00 开会", "me", "我", users, now)
	if err != nil || cmd.TargetUserID != "me" || cmd.Content != "开会" {
		t.Errorf("explicit self: %+v err=%v", cmd, err)
	}
	if _, err := ParseReminder("赵六 明天 9:00 交房租", "me", "我", users, now); err == nil || !strings.Contains(err.Error(), "找不到成员") {
		t.Errorf("unknown name err=%v", err)
	}
	if _, err := ParseReminder("张三 交房租", "me", "我", users, now); err == nil || !strings.Contains(err.Error(), "没识别到时间") {
		t.Errorf("missing time err=%v", err)
	}
	if _, err := ParseReminder("张三 明天 9:00", "me", "我", users, now); err == nil || !strings.Contains(err.Error(), "缺少提醒内容") {
		t.Errorf("missing content err=%v", err)
	}
	for _, word := range []string{"全员", "所有人", "大家"} {
		cmd, err := ParseReminder(word+" 明天 9:00 大扫除", "me", "我", users, now)
		if err != nil || cmd.TargetUserID != "@all" || cmd.TargetName != "全员" || cmd.Content != "大扫除" {
			t.Errorf("all %s: %+v err=%v", word, cmd, err)
		}
	}
}
