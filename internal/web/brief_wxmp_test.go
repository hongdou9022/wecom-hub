package web_test

import (
	"context"
	"crypto/sha1"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/hongdou9022/wecom-hub/internal/store"
)

func wxMPSignature(token, timestamp, nonce string) string {
	parts := []string{token, timestamp, nonce}
	sort.Strings(parts)
	sum := sha1.Sum([]byte(strings.Join(parts, "")))
	return hex.EncodeToString(sum[:])
}

func wxMPPath(signature, timestamp, nonce, extra string) string {
	p := "/wx/mp/callback?signature=" + signature + "&timestamp=" + timestamp + "&nonce=" + nonce
	if extra != "" {
		p += "&" + extra
	}
	return p
}

func wxMPTextXML(from, content string) string {
	return fmt.Sprintf(`<xml><ToUserName><![CDATA[gh_test]]></ToUserName><FromUserName><![CDATA[%s]]></FromUserName><CreateTime>1700000000</CreateTime><MsgType><![CDATA[text]]></MsgType><Content><![CDATA[%s]]></Content></xml>`, from, content)
}

func wxMPEventXML(from, event, key string) string {
	return fmt.Sprintf(`<xml><ToUserName><![CDATA[gh_test]]></ToUserName><FromUserName><![CDATA[%s]]></FromUserName><CreateTime>1700000000</CreateTime><MsgType><![CDATA[event]]></MsgType><Event><![CDATA[%s]]></Event><EventKey><![CDATA[%s]]></EventKey></xml>`, from, event, key)
}

func TestBriefSettingsAndWXBindingAPI(t *testing.T) {
	e := newEnv(t)
	e.login("a", "654321")

	status, data, raw, _ := e.do("GET", "/h5/api/brief", nil)
	if status != 200 || data["enabled"] != false || data["time"] != "07:30" ||
		data["include_reminders"] != true || data["include_todos"] != true || data["include_anniversaries"] != true {
		t.Fatalf("default brief status=%d raw=%s", status, raw)
	}

	status, _, raw, _ = e.do("POST", "/h5/api/brief", map[string]any{
		"enabled": true, "time": "25:99",
		"include_reminders": true, "include_todos": true, "include_anniversaries": true,
	})
	if status != 400 {
		t.Fatalf("bad time status=%d raw=%s", status, raw)
	}
	status, _, raw, _ = e.do("POST", "/h5/api/brief", map[string]any{
		"enabled": true, "time": "09:15",
		"include_reminders": false, "include_todos": false, "include_anniversaries": false,
	})
	if status != 400 || !strings.Contains(raw, "至少选择一项内容") {
		t.Fatalf("empty selection status=%d raw=%s", status, raw)
	}

	status, data, raw, _ = e.do("POST", "/h5/api/brief", map[string]any{
		"enabled": true, "time": "09:15",
		"include_reminders": false, "include_todos": true, "include_anniversaries": false,
	})
	if status != 200 || data["ok"] != true || data["enabled"] != true || data["time"] != "09:15" ||
		data["include_todos"] != true || data["include_reminders"] != false || data["next_at"].(float64) <= 0 {
		t.Fatalf("save brief status=%d raw=%s", status, raw)
	}
	status, data, raw, _ = e.do("GET", "/h5/api/brief", nil)
	if status != 200 || data["enabled"] != true || data["time"] != "09:15" || data["include_todos"] != true {
		t.Fatalf("get saved brief status=%d raw=%s", status, raw)
	}
	status, _, _, _ = e.do("POST", "/h5/api/brief", map[string]any{
		"enabled": false, "time": "07:30", "include_reminders": true, "include_todos": true, "include_anniversaries": true,
	})
	if status != 200 {
		t.Fatalf("disable brief status=%d", status)
	}

	status, data, raw, _ = e.do("GET", "/h5/api/me/wx", nil)
	if status != 200 || data["bound"] != false || data["member_name"] != "甲" {
		t.Fatalf("unbound me/wx status=%d raw=%s", status, raw)
	}
	if err := e.st.BindWX("oA", "a"); err != nil {
		t.Fatal(err)
	}
	status, data, raw, _ = e.do("GET", "/h5/api/me/wx", nil)
	if status != 200 || data["bound"] != true || data["bound_at"].(float64) <= 0 || data["bound_at_text"] == "" {
		t.Fatalf("bound me/wx status=%d raw=%s", status, raw)
	}
	status, data, raw, _ = e.do("GET", "/h5/api/admin/users", nil)
	if status != 200 {
		t.Fatalf("admin users status=%d raw=%s", status, raw)
	}
	found := false
	for _, item := range data["users"].([]any) {
		u := item.(map[string]any)
		if u["userid"] == "a" {
			found = true
			if u["wx_bound"] != true || u["wx_bound_at"].(float64) <= 0 {
				t.Fatalf("admin users a=%v", u)
			}
		}
	}
	if !found {
		t.Fatal("admin users missing a")
	}
}

func TestReceiptSnoozeFlow(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	now := e.h.Now()
	rid, err := e.st.AddReminder(store.AddReminderParams{
		Creator: "a", TargetUserID: "b", TargetName: "乙", Content: "吃药", DueAt: now.Unix() - 1,
	})
	if err != nil {
		t.Fatal(err)
	}
	e.h.ProcessDue(ctx)
	row := e.st.GetReminder(rid)
	if row == nil || row.Status != "sent" || len(row.ConfirmToken) != 5 {
		t.Fatalf("sent row=%+v", row)
	}
	token := row.ConfirmToken
	e.clearCookies()

	status, _, body, _ := e.do("GET", "/c/"+token, nil)
	if status != 200 || !strings.Contains(body, "稍后 10 分钟") || !strings.Contains(body, "稍后 1 小时") {
		t.Fatalf("receipt page status=%d body=%s", status, body)
	}
	if e.st.GetReminder(rid).ConfirmedAt != 0 {
		t.Fatal("GET must not confirm")
	}
	status, data, raw, _ := e.do("POST", "/c/"+token+"/snooze", map[string]any{"minutes": 10})
	if status != 200 || data["ok"] != true || data["minutes"].(float64) != 10 {
		t.Fatalf("snooze status=%d raw=%s", status, raw)
	}
	orig := e.st.GetReminder(rid)
	if orig.ConfirmedAt == 0 {
		t.Fatalf("original reminder should be confirmed after snooze: %+v", orig)
	}
	newID := int64(data["new_reminder_id"].(float64))
	newRow := e.st.GetReminder(newID)
	if newRow == nil || newRow.Content != "吃药" || newRow.TargetUserID != "b" || newRow.Status != "pending" {
		t.Fatalf("snoozed reminder=%+v", newRow)
	}
	if newRow.DueAt < now.Unix()+9*60 || newRow.DueAt > now.Unix()+11*60 {
		t.Fatalf("snoozed due_at=%d now=%d", newRow.DueAt, now.Unix())
	}
	foundLog := false
	for _, l := range e.st.ListLogs(20) {
		if l.Action == "reminder_snooze" && strings.Contains(l.Detail, fmt.Sprintf("#%d", newID)) {
			foundLog = true
		}
	}
	if !foundLog {
		t.Fatal("missing reminder_snooze log")
	}
	// 已经确认/稍后过的提醒不能再次操作
	status, data, raw, _ = e.do("POST", "/c/"+token+"/snooze", map[string]any{"minutes": 60})
	if status != 409 || data["confirmed"] != true {
		t.Fatalf("second snooze status=%d raw=%s", status, raw)
	}
	status, _, _, _ = e.do("POST", "/c/"+token+"/confirm", map[string]any{})
	if status != 200 {
		t.Fatalf("confirm after snooze status=%d", status)
	}
	// 回执页确认后展示已确认状态
	status, _, body, _ = e.do("GET", "/c/"+token, nil)
	if status != 200 || !strings.Contains(body, "已经确认过啦") {
		t.Fatalf("confirmed page status=%d body=%s", status, body)
	}
}

func TestWXMPCallbackVerifyAndCommands(t *testing.T) {
	e := newEnv(t)
	e.ws.WXMP.Token = "mp-test-token"
	ts, nonce := "1700000000", "nonce123"
	sig := wxMPSignature("mp-test-token", ts, nonce)

	// GET 服务器校验
	status, _, raw, _ := e.do("GET", wxMPPath(sig, ts, nonce, "echostr=hello-mp"), nil)
	if status != 200 || raw != "hello-mp" {
		t.Fatalf("verify status=%d raw=%q", status, raw)
	}
	status, _, _, _ = e.do("GET", wxMPPath("bad-signature", ts, nonce, "echostr=x"), nil)
	if status != 403 {
		t.Fatalf("bad signature status=%d", status)
	}
	status, _, _, _ = e.do("GET", "/wx/mp/callback", nil)
	if status != 403 {
		t.Fatalf("missing signature status=%d", status)
	}

	xmlHdr := map[string]string{"Content-Type": "text/xml"}

	// 未绑定：文本和菜单都只给绑定引导
	status, _, raw, _ = e.do("POST", wxMPPath(sig, ts, nonce, ""), wxMPTextXML("oUnbound", "帮助"), xmlHdr)
	if status != 200 || !strings.Contains(raw, "还没有绑定成员账号") || !strings.Contains(raw, "<ToUserName><![CDATA[oUnbound]]>") {
		t.Fatalf("unbound text status=%d raw=%s", status, raw)
	}
	status, _, raw, _ = e.do("POST", wxMPPath(sig, ts, nonce, ""), wxMPEventXML("oUnbound", "CLICK", "HELP"), xmlHdr)
	if status != 200 || !strings.Contains(raw, "还没有绑定成员账号") {
		t.Fatalf("unbound click status=%d raw=%s", status, raw)
	}

	if err := e.st.BindWX("oA", "a"); err != nil {
		t.Fatal(err)
	}
	status, _, raw, _ = e.do("POST", wxMPPath(sig, ts, nonce, ""), wxMPTextXML("oA", "帮助"), xmlHdr)
	if status != 200 || !strings.Contains(raw, "公众号指令") {
		t.Fatalf("bound help status=%d raw=%s", status, raw)
	}
	// 公众号不开放发消息/全员通报，但支持给指定成员发个人通知
	status, _, raw, _ = e.do("POST", wxMPPath(sig, ts, nonce, ""), wxMPTextXML("oA", "发 乙 你好"), xmlHdr)
	if status != 200 || !strings.Contains(raw, "已通知 乙") {
		t.Fatalf("send personal status=%d raw=%s", status, raw)
	}
	if len(e.app.sent) != 1 || e.app.sent[0][0] != "b" || !strings.Contains(e.app.sent[0][1], "你好") {
		t.Fatalf("send personal sent=%v", e.app.sent)
	}
	status, _, raw, _ = e.do("POST", wxMPPath(sig, ts, nonce, ""), wxMPTextXML("oA", "通知 明天 9:00 停水"), xmlHdr)
	if status != 200 || !strings.Contains(raw, "暂不支持全员通报") {
		t.Fatalf("refuse notice status=%d raw=%s", status, raw)
	}
	status, _, raw, _ = e.do("POST", wxMPPath(sig, ts, nonce, ""), wxMPTextXML("oA", "通知 乙 10分钟后 你好"), xmlHdr)
	if status != 200 || !strings.Contains(raw, "已设置通知") || !strings.Contains(raw, "乙") {
		t.Fatalf("personal notice status=%d raw=%s", status, raw)
	}
	// 个人提醒
	status, _, raw, _ = e.do("POST", wxMPPath(sig, ts, nonce, ""), wxMPTextXML("oA", "提醒 我 明天 9:00 喝水"), xmlHdr)
	if status != 200 || !strings.Contains(raw, "已设置提醒") {
		t.Fatalf("create reminder status=%d raw=%s", status, raw)
	}
	rows := e.st.ListPendingReminders("", 20)
	foundWater := false
	for _, r := range rows {
		if r.TargetUserID == "a" && r.Content == "喝水" {
			foundWater = true
		}
	}
	if !foundWater {
		t.Fatalf("reminders=%+v", rows)
	}

	// 帮助菜单：返回各种发送方式
	status, _, raw, _ = e.do("POST", wxMPPath(sig, ts, nonce, ""), wxMPEventXML("oA", "CLICK", "HELP"), xmlHdr)
	if status != 200 || !strings.Contains(raw, "发送方式") || !strings.Contains(raw, "企业微信智能机器人") ||
		!strings.Contains(raw, "小云助手 H5 面板") || !strings.Contains(raw, "发 张三") || !strings.Contains(raw, "通知 明天 9:00 停水") ||
		!strings.Contains(raw, "通知 张健 11:27 你好") {
		t.Fatalf("help click status=%d raw=%s", status, raw)
	}
	// 「今日」文本指令仍可查看当天个人简报
	now := e.h.Now()
	dueToday := time.Date(now.Year(), now.Month(), now.Day(), 12, 0, 0, 0, e.h.Loc)
	if _, err := e.st.AddReminder(store.AddReminderParams{
		Creator: "a", TargetUserID: "a", TargetName: "甲", Content: "今日事项", DueAt: dueToday.Unix(),
	}); err != nil {
		t.Fatal(err)
	}
	status, _, raw, _ = e.do("POST", wxMPPath(sig, ts, nonce, ""), wxMPTextXML("oA", "今日"), xmlHdr)
	if status != 200 || !strings.Contains(raw, "每日简报") || !strings.Contains(raw, "今日事项") {
		t.Fatalf("today brief text status=%d raw=%s", status, raw)
	}
	// 关注欢迎语
	status, _, raw, _ = e.do("POST", wxMPPath(sig, ts, nonce, ""), wxMPEventXML("oNew", "subscribe", ""), xmlHdr)
	if status != 200 || !strings.Contains(raw, "欢迎使用小云助手") {
		t.Fatalf("subscribe status=%d raw=%s", status, raw)
	}

	// 天气：先被动回复提示，再用客服消息在交互窗口内补发结果
	var mu sync.Mutex
	var customPayload map[string]any
	gotCustom := make(chan struct{}, 1)
	wechatSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/cgi-bin/token":
			_ = json.NewEncoder(w).Encode(map[string]any{"access_token": "tok", "expires_in": 7200})
		case "/cgi-bin/message/custom/send":
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			mu.Lock()
			customPayload = body
			mu.Unlock()
			select {
			case gotCustom <- struct{}{}:
			default:
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"errcode": 0, "errmsg": "ok"})
		default:
			http.NotFound(w, r)
		}
	}))
	defer wechatSrv.Close()
	e.ws.WXMP.BaseURL = wechatSrv.URL
	e.ws.WXMP.HTTP = wechatSrv.Client()

	status, _, raw, _ = e.do("POST", wxMPPath(sig, ts, nonce, ""), wxMPTextXML("oA", "天气"), xmlHdr)
	if status != 200 || !strings.Contains(raw, "正在为你查询天气") {
		t.Fatalf("weather ack status=%d raw=%s", status, raw)
	}
	select {
	case <-gotCustom:
	case <-time.After(3 * time.Second):
		t.Fatal("weather followup custom message not sent")
	}
	mu.Lock()
	payload := customPayload
	mu.Unlock()
	if payload["touser"] != "oA" || payload["msgtype"] != "text" {
		t.Fatalf("custom payload=%v", payload)
	}
	textObj, _ := payload["text"].(map[string]any)
	content, _ := textObj["content"].(string)
	if !strings.Contains(content, "天气速报") {
		t.Fatalf("weather content=%q", content)
	}
}
