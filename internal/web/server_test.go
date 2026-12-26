package web_test

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/go-sphere/wecom-aibot-go-sdk/aibot"
	"github.com/hongdou9022/wecom-hub/internal/auth"
	"github.com/hongdou9022/wecom-hub/internal/config"
	"github.com/hongdou9022/wecom-hub/internal/hub"
	"github.com/hongdou9022/wecom-hub/internal/store"
	"github.com/hongdou9022/wecom-hub/internal/weather"
	"github.com/hongdou9022/wecom-hub/internal/web"
)

type fakeApp struct {
	users []store.User
	sent  [][2]string
}

func (f *fakeApp) Ready() bool                                              { return true }
func (f *fakeApp) GetToken(ctx context.Context, force bool) (string, error) { return "tok", nil }
func (f *fakeApp) SendText(ctx context.Context, touser, content string) ([]string, error) {
	f.sent = append(f.sent, [2]string{touser, content})
	return []string{"m1"}, nil
}
func (f *fakeApp) ListUsers(ctx context.Context, force bool) ([]store.User, error) {
	return f.users, nil
}

type fakeBot struct {
	replies []string
}

func (f *fakeBot) IsConnected() bool { return true }
func (f *fakeBot) ReplyStream(frame *aibot.WsFrame, streamID, content string, finish bool, msgItem []aibot.ReplyMsgItem, feedback *aibot.ReplyFeedback) (*aibot.WsFrame, error) {
	f.replies = append(f.replies, content)
	return &aibot.WsFrame{}, nil
}
func (f *fakeBot) ReplyWelcome(frame *aibot.WsFrame, body interface{}) (*aibot.WsFrame, error) {
	return &aibot.WsFrame{}, nil
}

type fakeWeather struct {
	mapping map[string][2]string
}

func (f *fakeWeather) LookupCity(ctx context.Context, apiKey, keyword string) (string, string, error) {
	if v, ok := f.mapping[keyword]; ok {
		return v[0], v[1], nil
	}
	return "101020100", keyword, nil
}
func (f *fakeWeather) FetchBundle(ctx context.Context, apiKey, cityID, cityName string) (weather.Bundle, error) {
	return weather.Bundle{
		Now: map[string]any{
			"text": "晴", "temp": cityID, "feelsLike": "3", "windDir": "微风", "windScale": "1",
			"humidity": "40", "vis": "20",
		},
		Daily: []map[string]any{
			{"fxDate": "2026-12-25", "textDay": "晴", "textNight": "晴", "tempMin": "1", "tempMax": "10", "windDirDay": "微风", "windScaleDay": "1-3", "sunrise": "07:30", "sunset": "16:54", "uvIndex": "2"},
			{"fxDate": "2026-12-26", "textDay": "多云", "textNight": "阴", "tempMin": "0", "tempMax": "8", "windDirDay": "北风", "windScaleDay": "3-4", "sunrise": "07:31", "sunset": "16:54", "uvIndex": "3"},
		},
		Air: map[string]any{"aqi": "88", "category": "良", "primary": "PM2.5"},
		Indices: []map[string]any{
			{"name": "穿衣指数", "category": "冷", "text": "天气较冷，建议穿厚外套等保暖衣物。"},
			{"name": "感冒指数", "category": "较易发", "text": "天气变化大，请注意保暖。"},
			{"name": "洗车指数", "category": "适宜", "text": "天气较好，适合洗车。"},
			{"name": "空气污染扩散条件指数", "category": "良", "text": "气象条件良好，可在室外活动。"},
		},
	}, nil
}

type env struct {
	t      *testing.T
	cfg    config.Config
	st     *store.Store
	h      *hub.Hub
	app    *fakeApp
	bot    *fakeBot
	wx     *fakeWeather
	ws     *web.Server
	srv    *httptest.Server
	client *http.Client
}

func newEnv(t *testing.T) *env {
	t.Helper()
	cfg := config.LoadFrom(map[string]string{
		"DB_PATH":             filepath.Join(t.TempDir(), "h5.db"),
		"TZ":                  "Asia/Shanghai",
		"WECOM_CORP_ID":       "corp",
		"WECOM_AGENT_ID":      "1000002",
		"WECOM_AGENT_SECRET":  "secret",
		"API_KEY":             "k",
		"ADMIN_USERIDS":       "a",
		"H5_ADMIN_PIN":        "654321",
		"H5_BASE_URL":         "https://xyzs.862863.317",
		"QWEATHER_API_KEY":    "testkey",
		"ALLOW_ALL_BROADCAST": "true",
		"NOTIFY_CREATOR":      "true",
		"WXMP_APPID":          "wxapp",
		"WXMP_APPSECRET":      "wxsecret",
	})
	cfg.H5BaseURL = "https://xyzs.862863.xyz"
	st, err := store.Open(cfg.DBPath)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	app := &fakeApp{users: []store.User{{UserID: "a", Name: "甲"}, {UserID: "b", Name: "乙"}}}
	bot := &fakeBot{}
	wx := &fakeWeather{mapping: map[string][2]string{
		"上海":  {"101020100", "上海（上海市）"},
		"朝阳区": {"101010300", "北京·朝阳"},
		"北京":  {"101010100", "北京（北京市）"},
	}}
	h, err := hub.NewHub(cfg, st, app, bot, wx)
	if err != nil {
		t.Fatal(err)
	}
	h.OnAuthenticated(context.Background())
	ws := web.New(cfg, h)
	srv := httptest.NewServer(ws.Handler())
	t.Cleanup(srv.Close)
	jar, _ := cookiejar.New(nil)
	client := &http.Client{Jar: jar}
	return &env{t: t, cfg: cfg, st: st, h: h, app: app, bot: bot, wx: wx, ws: ws, srv: srv, client: client}
}

func (e *env) clearCookies() {
	jar, _ := cookiejar.New(nil)
	e.client.Jar = jar
}

func (e *env) do(method, path string, body any, headers ...map[string]string) (int, map[string]any, string, *http.Response) {
	e.t.Helper()
	var rd io.Reader
	if body != nil {
		switch v := body.(type) {
		case string:
			rd = strings.NewReader(v)
		default:
			b, _ := json.Marshal(body)
			rd = bytes.NewReader(b)
		}
	} else {
		rd = bytes.NewReader(nil)
	}
	req, err := http.NewRequest(method, e.srv.URL+path, rd)
	if err != nil {
		e.t.Fatal(err)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	for _, h := range headers {
		for k, v := range h {
			req.Header.Set(k, v)
		}
	}
	resp, err := e.client.Do(req)
	if err != nil {
		e.t.Fatal(err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	var data map[string]any
	_ = json.Unmarshal(raw, &data)
	return resp.StatusCode, data, string(raw), resp
}

func (e *env) login(userid, pin string) string {
	e.t.Helper()
	status, data, raw, _ := e.do("POST", "/h5/api/login", map[string]any{"userid": userid, "pin": pin})
	if status != 200 {
		e.t.Fatalf("login %s status=%d raw=%s", userid, status, raw)
	}
	_ = data
	return ""
}

func (e *env) setToken(token string) {
	e.clearCookies()
	u := e.srv.URL
	req, _ := http.NewRequest("GET", u+"/", nil)
	_ = req
	// 通过 Cookie header 发送更简单，直接用 cookie jar 的 SetCookies
	base, _ := http.NewRequest("GET", u+"/", nil)
	jar := e.client.Jar
	jar.SetCookies(base.URL, []*http.Cookie{{Name: auth.CookieName, Value: token, Path: "/"}})
}

func asMap(v any) map[string]any {
	m, _ := v.(map[string]any)
	return m
}
func asList(v any) []any {
	l, _ := v.([]any)
	return l
}

func TestTokenSecretAndPIN(t *testing.T) {
	tok, err := auth.MakeToken("unit-test-secret", "ZhangJian", "张健", 30*24*time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	sess, err := auth.ParseToken("unit-test-secret", tok)
	if err != nil || sess.UID != "ZhangJian" || sess.Name != "张健" {
		t.Fatalf("sess=%+v err=%v", sess, err)
	}
	for _, bad := range []string{tok + "x", "garbage", ""} {
		if _, err := auth.ParseToken("secret-b", bad); err == nil {
			t.Errorf("token %q should fail", bad)
		}
	}
	s1 := auth.SessionSecret("", "k")
	s2 := auth.SessionSecret("", "k")
	if s1 != s2 || len(s1) != 64 {
		t.Fatalf("derived secret=%q", s1)
	}
	if auth.SessionSecret("fixed", "k") != "fixed" {
		t.Fatal("configured secret should be used")
	}
	digest, salt := auth.HashPIN("123456", "")
	if digest == "123456" || len(salt) != 32 {
		t.Fatalf("digest=%q salt=%q", digest, salt)
	}
	if !auth.VerifyPIN("123456", digest, salt) || auth.VerifyPIN("123457", digest, salt) || auth.VerifyPIN("123456", "", salt) || auth.VerifyPIN("123456", digest, "") {
		t.Fatal("verify pin failed")
	}
	digest2, salt2 := auth.HashPIN("123456", "")
	if digest2 == digest || salt2 == salt {
		t.Fatal("hash should be salted uniquely")
	}
	for i := 0; i < 20; i++ {
		pin := auth.GenPIN(6)
		if len(pin) != 6 || !allDigits(pin) {
			t.Fatalf("gen pin=%q", pin)
		}
	}
}

func TestH5PinLoginFlow(t *testing.T) {
	e := newEnv(t)
	// 成员列表可见
	status, data, _, _ := e.do("GET", "/h5/api/members", nil)
	if status != 200 || len(asList(data["members"])) != 2 {
		t.Fatalf("members status=%d data=%v", status, data)
	}
	// 未登录被拒
	status, _, _, _ = e.do("GET", "/h5/api/reminders", nil)
	if status != 401 {
		t.Fatalf("unauth status=%d", status)
	}
	// 管理员用 H5_ADMIN_PIN 登录
	status, data, raw, resp := e.do("POST", "/h5/api/login", map[string]any{"userid": "a", "pin": "654321"})
	if status != 200 || asMap(data["user"])["is_admin"] != true {
		t.Fatalf("admin login status=%d raw=%s", status, raw)
	}
	adminToken := ""
	for _, c := range resp.Cookies() {
		if c.Name == auth.CookieName {
			adminToken = c.Value
		}
	}
	if adminToken == "" {
		t.Fatal("missing session cookie")
	}
	// 错误 PIN
	e.clearCookies()
	status, _, _, _ = e.do("POST", "/h5/api/login", map[string]any{"userid": "b", "pin": "000000"})
	if status != 401 {
		t.Fatalf("wrong pin status=%d", status)
	}
	e.setToken(adminToken)
	// 管理员重置 b 登录码（随机）
	status, data, raw, _ = e.do("POST", "/h5/api/admin/users/b/pin", map[string]any{})
	if status != 200 {
		t.Fatalf("reset pin status=%d raw=%s", status, raw)
	}
	bPin, _ := data["pin"].(string)
	if len(bPin) != 6 || !allDigits(bPin) {
		t.Fatalf("b pin=%q", bPin)
	}
	status, _, _, _ = e.do("POST", "/h5/api/admin/users/b/pin", map[string]any{"pin": "12ab"})
	if status != 400 {
		t.Fatalf("invalid pin status=%d", status)
	}
	status, data, _, _ = e.do("POST", "/h5/api/admin/users/b/pin", map[string]any{"pin": "246810"})
	if status != 200 || data["pin"] != "246810" {
		t.Fatalf("custom pin status=%d data=%v", status, data)
	}
	e.clearCookies()
	status, _, _, _ = e.do("POST", "/h5/api/login", map[string]any{"userid": "b", "pin": bPin})
	if status != 401 {
		t.Fatalf("old pin status=%d", status)
	}
	status, _, raw, resp = e.do("POST", "/h5/api/login", map[string]any{"userid": "b", "pin": "246810"})
	if status != 200 {
		t.Fatalf("b login status=%d raw=%s", status, raw)
	}
	memberToken := ""
	for _, c := range resp.Cookies() {
		if c.Name == auth.CookieName {
			memberToken = c.Value
		}
	}
	e.setToken(memberToken)
	status, _, _, _ = e.do("GET", "/h5/api/admin/users", nil)
	if status != 403 {
		t.Fatalf("member admin users status=%d", status)
	}
	// 自己改登录码
	e.clearCookies()
	status, _, _, _ = e.do("POST", "/h5/api/me/pin", map[string]any{"old_pin": "246810", "new_pin": "8899"})
	if status != 401 {
		t.Fatalf("unauth pin change=%d", status)
	}
	e.setToken(memberToken)
	status, _, _, _ = e.do("POST", "/h5/api/me/pin", map[string]any{"old_pin": "246810", "new_pin": "8899"})
	if status != 200 {
		t.Fatalf("pin change status=%d", status)
	}
	status, _, _, _ = e.do("POST", "/h5/api/me/pin", map[string]any{"old_pin": "000000", "new_pin": "5566"})
	if status != 401 {
		t.Fatalf("wrong old pin status=%d", status)
	}
	status, _, _, _ = e.do("POST", "/h5/api/me/pin", map[string]any{"old_pin": "8899", "new_pin": "12"})
	if status != 400 {
		t.Fatalf("short new pin status=%d", status)
	}
	status, _, _, _ = e.do("POST", "/h5/api/me/pin", map[string]any{"old_pin": "8899", "new_pin": "8899"})
	if status != 400 {
		t.Fatalf("same new pin status=%d", status)
	}
	status, _, _, _ = e.do("POST", "/h5/api/me/pin", map[string]any{"old_pin": "8899", "new_pin": "5566"})
	if status != 200 {
		t.Fatalf("pin change2 status=%d", status)
	}
	e.clearCookies()
	status, _, _, _ = e.do("POST", "/h5/api/login", map[string]any{"userid": "b", "pin": "246810"})
	if status != 401 {
		t.Fatalf("old pin2 status=%d", status)
	}
	status, _, raw, resp = e.do("POST", "/h5/api/login", map[string]any{"userid": "b", "pin": "5566"})
	if status != 200 {
		t.Fatalf("login new pin status=%d raw=%s", status, raw)
	}
	for _, c := range resp.Cookies() {
		if c.Name == auth.CookieName {
			memberToken = c.Value
		}
	}
	e.setToken(memberToken)
	status, _, _, _ = e.do("POST", "/h5/api/logout", map[string]any{})
	if status != 200 {
		t.Fatalf("logout status=%d", status)
	}
	status, _, _, _ = e.do("GET", "/h5/api/reminders", nil)
	if status != 401 {
		t.Fatalf("after logout status=%d", status)
	}
	e.setToken(memberToken)

	// b 创建提醒（提醒全员）
	due := e.h.Now().Add(2 * time.Hour).Format("2006-01-02T15:04")
	status, data, raw, _ = e.do("POST", "/h5/api/reminders", map[string]any{"target_userid": "@all", "due": due, "content": "倒垃圾", "repeat": "daily"})
	if status != 200 {
		t.Fatalf("create reminder status=%d raw=%s", status, raw)
	}
	rid := int64(data["id"].(float64))

	e.setToken(adminToken)
	status, data, _, _ = e.do("GET", "/h5/api/reminders", nil)
	if len(asList(data["reminders"])) != 0 {
		t.Fatalf("admin mine=%v", data)
	}
	status, data, _, _ = e.do("GET", "/h5/api/reminders?all=1", nil)
	rows := asList(data["reminders"])
	if len(rows) != 1 || asMap(rows[0])["creator_name"] != "乙" || asMap(rows[0])["repeat_label"] != "每天" {
		t.Fatalf("admin all=%v", data)
	}
	e.setToken(memberToken)
	status, data, _, _ = e.do("GET", "/h5/api/reminders?all=1", nil)
	if data["scope"] != "mine" || len(asList(data["reminders"])) != 1 {
		t.Fatalf("member all=%v", data)
	}
	e.setToken(adminToken)
	status, _, _, _ = e.do("DELETE", "/h5/api/reminders/"+itoa(rid), nil)
	if status != 200 {
		t.Fatalf("cancel status=%d", status)
	}
	status, data, _, _ = e.do("GET", "/h5/api/history?all=1", nil)
	hist := asList(data["history"])
	if len(hist) == 0 || asMap(hist[0])["status"] != "cancelled" {
		t.Fatalf("history=%v", data)
	}
	e.setToken(memberToken)
	status, data, _, _ = e.do("GET", "/h5/api/history", nil)
	if len(asList(data["history"])) == 0 || int64(asMap(asList(data["history"])[0])["id"].(float64)) != rid {
		t.Fatalf("member history=%v", data)
	}
	status, _, _, _ = e.do("POST", "/h5/api/broadcast", map[string]any{"content": "明早停水"})
	if status != 200 || e.app.sent[len(e.app.sent)-1][0] != "@all" || !strings.Contains(e.app.sent[len(e.app.sent)-1][1], "乙") {
		t.Fatalf("broadcast status=%d sent=%v", status, e.app.sent)
	}
}

func itoa(n int64) string {
	b, _ := json.Marshal(n)
	return string(b)
}

func allDigits(s string) bool {
	if s == "" {
		return false
	}
	for _, c := range s {
		if c < '0' || c > '9' {
			return false
		}
	}
	return true
}
func cookieFrom(resp *http.Response) string {
	for _, c := range resp.Cookies() {
		if c.Name == auth.CookieName {
			return c.Value
		}
	}
	return ""
}

func TestH5NewFeaturesFlow(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	status, _, raw, resp := e.do("POST", "/h5/api/login", map[string]any{"userid": "a", "pin": "654321"})
	if status != 200 {
		t.Fatalf("admin login status=%d raw=%s", status, raw)
	}
	adminToken := cookieFrom(resp)
	e.setToken(adminToken)

	// 即时发送：单发 + 全员
	status, data, _, _ := e.do("POST", "/h5/api/send", map[string]any{"target_userid": "b", "content": "马上回家"})
	if status != 200 || data["target_name"] != "乙" {
		t.Fatalf("send status=%d data=%v", status, data)
	}
	if last := e.app.sent[len(e.app.sent)-1]; last[0] != "b" || !strings.Contains(last[1], "甲") {
		t.Fatalf("send last=%v", last)
	}
	status, _, _, _ = e.do("POST", "/h5/api/send", map[string]any{"target_userid": "@all", "content": "全员注意"})
	if status != 200 || e.app.sent[len(e.app.sent)-1][0] != "@all" {
		t.Fatalf("send all status=%d", status)
	}

	// 定时全员 + 暂停/恢复/编辑/稍后
	due := e.h.Now().Add(2 * time.Hour).Format("2006-01-02T15:04")
	status, data, raw, _ = e.do("POST", "/h5/api/reminders", map[string]any{"target_userid": "@all", "due": due, "content": "大扫除", "repeat": "daily"})
	if status != 200 {
		t.Fatalf("create reminder status=%d raw=%s", status, raw)
	}
	rid := int64(data["id"].(float64))
	status, _, _, _ = e.do("POST", "/h5/api/reminders/"+itoa(rid)+"/pause", nil)
	if status != 200 {
		t.Fatalf("pause status=%d", status)
	}
	status, data, _, _ = e.do("GET", "/h5/api/reminders", nil)
	rows := asList(data["reminders"])
	if len(rows) != 1 || asMap(rows[0])["status"] != "paused" {
		t.Fatalf("paused rows=%v", data)
	}
	status, _, _, _ = e.do("POST", "/h5/api/reminders/"+itoa(rid)+"/resume", nil)
	if status != 200 {
		t.Fatalf("resume status=%d", status)
	}
	newDue := e.h.Now().Add(3 * time.Hour).Format("2006-01-02T15:04")
	status, _, raw, _ = e.do("POST", "/h5/api/reminders/"+itoa(rid), map[string]any{"target_userid": "@all", "due": newDue, "content": "大扫除改下午", "repeat": "weekly"})
	if status != 200 {
		t.Fatalf("edit status=%d raw=%s", status, raw)
	}
	row := e.st.GetReminder(rid)
	if row == nil || row.Content != "大扫除改下午" || row.Repeat != "weekly" {
		t.Fatalf("edited row=%+v", row)
	}
	status, _, _, _ = e.do("POST", "/h5/api/reminders/"+itoa(rid)+"/snooze", map[string]any{"minutes": 10})
	if status != 200 {
		t.Fatalf("snooze status=%d", status)
	}
	var foundCopy bool
	for _, r := range e.st.ListActiveReminders("", 50) {
		if r.Content == "大扫除改下午" && r.Repeat == "" {
			foundCopy = true
		}
	}
	if !foundCopy || e.st.GetReminder(rid).Repeat != "weekly" {
		t.Fatalf("snooze copy missing or original changed: %+v", e.st.GetReminder(rid))
	}

	// 回执确认页（免登录）
	rid2, _ := e.st.AddReminder(store.AddReminderParams{Creator: "a", TargetUserID: "b", TargetName: "乙", Content: "吃药", DueAt: time.Now().Unix() - 1})
	e.h.ProcessDue(ctx)
	sentRow := e.st.GetReminder(rid2)
	token := sentRow.ConfirmToken
	if len(token) != 5 {
		t.Fatalf("token=%q", token)
	}
	var targetMsg string
	for _, m := range e.app.sent {
		if m[0] == "b" {
			targetMsg = m[1]
		}
	}
	if !strings.Contains(targetMsg, "https://xyzs.862863.xyz/c/"+token) || !strings.Contains(targetMsg, "━━━━━━━━━━━━━━") {
		t.Fatalf("target msg=%q", targetMsg)
	}
	e.clearCookies()
	status, _, body, _ := e.do("GET", "/c/"+token, nil)
	if status != 200 || !strings.Contains(body, "确认收到") || !strings.Contains(body, "稍后 10 分钟") || !strings.Contains(body, "稍后 1 小时") {
		t.Fatalf("receipt page status=%d body=%s", status, body)
	}
	if e.st.GetReminder(rid2).ConfirmedAt != 0 {
		t.Fatalf("GET receipt page must not auto-confirm: %+v", e.st.GetReminder(rid2))
	}
	status, data, raw, _ = e.do("POST", "/c/"+token+"/confirm", map[string]any{})
	if status != 200 || data["ok"] != true || data["already"] == true || e.st.GetReminder(rid2).ConfirmedAt == 0 {
		t.Fatalf("confirm POST status=%d raw=%s row=%+v", status, raw, e.st.GetReminder(rid2))
	}
	status, _, body, _ = e.do("GET", "/c/"+token, nil)
	if status != 200 || !strings.Contains(body, "已经确认过啦") {
		t.Fatalf("confirm page2 status=%d body=%s", status, body)
	}
	status, data, raw, _ = e.do("POST", "/c/"+token+"/confirm", map[string]any{})
	if status != 200 || data["ok"] != true || data["already"] != true {
		t.Fatalf("confirm POST again status=%d raw=%s", status, raw)
	}
	status, _, _, _ = e.do("GET", "/c/not-a-token", nil)
	if status != 404 {
		t.Fatalf("bad token status=%d", status)
	}
	status, _, _, _ = e.do("POST", "/c/not-a-token/confirm", map[string]any{})
	if status != 404 {
		t.Fatalf("bad token confirm status=%d", status)
	}
	e.setToken(adminToken)

	// 待办
	status, data, raw, _ = e.do("POST", "/h5/api/todos", map[string]any{"title": "买菜", "assignee_userid": "b", "due_date": "2026-12-25", "remind_time": "9:30"})
	if status != 200 {
		t.Fatalf("create todo status=%d raw=%s", status, raw)
	}
	createdTodo := asMap(data["todo"])
	tid := int64(createdTodo["id"].(float64))
	if createdTodo["remind_time"] != "09:30" {
		t.Fatalf("todo=%v", createdTodo)
	}
	status, data, _, _ = e.do("GET", "/h5/api/todos", nil)
	todos := asList(data["todos"])
	if len(todos) != 1 || asMap(todos[0])["assignee_name"] != "乙" || asMap(todos[0])["remind_time"] != "09:30" {
		t.Fatalf("todos=%v", data)
	}
	status, _, _, _ = e.do("POST", "/h5/api/todos", map[string]any{"title": "只有时间", "remind_time": "09:30"})
	if status != 400 {
		t.Fatalf("todo only time status=%d", status)
	}
	status, _, _, _ = e.do("POST", "/h5/api/todos", map[string]any{"title": "坏时间", "due_date": "2026-12-25", "remind_time": "25:99"})
	if status != 400 {
		t.Fatalf("todo bad time status=%d", status)
	}
	status, data, _, _ = e.do("POST", "/h5/api/todos/"+itoa(tid)+"/toggle", nil)
	if asMap(data["todo"])["done"] != true {
		t.Fatalf("toggle=%v", data)
	}
	status, _, _, _ = e.do("DELETE", "/h5/api/todos/"+itoa(tid), nil)
	if status != 200 {
		t.Fatalf("delete todo status=%d", status)
	}

	// 模板
	status, data, _, _ = e.do("GET", "/h5/api/templates", nil)
	if len(asList(data["templates"])) < 5 {
		t.Fatalf("templates=%v", data)
	}
	status, data, _, _ = e.do("POST", "/h5/api/templates", map[string]any{"title": "我的模板", "content": "模板内容"})
	if status != 200 {
		t.Fatalf("template add status=%d", status)
	}
	tplID := int64(data["id"].(float64))
	status, _, _, _ = e.do("DELETE", "/h5/api/templates/"+itoa(tplID), nil)
	if status != 200 {
		t.Fatalf("template delete status=%d", status)
	}

	// 日历
	status, data, _, _ = e.do("GET", "/h5/api/calendar?month=2026-12", nil)
	if status != 200 || len(asMap(data["days"])) == 0 {
		t.Fatalf("calendar status=%d data=%v", status, data)
	}

	// 纪念日
	now := e.h.Now()
	today := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.UTC)
	dateStr := func(y int, m time.Month, d int) string {
		return time.Date(y, m, d, 0, 0, 0, 0, time.UTC).Format("2006-01-02")
	}
	status, data, raw, _ = e.do("POST", "/h5/api/anniversaries", map[string]any{
		"title": "结婚纪念日", "date": dateStr(today.Year()-5, today.Month(), today.Day()),
		"kind": "anniversary", "note": "一起吃顿饭",
	})
	if status != 200 {
		t.Fatalf("create anniv status=%d raw=%s", status, raw)
	}
	todayAnniv := asMap(data["anniversary"])
	if todayAnniv["is_today"] != true || todayAnniv["days_until"].(float64) != 0 || todayAnniv["years"].(float64) != 5 || !strings.Contains(todayAnniv["when_text"].(string), "今天 · 5 周年") {
		t.Fatalf("todayAnniv=%v", todayAnniv)
	}
	tomorrow := today.AddDate(0, 0, 1)
	status, data, _, _ = e.do("POST", "/h5/api/anniversaries", map[string]any{
		"title": "妈妈生日", "date": dateStr(1990, tomorrow.Month(), tomorrow.Day()), "kind": "birthday", "note": "",
	})
	if status != 200 {
		t.Fatalf("create bday status=%d", status)
	}
	bday := asMap(data["anniversary"])
	if bday["days_until"].(float64) != 1 || bday["kind_label"] != "生日" || !strings.Contains(bday["when_text"].(string), "岁生日") {
		t.Fatalf("bday=%v", bday)
	}
	status, _, _, _ = e.do("POST", "/h5/api/anniversaries", map[string]any{"title": "坏日期", "date": "2026-13-99"})
	if status != 400 {
		t.Fatalf("bad anniv date status=%d", status)
	}
	status, _, _, _ = e.do("POST", "/h5/api/anniversaries", map[string]any{"title": "", "date": today.Format("2006-01-02")})
	if status != 400 {
		t.Fatalf("empty anniv title status=%d", status)
	}
	status, data, _, _ = e.do("GET", "/h5/api/anniversaries", nil)
	items := asList(data["anniversaries"])
	if len(items) != 2 || int(asMap(items[0])["days_until"].(float64)) != 0 || int(asMap(items[1])["days_until"].(float64)) != 1 {
		t.Fatalf("anniv list=%v", data)
	}
	annivTodayID := int64(asMap(items[0])["id"].(float64))

	// 农历纪念日 + 推送时间/开关
	status, data, raw, _ = e.do("POST", "/h5/api/anniversaries", map[string]any{
		"title": "农历生日", "kind": "birthday", "calendar_type": "lunar", "date": "1990-01-01",
		"is_leap": false, "remind_time": "8:30", "remind_enabled": true,
	})
	if status != 200 {
		t.Fatalf("lunar anniv status=%d raw=%s", status, raw)
	}
	lunar := asMap(data["anniversary"])
	if lunar["calendar_type"] != "lunar" || lunar["lunar_text"] != "农历正月初一" ||
		lunar["lunar_year"].(float64) != 1990 || lunar["next_date"] != "2027-02-06" ||
		lunar["remind_time"] != "08:30" || lunar["remind_enabled"] != true ||
		lunar["lunar_month"].(float64) != 1 || lunar["lunar_day"].(float64) != 1 || lunar["date"] != "1990-01-27" {
		t.Fatalf("lunar=%v", lunar)
	}
	if nd, ok := lunar["next_date"].(string); ok {
		nextD, _ := time.Parse("2006-01-02", nd)
		wantDays := int(nextD.Sub(today).Hours() / 24)
		if int(lunar["days_until"].(float64)) != wantDays {
			t.Fatalf("days_until=%v want %d", lunar["days_until"], wantDays)
		}
	}
	// 闰月由年份自动计算：2025 闰六月，选择闰六月时明确记录为闰六月初一
	status, data, _, _ = e.do("POST", "/h5/api/anniversaries", map[string]any{
		"title": "闰月生日", "kind": "birthday", "calendar_type": "lunar", "date": "2025-06-01", "is_leap": true,
	})
	if status != 200 {
		t.Fatalf("leap anniv status=%d data=%v", status, data)
	}
	leapAnniv := asMap(data["anniversary"])
	if leapAnniv["lunar_text"] != "农历闰六月初一" || leapAnniv["date"] != "2025-07-25" || leapAnniv["is_leap"] != true {
		t.Fatalf("leap anniv=%v", leapAnniv)
	}
	status, data, _, _ = e.do("POST", "/h5/api/anniversaries", map[string]any{
		"title": "正常六月生日", "kind": "birthday", "calendar_type": "lunar", "date": "2025-06-01",
	})
	if status != 200 {
		t.Fatalf("normal sixth-month anniv status=%d data=%v", status, data)
	}
	normalAnniv := asMap(data["anniversary"])
	if normalAnniv["lunar_text"] != "农历六月初一" || normalAnniv["date"] != "2025-06-25" || normalAnniv["is_leap"] != false {
		t.Fatalf("normal sixth-month anniv=%v", normalAnniv)
	}
	status, _, _, _ = e.do("POST", "/h5/api/anniversaries", map[string]any{
		"title": "不存在的闰月", "kind": "birthday", "calendar_type": "lunar", "date": "2026-06-01", "is_leap": true,
	})
	if status != 400 {
		t.Fatalf("invalid leap anniv status=%d", status)
	}
	status, data, _, _ = e.do("GET", "/h5/api/lunar/leap-month?year=2025", nil)
	if status != 200 || int(data["leap_month"].(float64)) != 6 {
		t.Fatalf("leap-month 2025 status=%d data=%v", status, data)
	}
	status, data, _, _ = e.do("GET", "/h5/api/lunar/leap-month?year=2026", nil)
	if status != 200 || int(data["leap_month"].(float64)) != 0 {
		t.Fatalf("leap-month 2026 status=%d data=%v", status, data)
	}
	status, _, _, _ = e.do("GET", "/h5/api/lunar/leap-month?year=1800", nil)
	if status != 400 {
		t.Fatalf("bad leap-month year status=%d", status)
	}
	status, _, _, _ = e.do("POST", "/h5/api/anniversaries", map[string]any{"title": "坏时间", "date": today.Format("2006-01-02"), "remind_time": "25:99"})
	if status != 400 {
		t.Fatalf("bad remind time status=%d", status)
	}
	status, data, _, _ = e.do("GET", "/h5/api/calendar?month="+today.Format("2006-01"), nil)
	calDays := asMap(data["days"])
	todayCal := asMap(calDays[today.Format("2006-01-02")])
	foundWedding := false
	for _, a := range asList(todayCal["anniversaries"]) {
		if asMap(a)["title"] == "结婚纪念日" {
			foundWedding = true
		}
	}
	if !foundWedding {
		t.Fatalf("calendar today missing wedding: %v", todayCal)
	}
	nextDate := lunar["next_date"].(string)
	status, data, _, _ = e.do("GET", "/h5/api/calendar?month="+nextDate[:7], nil)
	lunarDay := asMap(asMap(data["days"])[nextDate])
	foundLunar := false
	for _, a := range asList(lunarDay["anniversaries"]) {
		if asMap(a)["title"] == "农历生日" {
			foundLunar = true
		}
	}
	if !foundLunar {
		t.Fatalf("calendar next lunar missing: %v", lunarDay)
	}

	// 操作日志
	status, data, _, _ = e.do("GET", "/h5/api/logs", nil)
	if status != 200 {
		t.Fatalf("logs status=%d", status)
	}
	actions := map[string]bool{}
	for _, l := range asList(data["logs"]) {
		actions[asMap(l)["action"].(string)] = true
	}
	for _, need := range []string{"reminder_create", "broadcast", "todo_add", "template_add", "anniversary_add"} {
		if !actions[need] {
			t.Errorf("logs missing action %s: %v", need, actions)
		}
	}

	// 天气设置
	status, data, _, _ = e.do("GET", "/h5/api/weather", nil)
	w := asMap(data["weather"])
	if w["configured"] != true || w["city_name"] != "北京" {
		t.Fatalf("weather settings=%v", w)
	}
	if times := asList(w["times"]); len(times) != 1 || times[0] != "07:30" || len(asList(w["cities"])) != 1 {
		t.Fatalf("weather defaults=%v", w)
	}
	status, data, raw, _ = e.do("POST", "/h5/api/admin/weather", map[string]any{"enabled": true, "times": []string{"7:05", "21:00"}, "cities": []string{"上海", "朝阳区"}})
	if status != 200 {
		t.Fatalf("weather update status=%d raw=%s", status, raw)
	}
	w2 := asMap(data["weather"])
	if w2["enabled"] != true || w2["time"] != "07:05" || w2["city_name"] != "上海（上海市）" {
		t.Fatalf("w2=%v", w2)
	}
	t2 := asList(w2["times"])
	c2 := asList(w2["cities"])
	if len(t2) != 2 || t2[0] != "07:05" || t2[1] != "21:00" || len(c2) != 2 ||
		asMap(c2[0])["name"] != "上海（上海市）" || asMap(c2[1])["name"] != "北京·朝阳" {
		t.Fatalf("w2=%v", w2)
	}
	// 再次提交已解析显示名应原样复用，不重新查询
	status, data, raw, _ = e.do("POST", "/h5/api/admin/weather", map[string]any{"enabled": true, "times": []string{"07:05"}, "cities": []string{"上海（上海市）"}})
	if status != 200 {
		t.Fatalf("weather reuse status=%d raw=%s", status, raw)
	}
	w3 := asMap(data["weather"])
	c3 := asList(w3["cities"])
	if len(c3) != 1 || asMap(c3[0])["id"] != "101020100" || asMap(c3[0])["name"] != "上海（上海市）" {
		t.Fatalf("w3=%v", w3)
	}
	status, _, raw, _ = e.do("POST", "/h5/api/admin/weather", map[string]any{"enabled": true, "times": []string{"07:05", "21:00"}, "cities": []string{"上海", "朝阳区"}})
	if status != 200 {
		t.Fatalf("weather restore status=%d raw=%s", status, raw)
	}
	status, _, _, _ = e.do("POST", "/h5/api/admin/weather", map[string]any{"enabled": true, "times": []string{"25:00"}, "cities": []string{"上海"}})
	if status != 400 {
		t.Fatalf("bad weather time status=%d", status)
	}
	status, data, raw, _ = e.do("POST", "/h5/api/admin/weather/send", map[string]any{})
	if status != 200 {
		t.Fatalf("weather send status=%d raw=%s", status, raw)
	}
	sentText, _ := data["text"].(string)
	if !strings.Contains(sentText, "📍 上海（上海市）") || !strings.Contains(sentText, "📍 北京·朝阳") || !strings.Contains(sentText, "天气速报") {
		t.Fatalf("weather sent=%q", sentText)
	}
	if last := e.app.sent[len(e.app.sent)-1]; last[0] != "@all" {
		t.Fatalf("weather sent to %v", last[0])
	}
	status, data, _, _ = e.do("GET", "/h5/api/logs", nil)
	actions = map[string]bool{}
	for _, l := range asList(data["logs"]) {
		actions[asMap(l)["action"].(string)] = true
	}
	if !actions["weather_update"] || !actions["weather_sent"] {
		t.Fatalf("weather logs missing: %v", actions)
	}

	// 普通成员权限
	status, _, _, _ = e.do("POST", "/h5/api/admin/users/b/pin", map[string]any{"pin": "2468"})
	if status != 200 {
		t.Fatalf("reset b pin status=%d", status)
	}
	e.clearCookies()
	status, _, raw, resp = e.do("POST", "/h5/api/login", map[string]any{"userid": "b", "pin": "2468"})
	if status != 200 {
		t.Fatalf("b login status=%d raw=%s", status, raw)
	}
	memberToken := cookieFrom(resp)
	e.setToken(memberToken)
	status, _, _, _ = e.do("GET", "/h5/api/logs", nil)
	if status != 403 {
		t.Fatalf("member logs status=%d", status)
	}
	status, _, _, _ = e.do("POST", "/h5/api/admin/weather", map[string]any{"enabled": true, "times": []string{"07:30"}, "cities": []string{"上海"}})
	if status != 403 {
		t.Fatalf("member weather update status=%d", status)
	}
	status, _, _, _ = e.do("POST", "/h5/api/admin/weather/send", map[string]any{})
	if status != 403 {
		t.Fatalf("member weather send status=%d", status)
	}
	status, data, _, _ = e.do("GET", "/h5/api/anniversaries", nil)
	if status != 200 || len(asList(data["anniversaries"])) != 0 {
		t.Fatalf("member anniversaries=%v", data)
	}
	status, data, _, _ = e.do("GET", "/h5/api/calendar?month="+today.Format("2006-01"), nil)
	for _, dayData := range asMap(data["days"]) {
		for _, a := range asList(asMap(dayData)["anniversaries"]) {
			if asMap(a)["title"] == "结婚纪念日" {
				t.Fatalf("member calendar leaks anniversary")
			}
		}
	}
	status, data, raw, _ = e.do("POST", "/h5/api/anniversaries", map[string]any{
		"title": "乙的生日", "kind": "birthday", "date": dateStr(today.Year()-30, today.Month(), today.Day()),
	})
	if status != 200 {
		t.Fatalf("member anniv create status=%d raw=%s", status, raw)
	}
	status, data, _, _ = e.do("GET", "/h5/api/anniversaries", nil)
	memberItems := asList(data["anniversaries"])
	if len(memberItems) != 1 || asMap(memberItems[0])["title"] != "乙的生日" {
		t.Fatalf("member anniv list=%v", data)
	}
	status, _, _, _ = e.do("DELETE", "/h5/api/anniversaries/"+itoa(annivTodayID), nil)
	if status != 403 {
		t.Fatalf("member delete other anniv status=%d", status)
	}
	status, _, _, _ = e.do("POST", "/h5/api/broadcast", map[string]any{"content": "成员也能发全员"})
	if status != 200 {
		t.Fatalf("member broadcast status=%d", status)
	}
}

func TestManagementAPI(t *testing.T) {
	e := newEnv(t)
	// help 无需 key
	status, data, _, _ := e.do("GET", "/api/help", nil)
	if status != 200 || !strings.Contains(asStr(data["help"]), "帮助") {
		t.Fatalf("help status=%d data=%v", status, data)
	}
	// key 错
	status, _, _, _ = e.do("POST", "/api/broadcast", map[string]any{"content": "x"}, map[string]string{"X-API-Key": "wrong"})
	if status != 401 {
		t.Fatalf("bad key status=%d", status)
	}
	status, data, _, _ = e.do("POST", "/api/broadcast", map[string]any{"content": "测试通报"}, map[string]string{"X-API-Key": "k"})
	if status != 200 || data["ok"] != true {
		t.Fatalf("api broadcast status=%d data=%v", status, data)
	}
	status, data, _, _ = e.do("POST", "/api/send", map[string]any{"userid": "b", "content": "测试单发"}, map[string]string{"X-API-Key": "k"})
	if status != 200 || len(asList(data["msgids"])) == 0 {
		t.Fatalf("api send status=%d data=%v", status, data)
	}
	status, _, _, _ = e.do("POST", "/api/send", map[string]any{"content": "x"}, map[string]string{"X-API-Key": "k"})
	if status != 400 {
		t.Fatalf("api send missing userid status=%d", status)
	}
	status, data, _, _ = e.do("GET", "/healthz", nil)
	if status != 200 || data["ok"] != true || data["bot_connected"] != true || data["app_ready"] != true {
		t.Fatalf("healthz status=%d data=%v", status, data)
	}
}

func asStr(v any) string {
	s, _ := v.(string)
	return s
}
