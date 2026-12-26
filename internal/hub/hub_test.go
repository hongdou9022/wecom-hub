package hub

import (
	"context"
	"encoding/json"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/go-sphere/wecom-aibot-go-sdk/aibot"
	"github.com/hongdou9022/wecom-hub/internal/config"
	"github.com/hongdou9022/wecom-hub/internal/store"
	"github.com/hongdou9022/wecom-hub/internal/weather"
)

type fakeApp struct {
	users []store.User
	sent  [][2]string
	fail  bool
	ready bool
}

func (f *fakeApp) Ready() bool { return f.ready }
func (f *fakeApp) GetToken(ctx context.Context, force bool) (string, error) {
	return "tok", nil
}
func (f *fakeApp) SendText(ctx context.Context, touser, content string) ([]string, error) {
	if f.fail {
		return nil, errString("boom")
	}
	f.sent = append(f.sent, [2]string{touser, content})
	return []string{"m1"}, nil
}
func (f *fakeApp) ListUsers(ctx context.Context, force bool) ([]store.User, error) {
	return f.users, nil
}

type errString string

func (e errString) Error() string { return string(e) }

type fakeBot struct {
	connected bool
	replies   []string
	sent      []string
}

func (f *fakeBot) IsConnected() bool { return f.connected }
func (f *fakeBot) ReplyStream(frame *aibot.WsFrame, streamID, content string, finish bool, msgItem []aibot.ReplyMsgItem, feedback *aibot.ReplyFeedback) (*aibot.WsFrame, error) {
	f.replies = append(f.replies, content)
	return &aibot.WsFrame{}, nil
}
func (f *fakeBot) ReplyWelcome(frame *aibot.WsFrame, body interface{}) (*aibot.WsFrame, error) {
	b, _ := json.Marshal(body)
	f.replies = append(f.replies, string(b))
	return &aibot.WsFrame{}, nil
}

type fakeWeather struct {
	mapping map[string][2]string
	fail    bool
	calls   [][2]string
	tempID  bool
}

func (f *fakeWeather) LookupCity(ctx context.Context, apiKey, keyword string) (string, string, error) {
	if v, ok := f.mapping[keyword]; ok {
		return v[0], v[1], nil
	}
	return "", "", &weather.WeatherError{Msg: "找不到城市「" + keyword + "」"}
}
func (f *fakeWeather) FetchBundle(ctx context.Context, apiKey, cityID, cityName string) (weather.Bundle, error) {
	f.calls = append(f.calls, [2]string{cityID, cityName})
	if f.fail {
		return weather.Bundle{}, &weather.WeatherError{Msg: "接口超时"}
	}
	temp := "5"
	if f.tempID {
		temp = cityID
	}
	return weatherBundle(cityName, temp, nil), nil
}

func weatherBundle(cityName, temp string, warnings []map[string]any) weather.Bundle {
	if warnings == nil {
		warnings = []map[string]any{}
	}
	return weather.Bundle{
		Now: map[string]any{
			"text": "晴", "temp": temp, "feelsLike": "3", "windDir": "微风", "windScale": "1",
			"humidity": "40", "vis": "20", "precip": "0.0", "pressure": "1020",
		},
		Daily: []map[string]any{
			{
				"fxDate": "2026-12-25", "textDay": "晴", "textNight": "晴",
				"tempMin": "1", "tempMax": "10", "windDirDay": "微风", "windScaleDay": "1-3",
				"sunrise": "07:30", "sunset": "16:54", "uvIndex": "2",
			},
			{
				"fxDate": "2026-12-26", "textDay": "多云", "textNight": "阴",
				"tempMin": "0", "tempMax": "8", "windDirDay": "北风", "windScaleDay": "3-4",
				"sunrise": "07:31", "sunset": "16:54", "uvIndex": "3",
			},
		},
		Air: map[string]any{"aqi": "88", "category": "良", "primary": "PM2.5"},
		Indices: []map[string]any{
			{"name": "穿衣指数", "category": "冷", "text": "天气较冷，建议穿厚外套等保暖衣物。"},
			{"name": "感冒指数", "category": "较易发", "text": "天气变化大，请注意保暖。"},
			{"name": "洗车指数", "category": "适宜", "text": "天气较好，适合洗车。"},
			{"name": "空气污染扩散条件指数", "category": "良", "text": "气象条件良好，可在室外活动。"},
		},
		Warnings: warnings,
	}
}

type testEnv struct {
	cfg   config.Config
	st    *store.Store
	h     *Hub
	app   *fakeApp
	bot   *fakeBot
	wx    *fakeWeather
	clean func()
}

func newEnv(t *testing.T, extra map[string]string) *testEnv {
	t.Helper()
	env := map[string]string{
		"DB_PATH":             filepath.Join(t.TempDir(), "t.db"),
		"TZ":                  "Asia/Shanghai",
		"WECOM_CORP_ID":       "corp",
		"WECOM_AGENT_ID":      "1000002",
		"WECOM_AGENT_SECRET":  "secret",
		"API_KEY":             "k",
		"ADMIN_USERIDS":       "a",
		"H5_ADMIN_PIN":        "654321",
		"H5_BASE_URL":         "https://x.test",
		"QWEATHER_API_KEY":    "k",
		"ALLOW_ALL_BROADCAST": "true",
		"NOTIFY_CREATOR":      "true",
		"WEATHER_ENABLED":     "true",
	}
	for k, v := range extra {
		env[k] = v
	}
	cfg := config.LoadFrom(env)
	st, err := store.Open(cfg.DBPath)
	if err != nil {
		t.Fatal(err)
	}
	app := &fakeApp{ready: true, users: []store.User{{UserID: "a", Name: "甲"}, {UserID: "b", Name: "乙"}}}
	bot := &fakeBot{connected: true}
	wx := &fakeWeather{mapping: map[string][2]string{
		"北京":  {"101010100", "北京（北京市）"},
		"朝阳区": {"101010300", "北京·朝阳"},
		"上海":  {"101020100", "上海（上海市）"},
	}}
	h, err := NewHub(cfg, st, app, bot, wx)
	if err != nil {
		t.Fatal(err)
	}
	return &testEnv{cfg: cfg, st: st, h: h, app: app, bot: bot, wx: wx}
}

func textFrame(sender, text string) *aibot.WsFrame {
	body := map[string]any{
		"from":     map[string]any{"userid": sender},
		"chattype": "single",
		"chatid":   "",
		"text":     map[string]any{"content": text},
	}
	raw, _ := json.Marshal(body)
	return &aibot.WsFrame{Body: raw}
}

func TestWeatherText(t *testing.T) {
	e := newEnv(t, nil)
	defer e.st.Close()
	e.h.NowFunc = func() time.Time { return time.Date(2026, 12, 24, 15, 0, 0, 0, e.h.Loc) }
	if _, err := e.h.UpdateWeatherSettings(context.Background(), true, nil, false, nil, false, "7:05", "上海"); err != nil {
		t.Fatal(err)
	}
	w := e.h.GetWeatherSettings()
	if w["enabled"] != true || w["time"] != "07:05" || w["city_name"] != "上海（上海市）" {
		t.Fatalf("settings=%+v", w)
	}
	if _, err := e.h.UpdateWeatherSettings(context.Background(), false, nil, false, nil, false, "07:30", "上海"); err != nil {
		t.Fatal(err)
	}
	if e.h.GetWeatherSettings()["enabled"] != false {
		t.Fatal("should disable")
	}
}

func TestBotCommands(t *testing.T) {
	e := newEnv(t, nil)
	defer e.st.Close()
	ctx := context.Background()
	e.h.NowFunc = func() time.Time { return time.Date(2026, 12, 24, 15, 0, 0, 0, e.h.Loc) }
	e.h.OnAuthenticated(ctx)
	// 登录码已按 H5_ADMIN_PIN 初始化
	if u := e.st.GetH5User("a"); u == nil || u.PinHash == "" {
		t.Fatalf("admin user=%+v", u)
	}
	reply := func() string { return e.bot.replies[len(e.bot.replies)-1] }

	e.h.OnText(ctx, textFrame("a", "天气"))
	if !strings.Contains(reply(), "天气速报") || !strings.Contains(reply(), "现在 晴 5℃") {
		t.Fatalf("weather reply=%q", reply())
	}
	e.h.OnText(ctx, textFrame("a", "发 乙 今晚不回家吃饭"))
	if !strings.Contains(reply(), "已发送给 乙") || e.app.sent[len(e.app.sent)-1][0] != "b" || !strings.Contains(e.app.sent[len(e.app.sent)-1][1], "今晚不回家吃饭") {
		t.Fatalf("send reply=%q sent=%v", reply(), e.app.sent)
	}
	e.h.OnText(ctx, textFrame("a", "通知 明天上午停水，请提前储水"))
	if !strings.Contains(reply(), "已向全员通报") || e.app.sent[len(e.app.sent)-1][0] != "@all" {
		t.Fatalf("notice reply=%q", reply())
	}
	e.h.OnText(ctx, textFrame("a", "通知 明天 9:00 停水检修"))
	if !strings.Contains(reply(), "已设置提醒") {
		t.Fatalf("scheduled notice reply=%q", reply())
	}
	rows := e.st.ListPendingReminders("", 20)
	if len(rows) != 1 || rows[0].TargetUserID != "@all" || rows[0].Content != "停水检修" {
		t.Fatalf("rows=%+v", rows)
	}

	// 待办
	e.h.OnText(ctx, textFrame("a", "待办 乙 交房租"))
	if !strings.Contains(reply(), "已添加待办") {
		t.Fatalf("add todo reply=%q", reply())
	}
	todo := e.st.ListTodos(false)[0]
	if todo.Title != "交房租" || todo.AssigneeName != "乙" {
		t.Fatalf("todo=%+v", todo)
	}
	e.h.OnText(ctx, textFrame("b", "待办列表"))
	if !strings.Contains(reply(), "交房租") {
		t.Fatalf("todo list=%q", reply())
	}
	e.h.OnText(ctx, textFrame("b", "完成 1"))
	if !strings.Contains(reply(), "已完成待办") || !e.st.GetTodo(1).Done {
		t.Fatalf("done reply=%q todo=%+v", reply(), e.st.GetTodo(1))
	}

	// 周期提醒暂停/恢复
	e.h.OnText(ctx, textFrame("a", "提醒 乙 每天 9:00 吃药"))
	var med *store.Reminder
	for _, r := range e.st.ListPendingReminders("", 20) {
		if r.Content == "吃药" {
			rr := r
			med = &rr
		}
	}
	if med == nil {
		t.Fatal("daily reminder missing")
	}
	rid := med.ID
	e.h.OnText(ctx, textFrame("a", "暂停提醒 "+itoa(rid)))
	if e.st.GetReminder(rid).Status != "paused" {
		t.Fatal("should be paused")
	}
	e.h.OnText(ctx, textFrame("a", "恢复提醒 "+itoa(rid)))
	if e.st.GetReminder(rid).Status != "pending" {
		t.Fatal("should resume")
	}

	// 到点发送 + 确认链接
	due := e.h.Now().Unix() - 1
	rid2, _ := e.st.AddReminder(store.AddReminderParams{Creator: "a", TargetUserID: "a", TargetName: "甲", Content: "喝水", DueAt: due})
	e.h.ProcessDue(ctx)
	sentRow := e.st.GetReminder(rid2)
	if sentRow.Status != "sent" {
		t.Fatalf("sent row=%+v", sentRow)
	}
	foundLink := false
	for _, m := range e.app.sent {
		if strings.Contains(m[1], "https://x.test/c/") {
			foundLink = true
		}
	}
	if !foundLink {
		t.Fatalf("confirm link missing: %v", e.app.sent)
	}
	e.h.OnText(ctx, textFrame("a", "稍后 10分钟"))
	if !strings.Contains(reply(), "10 分钟后再提醒你") {
		t.Fatalf("snooze reply=%q", reply())
	}
	found := false
	for _, r := range e.st.ListPendingReminders("a", 20) {
		if r.Content == "喝水" && r.Repeat == "" {
			found = true
		}
	}
	if !found {
		t.Fatal("snoozed reminder missing")
	}
	got, _ := e.st.GetByConfirmToken(sentRow.ConfirmToken)
	if got == nil || got.ID != rid2 {
		t.Fatalf("confirm token lookup failed")
	}
}

func itoa(n int64) string {
	b, _ := json.Marshal(n)
	return string(b)
}

func TestWeatherMultiCityAndRetry(t *testing.T) {
	e := newEnv(t, nil)
	defer e.st.Close()
	ctx := context.Background()
	e.wx.tempID = true
	w := e.h.GetWeatherSettings()
	if got := stringSlice(w["times"]); len(got) != 1 || got[0] != "07:30" {
		t.Fatalf("times=%v", w["times"])
	}
	if cs, ok := w["cities"].([]City); !ok || len(cs) != 1 || cs[0].ID != "101010100" {
		t.Fatalf("cities=%+v", w["cities"])
	}
	w2, err := e.h.UpdateWeatherSettings(ctx, true, []string{"7:30", "21:00", "7:30"}, true, []any{"朝阳区", "上海", "上海"}, true, "", "")
	if err != nil {
		t.Fatal(err)
	}
	if got := stringSlice(w2["times"]); len(got) != 2 || got[0] != "07:30" || got[1] != "21:00" {
		t.Fatalf("times2=%v", w2["times"])
	}
	cs := w2["cities"].([]City)
	if len(cs) != 2 || cs[0].Name != "北京·朝阳" || cs[1].Name != "上海（上海市）" {
		t.Fatalf("cities2=%+v", cs)
	}
	text, err := e.h.SendWeatherNow(ctx, "a")
	if err != nil {
		t.Fatal(err)
	}
	for _, needle := range []string{"📍 北京·朝阳", "📍 上海（上海市）", "🕘 ", "小云助手", "天气速报", "💨 空气质量 良 · AQI 88（首要 PM2.5）", "👕 穿衣：冷"} {
		if !strings.Contains(text, needle) {
			t.Errorf("weather text missing %q\n%s", needle, text)
		}
	}
	if last := e.app.sent[len(e.app.sent)-1]; last[0] != "@all" {
		t.Fatalf("sent to %s", last[0])
	}
	if len(e.wx.calls) < 2 || e.wx.calls[len(e.wx.calls)-2] != [2]string{"101010300", "北京·朝阳"} || e.wx.calls[len(e.wx.calls)-1] != [2]string{"101020100", "上海（上海市）"} {
		t.Fatalf("calls=%v", e.wx.calls)
	}
	if logs := e.st.ListLogs(1); len(logs) == 0 || !strings.Contains(logs[0].Detail, "手动发送") {
		t.Fatalf("logs=%+v", logs)
	}

	// 定时触发
	_ = e.st.SetSetting("weather_next_at", "1")
	e.h.ProcessWeather(ctx)
	if last := e.app.sent[len(e.app.sent)-1]; last[0] != "@all" || !strings.Contains(last[1], "📍 北京·朝阳") || !strings.Contains(last[1], "天气早报") {
		t.Fatalf("auto weather=%v", last)
	}
	if logs := e.st.ListLogs(1); !strings.Contains(logs[0].Detail, "自动") {
		t.Fatalf("auto log=%+v", logs)
	}

	// 失败：10分钟后重试，不发送
	e.wx.fail = true
	before := len(e.app.sent)
	_ = e.st.SetSetting("weather_next_at", "1")
	e.h.ProcessWeather(ctx)
	if len(e.app.sent) != before {
		t.Fatal("should not send on failure")
	}
	retryAt, _ := strconv.ParseInt(strings.TrimSpace(e.st.GetSettingOr("weather_next_at", "0")), 10, 64)
	now := time.Now().Unix()
	if retryAt < now+580 || retryAt > now+620 {
		t.Fatalf("retry_at=%d now=%d", retryAt, now)
	}

	// 校验
	for _, tc := range []struct {
		times  []string
		cities []any
	}{
		{[]string{}, []any{"北京"}},
		{[]string{"25:00"}, []any{"北京"}},
		{[]string{"07:30"}, []any{}},
		{[]string{"07:30"}, []any{"城市0", "城市1", "城市2", "城市3", "城市4", "城市5", "城市6", "城市7", "城市8"}},
	} {
		if _, err := e.h.UpdateWeatherSettings(ctx, true, tc.times, true, tc.cities, true, "", ""); err == nil {
			t.Errorf("expected error for %+v", tc)
		}
	}
}

func stringSlice(v any) []string {
	out, _ := v.([]string)
	return out
}

func TestTodoReminderPush(t *testing.T) {
	e := newEnv(t, nil)
	defer e.st.Close()
	ctx := context.Background()
	now := time.Now().In(e.h.Loc)
	dueDT := now.Add(-5 * time.Minute)
	due := dueDT.Format("2006-01-02")
	remind := dueDT.Format("15:04")
	t1, _ := e.st.AddTodo(store.AddTodoParams{Creator: "a", Title: "交房租", AssigneeUserID: "b", AssigneeName: "乙", DueDate: due, RemindTime: remind})
	t2, _ := e.st.AddTodo(store.AddTodoParams{Creator: "a", Title: "买菜", DueDate: due, RemindTime: remind})
	t3, _ := e.st.AddTodo(store.AddTodoParams{Creator: "a", Title: "已完成事项", DueDate: due, RemindTime: remind})
	e.st.ToggleTodo(t3, "a")
	_, _ = e.st.AddTodo(store.AddTodoParams{Creator: "a", Title: "只日期不提醒", DueDate: due})
	e.h.ProcessTodos(ctx)
	var msgsB, msgsA []string
	for _, m := range e.app.sent {
		if m[0] == "b" {
			msgsB = append(msgsB, m[1])
		}
		if m[0] == "a" {
			msgsA = append(msgsA, m[1])
		}
		if m[0] == "@all" {
			t.Errorf("todo should not push @all")
		}
	}
	if len(msgsB) != 1 || !strings.Contains(msgsB[0], "交房租") || !strings.Contains(msgsB[0], "待办提醒") {
		t.Fatalf("msgsB=%v", msgsB)
	}
	if len(msgsA) != 2 {
		t.Fatalf("msgsA=%v", msgsA)
	}
	var cc, remindA bool
	for _, m := range msgsA {
		if strings.Contains(m, "待办已提醒") && strings.Contains(m, "交房租") {
			cc = true
		}
		if strings.Contains(m, "待办提醒") && strings.Contains(m, "买菜") {
			remindA = true
		}
	}
	if !cc || !remindA {
		t.Fatalf("msgsA=%v", msgsA)
	}
	for _, m := range e.app.sent {
		if strings.Contains(m[1], "已完成事项") || strings.Contains(m[1], "只日期不提醒") {
			t.Fatalf("unexpected message: %v", m)
		}
	}
	key := due + " " + remind
	if e.st.GetTodo(t1).LastNotified != key || e.st.GetTodo(t2).LastNotified != key {
		t.Fatalf("last_notified mismatch")
	}
	foundLog := false
	for _, l := range e.st.ListLogs(50) {
		if l.Action == "todo_sent" {
			foundLog = true
		}
	}
	if !foundLog {
		t.Fatal("todo_sent log missing")
	}
	before := len(e.app.sent)
	e.h.ProcessTodos(ctx)
	if len(e.app.sent) != before {
		t.Fatal("dedupe failed")
	}
}

func TestMessageCardLayoutAndWeatherDigest(t *testing.T) {
	warnings := []map[string]any{
		{"typeName": "大风", "level": "蓝色", "status": "active", "title": "北京市气象台2026年12月24日16时10分发布大风蓝色预警信号", "startTime": "2026-12-24T16:10+08:00", "endTime": "2026-12-25T16:10+08:00"},
		{"typeName": "寒潮", "level": "蓝色", "status": "active", "title": "北京市气象台2026年12月24日16时10分发布寒潮蓝色预警信号", "startTime": "2026-12-24T16:10+08:00", "endTime": "2026-12-25T16:10+08:00"},
	}
	e := newEnv(t, map[string]string{"H5_BASE_URL": "https://xyzs.862863.xyz"})
	defer e.st.Close()
	ctx := context.Background()
	e.h.Weather = weatherProviderFunc(func(ctx context.Context, apiKey, cityID, cityName string) (weather.Bundle, error) {
		return weatherBundle(cityName, "5", warnings), nil
	})
	e.h.OnAuthenticated(ctx)
	e.h.OnText(ctx, textFrame("a", "发 乙 今晚不回家吃饭"))
	msg := e.app.sent[len(e.app.sent)-1][1]
	if !strings.HasPrefix(msg, "📨 甲 的消息\n━━━━━━━━━━━━━━\n") || !strings.Contains(msg, "今晚不回家吃饭") || !strings.Contains(msg, "🕘 ") {
		t.Fatalf("send msg=%q", msg)
	}
	if strings.Contains(msg, "**") || strings.Contains(msg, "`") {
		t.Fatalf("msg contains markdown: %q", msg)
	}
	e.h.OnText(ctx, textFrame("a", "通知 明天上午停水，请提前储水"))
	msg = e.app.sent[len(e.app.sent)-1][1]
	if !strings.HasPrefix(msg, "📢 全员通报\n━━━━━━━━━━━━━━\n") || !strings.Contains(msg, "明天上午停水") {
		t.Fatalf("broadcast msg=%q", msg)
	}
	if lines := strings.Split(msg, "\n"); strings.Contains(lines[2], "来自") {
		t.Fatalf("broadcast line2 should not have 来自: %q", lines[2])
	}
	rid, _ := e.st.AddReminder(store.AddReminderParams{Creator: "a", TargetUserID: "b", TargetName: "乙", Content: "吃药", DueAt: time.Now().Unix() - 1})
	e.h.ProcessDue(ctx)
	var targetMsg, creatorMsg string
	for _, m := range e.app.sent {
		if m[0] == "b" && strings.Contains(m[1], "定时提醒") {
			targetMsg = m[1]
		}
		if m[0] == "a" && strings.HasPrefix(m[1], "✅ 提醒已送达") {
			creatorMsg = m[1]
		}
	}
	if !strings.HasPrefix(targetMsg, "⏰ 定时提醒\n━━━━━━━━━━━━━━\n吃药\n") || !strings.Contains(targetMsg, "✅ 点开链接确认收到 / 稍后提醒") {
		t.Fatalf("target msg=%q", targetMsg)
	}
	token := e.st.GetReminder(rid).ConfirmToken
	if len(token) != 5 || !regexp.MustCompile(`/c/[23456789a-zA-Z]{5}$`).MatchString(targetMsg) {
		t.Fatalf("token=%q msg=%q", token, targetMsg)
	}
	if !strings.HasPrefix(creatorMsg, "✅ 提醒已送达\n") || !strings.Contains(creatorMsg, "收件人：乙") {
		t.Fatalf("creator msg=%q", creatorMsg)
	}
	if len(e.bot.sent) != 0 {
		t.Fatal("should not send bot markdown")
	}
	text, err := e.h.BuildWeatherDigest(ctx, "☀️ 天气早报")
	if err != nil {
		t.Fatal(err)
	}
	checks := []string{
		"☀️ 天气早报 · 北京\n━━━━━━━━━━━━━━\n",
		"⚠️ 气象预警", "· 大风蓝色预警（至 12-25 16:10）",
		"🌡 现在 晴 5℃（体感 3℃）",
		"🌬 微风 1 级 · 湿度 40% · 能见度 20km",
		"💨 空气质量 良 · AQI 88（首要 PM2.5）",
		"📅 今天 晴 1~10℃ · 微风 1-3 级",
		"🌅 日出 07:30 / 日落 16:54 · 紫外线 最弱",
		"👕 穿衣：冷，建议穿厚外套等保暖衣物",
		"🤧 感冒：较易发，请注意保暖",
		"🚗 洗车：适宜", "🪟 空气扩散：良",
		"📅 明天 多云转阴 0~8℃ · 北风 3-4 级",
	}
	for _, c := range checks {
		if !strings.Contains(text, c) {
			t.Errorf("digest missing %q\n%s", c, text)
		}
	}
	if strings.Contains(text, "📍") || !strings.HasSuffix(text, "小云助手") {
		t.Errorf("digest layout:\n%s", text)
	}
}

type weatherProviderFunc func(ctx context.Context, apiKey, cityID, cityName string) (weather.Bundle, error)

func (f weatherProviderFunc) LookupCity(ctx context.Context, apiKey, keyword string) (string, string, error) {
	return "101010100", "北京", nil
}
func (f weatherProviderFunc) FetchBundle(ctx context.Context, apiKey, cityID, cityName string) (weather.Bundle, error) {
	return f(ctx, apiKey, cityID, cityName)
}

func TestAnniversaryPushDedupeAndRetry(t *testing.T) {
	e := newEnv(t, nil)
	defer e.st.Close()
	ctx := context.Background()
	now := time.Now().In(e.h.Loc)
	today := now.Format("2006-01-02")
	fiveYearsAgo := time.Date(now.Year()-5, now.Month(), now.Day(), 0, 0, 0, 0, time.UTC)
	aid, _ := e.st.AddAnniversary(store.AddAnniversaryParams{
		Creator: "a", Title: "结婚纪念日", Date: fiveYearsAgo.Format("2006-01-02"),
		Kind: "anniversary", CalendarType: "solar", RemindTime: "00:00", RemindEnabled: true,
	})
	_, _ = e.st.AddAnniversary(store.AddAnniversaryParams{
		Creator: "a", Title: "关闭提醒的生日", Date: fiveYearsAgo.Format("2006-01-02"),
		Kind: "birthday", CalendarType: "solar", RemindTime: "00:00", RemindEnabled: false,
	})
	bid, _ := e.st.AddAnniversary(store.AddAnniversaryParams{
		Creator: "b", Title: "乙的生日", Date: fiveYearsAgo.Format("2006-01-02"),
		Kind: "birthday", CalendarType: "solar", RemindTime: "00:00", RemindEnabled: true,
	})
	e.h.ProcessAnniversaries(ctx)
	var sentA, sentB []string
	for _, m := range e.app.sent {
		if m[0] == "a" {
			sentA = append(sentA, m[1])
		}
		if m[0] == "b" {
			sentB = append(sentB, m[1])
		}
		if m[0] == "@all" {
			t.Error("anniversary should not @all")
		}
	}
	if len(sentA) != 1 || !strings.HasPrefix(sentA[0], "🎂 纪念日提醒\n━━━━━━━━━━━━━━\n今天是「结婚纪念日」") || !strings.Contains(sentA[0], "5 周年") {
		t.Fatalf("sentA=%v", sentA)
	}
	if len(sentB) != 1 || !strings.Contains(sentB[0], "乙的生日") {
		t.Fatalf("sentB=%v", sentB)
	}
	if e.st.GetAnniversary(aid).LastNotified != today || e.st.GetAnniversary(bid).LastNotified != today {
		t.Fatal("last_notified mismatch")
	}
	foundLog := false
	for _, l := range e.st.ListLogs(50) {
		if l.Action == "anniversary_sent" {
			foundLog = true
		}
	}
	if !foundLog {
		t.Fatal("anniversary_sent log missing")
	}
	e.h.ProcessAnniversaries(ctx)
	var cntA, cntB int
	for _, m := range e.app.sent {
		if m[0] == "a" {
			cntA++
		}
		if m[0] == "b" {
			cntB++
		}
	}
	if cntA != 1 || cntB != 1 {
		t.Fatal("dedupe failed")
	}
	// 失败后重试：不标记已推送
	e.app.fail = true
	failID, _ := e.st.AddAnniversary(store.AddAnniversaryParams{
		Creator: "a", Title: "失败重试测试", Date: fiveYearsAgo.Format("2006-01-02"),
		Kind: "anniversary", CalendarType: "solar", RemindTime: "00:00", RemindEnabled: true,
	})
	e.h.ProcessAnniversaries(ctx)
	if e.st.GetAnniversary(failID).LastNotified != "" {
		t.Fatal("failed push should not mark notified")
	}
}
