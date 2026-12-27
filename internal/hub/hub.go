package hub

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"math"
	"os"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/go-sphere/wecom-aibot-go-sdk/aibot"

	"github.com/hongdou9022/wecom-hub/internal/config"
	"github.com/hongdou9022/wecom-hub/internal/store"
	"github.com/hongdou9022/wecom-hub/internal/weather"
)

// AppClient is the WeCom self-built app API used by the hub (mockable in tests).
type AppClient interface {
	Ready() bool
	GetToken(ctx context.Context, force bool) (string, error)
	SendText(ctx context.Context, touser, content string) ([]string, error)
	ListUsers(ctx context.Context, force bool) ([]store.User, error)
}

// Bot is the WeCom smart-bot reply interface (implemented by *aibot.WSClient).
type Bot interface {
	IsConnected() bool
	ReplyStream(frame *aibot.WsFrame, streamID, content string, finish bool, msgItem []aibot.ReplyMsgItem, feedback *aibot.ReplyFeedback) (*aibot.WsFrame, error)
	ReplyWelcome(frame *aibot.WsFrame, body interface{}) (*aibot.WsFrame, error)
}

// WeatherProvider is the QWeather client used by the hub (mockable in tests).
type WeatherProvider interface {
	LookupCity(ctx context.Context, apiKey, keyword string) (string, string, error)
	FetchBundle(ctx context.Context, apiKey, cityID, cityName string) (weather.Bundle, error)
}

// UserError is a user-facing error; Forbidden maps to HTTP 403, otherwise HTTP 400.
type UserError struct {
	Msg       string
	Forbidden bool
}

func (e *UserError) Error() string { return e.Msg }

const (
	Rule             = "━━━━━━━━━━━━━━"
	HeartbeatFile    = "/tmp/heartbeat"
	DefaultWeatherAt = "07:30"
)

// HelpText is the bot help text.
const HelpText = `🤖 小云助手 · 使用说明
━━━━━━━━━━━━━━
⏰ 定时提醒
• 提醒 张三 明天 9:00 交房租
• 提醒 张三 10分钟后 喝水
• 提醒 张三 每天 8:00 吃药
• 提醒 张三 每周 9:00 开周会
• 提醒 张三 每月 9:00 交房租
• 提醒 张三 工作日 8:30 打卡
• 提醒 全员 明天 9:00 大扫除
• 提醒 明天 9:00 交房租（不写人 = 提醒自己）
• 提醒列表 / 取消提醒 3 / 暂停提醒 3 / 恢复提醒 3

📨 立即发送
• 发 张三 今晚不回家吃饭
• 通知 明天上午停水，请提前储水（立即全员）
• 通知 明天 9:00 停水（定时全员）
• 收到提醒后回：稍后 10分钟

✅ 共享待办
• 待办 买菜 / 待办 张三 交房租
• 待办列表 / 完成 2

🌤 其他
• 天气：查看最新天气
• 我是谁：查看自己的 userid
• 帮助：显示本说明`

// RepeatLabels maps repeat codes to Chinese labels.
var RepeatLabels = map[string]string{
	"daily":    "每天",
	"weekly":   "每周",
	"monthly":  "每月",
	"workdays": "工作日",
}

var allTargetNames = map[string]bool{
	"所有人": true, "全员": true, "大家": true, "全体": true, "全部": true,
}

// FormatCard builds the plain-text card layout shared by all pushes.
func FormatCard(title, body, footer string) string {
	lines := []string{title, Rule, strings.TrimSpace(body)}
	if strings.TrimSpace(footer) != "" {
		lines = append(lines, Rule, strings.TrimSpace(footer))
	}
	return strings.Join(lines, "\n")
}

// City is a configured weather city.
type City struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

type faqCache struct {
	mtime    time.Time
	hasMtime bool
	rules    [][2]string
	loaded   bool
}

// Hub owns commands, reminders, weather, anniversaries, todos and scheduling.
type Hub struct {
	Cfg     config.Config
	Store   *store.Store
	App     AppClient
	WS      Bot
	Weather WeatherProvider
	Loc     *time.Location
	NowFunc func() time.Time

	faqMu sync.Mutex
	faq   faqCache

	retryMu     sync.Mutex
	annivRetry  map[int64]int64
	todoRetry   map[int64]int64
	weatherOnce sync.Mutex
}

// NewHub constructs the hub and initializes weather settings.
func NewHub(cfg config.Config, st *store.Store, app AppClient, ws Bot, weatherProvider WeatherProvider) (*Hub, error) {
	loc, err := time.LoadLocation(cfg.TZ)
	if err != nil || loc == nil {
		loc = time.FixedZone("CST", 8*3600)
	}
	h := &Hub{
		Cfg:        cfg,
		Store:      st,
		App:        app,
		WS:         ws,
		Weather:    weatherProvider,
		Loc:        loc,
		annivRetry: map[int64]int64{},
		todoRetry:  map[int64]int64{},
	}
	h.initWeatherSettings()
	return h, nil
}

// Now returns the current time in the configured timezone.
func (h *Hub) Now() time.Time {
	if h.NowFunc != nil {
		t := h.NowFunc()
		if t.Location() == h.Loc {
			return t
		}
		return t.In(h.Loc)
	}
	return time.Now().In(h.Loc)
}

// TouchHeartbeat updates /tmp/heartbeat for the container healthcheck.
func TouchHeartbeat() {
	_ = os.WriteFile(HeartbeatFile, []byte(strconv.FormatInt(time.Now().Unix(), 10)), 0o644)
}

// TouchHeartbeat is the method form used by the hub.
func (h *Hub) TouchHeartbeat() { TouchHeartbeat() }

// IsAdmin reports whether userid is in ADMIN_USERIDS.
func (h *Hub) IsAdmin(userid string) bool { return h.Cfg.IsAdmin(userid) }

// CanBroadcast reports whether userid may send @all broadcasts.
func (h *Hub) CanBroadcast(userid string) bool {
	if h.Cfg.AllowAllBroad {
		return true
	}
	return h.IsAdmin(userid)
}

// ListUsers returns WeCom contacts with stored H5 remark names overlaid.
func (h *Hub) ListUsers(ctx context.Context, force bool) ([]store.User, error) {
	if h.App == nil {
		return nil, fmt.Errorf("自建应用未初始化")
	}
	users, err := h.App.ListUsers(ctx, force)
	if err != nil {
		return nil, err
	}
	if h.Store != nil {
		users = h.Store.AttachH5Remarks(users)
	}
	return users, nil
}

// UserName resolves a display name (remark first), falling back to the userid.
func (h *Hub) UserName(ctx context.Context, userid string) string {
	userid = strings.TrimSpace(userid)
	if userid == "" {
		return ""
	}
	var stored *store.H5User
	if h.Store != nil {
		stored = h.Store.GetH5User(userid)
		if stored != nil && strings.TrimSpace(stored.RemarkName) != "" {
			return strings.TrimSpace(stored.RemarkName)
		}
	}
	if h.App != nil {
		users, err := h.App.ListUsers(ctx, false)
		if err == nil {
			for _, u := range users {
				if u.UserID == userid {
					if strings.TrimSpace(u.Name) != "" {
						return u.Name
					}
					break
				}
			}
		}
	}
	if stored != nil && strings.TrimSpace(stored.Name) != "" {
		return stored.Name
	}
	return userid
}

// displayNameWithFallback prefers the current stored display name for snapshots.
func (h *Hub) displayNameWithFallback(nameMap map[string]string, userid, fallback string) string {
	if userid == "@all" {
		return "全员"
	}
	if n := strings.TrimSpace(nameMap[userid]); n != "" {
		return n
	}
	if strings.TrimSpace(fallback) != "" {
		return fallback
	}
	if userid == "" {
		return ""
	}
	return userid
}

func (h *Hub) storedDisplayNames() map[string]string {
	if h.Store == nil {
		return map[string]string{}
	}
	return h.Store.H5DisplayNames()
}

// FmtLocal formats a unix timestamp as YYYY-MM-DD HH:MM in the configured timezone.
func (h *Hub) FmtLocal(ts int64) string {
	return time.Unix(ts, 0).In(h.Loc).Format("2006-01-02 15:04")
}

func truncRunes(s string, n int) string {
	if n < 0 {
		return s
	}
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n])
}

func runeLen(s string) int { return utf8.RuneCountInString(s) }

// NormalizeHHMM parses H:MM / HH:MM and returns zero-padded HH:MM.
func NormalizeHHMM(value string) (string, bool) {
	m := regexp.MustCompile(`^(\d{1,2}):(\d{2})$`).FindStringSubmatch(strings.TrimSpace(value))
	if m == nil {
		return "", false
	}
	hour, _ := strconv.Atoi(m[1])
	minute, _ := strconv.Atoi(m[2])
	if hour > 23 || minute > 59 {
		return "", false
	}
	return fmt.Sprintf("%02d:%02d", hour, minute), true
}

// ---------- FAQ ----------

func (h *Hub) loadFAQ() [][2]string {
	path := h.Cfg.FAQPath
	if path == "" {
		return nil
	}
	info, err := os.Stat(path)
	if err != nil {
		h.faqMu.Lock()
		h.faq = faqCache{}
		h.faqMu.Unlock()
		return nil
	}
	h.faqMu.Lock()
	defer h.faqMu.Unlock()
	if h.faq.loaded && info.ModTime().Equal(h.faq.mtime) {
		return append([][2]string(nil), h.faq.rules...)
	}
	var rules [][2]string
	raw, err := os.ReadFile(path)
	if err == nil {
		var data any
		if err := json.Unmarshal(raw, &data); err == nil {
			var items []any
			switch x := data.(type) {
			case []any:
				items = x
			case map[string]any:
				if arr, ok := x["rules"].([]any); ok {
					items = arr
				}
			}
			for _, it := range items {
				m, ok := it.(map[string]any)
				if !ok {
					continue
				}
				keyword := strings.TrimSpace(weather.ToStr(m["keyword"]))
				reply := strings.TrimSpace(weather.ToStr(m["reply"]))
				if keyword != "" && reply != "" {
					rules = append(rules, [2]string{keyword, reply})
				}
			}
		} else {
			log.Printf("[hub] 读取 FAQ 配置失败：%s: %v", path, err)
		}
	}
	h.faq = faqCache{mtime: info.ModTime(), hasMtime: true, rules: rules, loaded: true}
	return append([][2]string(nil), rules...)
}

// ---------- weather settings ----------

func (h *Hub) weatherCities() []City {
	if raw, ok := h.Store.GetSetting("weather_cities"); ok && strings.TrimSpace(raw) != "" {
		var data []City
		if err := json.Unmarshal([]byte(raw), &data); err == nil {
			var out []City
			for _, item := range data {
				cid := strings.TrimSpace(item.ID)
				name := strings.TrimSpace(item.Name)
				if cid != "" {
					if name == "" {
						name = cid
					}
					out = append(out, City{ID: cid, Name: name})
				}
			}
			if len(out) > 0 {
				return out
			}
		}
		log.Printf("[hub] weather_cities 配置解析失败，回退到旧配置")
	}
	cityID := h.Store.GetSettingOr("weather_city_id", h.Cfg.QWeatherCity)
	if cityID == "" {
		cityID = h.Cfg.QWeatherCity
	}
	cityName := h.Store.GetSettingOr("weather_city_name", h.Cfg.QWeatherCityName)
	if cityName == "" {
		cityName = h.Cfg.QWeatherCityName
	}
	return []City{{ID: cityID, Name: cityName}}
}

func (h *Hub) weatherTimes() []string {
	if raw, ok := h.Store.GetSetting("weather_times"); ok && strings.TrimSpace(raw) != "" {
		var data []any
		if err := json.Unmarshal([]byte(raw), &data); err == nil {
			var times []string
			for _, item := range data {
				if norm, ok := NormalizeHHMM(weather.ToStr(item)); ok {
					found := false
					for _, t := range times {
						if t == norm {
							found = true
							break
						}
					}
					if !found {
						times = append(times, norm)
					}
				}
			}
			if len(times) > 0 {
				return times
			}
		}
		log.Printf("[hub] weather_times 配置解析失败，回退到旧配置")
	}
	legacy := h.Store.GetSettingOr("weather_time", h.Cfg.WeatherTime)
	if legacy == "" {
		legacy = h.Cfg.WeatherTime
	}
	norm, ok := NormalizeHHMM(legacy)
	if !ok {
		norm = DefaultWeatherAt
	}
	return []string{norm}
}

func (h *Hub) saveWeatherCities(cities []City) {
	raw, _ := json.Marshal(cities)
	_ = h.Store.SetSetting("weather_cities", string(raw))
}

func (h *Hub) saveWeatherTimes(times []string) {
	raw, _ := json.Marshal(times)
	_ = h.Store.SetSetting("weather_times", string(raw))
}

func (h *Hub) initWeatherSettings() {
	if _, ok := h.Store.GetSetting("weather_enabled"); !ok {
		enabled := "0"
		if h.Cfg.WeatherReady() && h.Cfg.WeatherEnabled {
			enabled = "1"
		}
		_ = h.Store.SetSetting("weather_enabled", enabled)
	}
	migrated := false
	if _, ok := h.Store.GetSetting("weather_cities"); !ok {
		cityID := h.Store.GetSettingOr("weather_city_id", h.Cfg.QWeatherCity)
		if cityID == "" {
			cityID = h.Cfg.QWeatherCity
		}
		cityName := h.Store.GetSettingOr("weather_city_name", h.Cfg.QWeatherCityName)
		if cityName == "" {
			cityName = h.Cfg.QWeatherCityName
		}
		h.saveWeatherCities([]City{{ID: cityID, Name: cityName}})
		migrated = true
	}
	if _, ok := h.Store.GetSetting("weather_times"); !ok {
		var times []string
		rawTimes := h.Cfg.WeatherTimes
		if len(rawTimes) == 0 {
			rawTimes = []string{h.Cfg.WeatherTime}
		}
		for _, item := range rawTimes {
			if norm, ok := NormalizeHHMM(item); ok {
				dup := false
				for _, t := range times {
					if t == norm {
						dup = true
						break
					}
				}
				if !dup {
					times = append(times, norm)
				}
			}
		}
		if len(times) == 0 {
			times = []string{DefaultWeatherAt}
		}
		h.saveWeatherTimes(times)
		migrated = true
	}
	if _, ok := h.Store.GetSetting("weather_next_at"); migrated || !ok {
		h.recalcWeatherNext()
	}
}

func (h *Hub) recalcWeatherNext() int64 {
	times := h.weatherTimes()
	if len(times) == 0 {
		times = []string{DefaultWeatherAt}
	}
	now := h.Now()
	var cands []time.Time
	for _, hhmm := range times {
		if cand, err := weather.NextDailyAt(now, hhmm); err == nil {
			cands = append(cands, cand)
		}
	}
	var nxt time.Time
	if len(cands) == 0 {
		nxt, _ = weather.NextDailyAt(now, DefaultWeatherAt)
	} else {
		nxt = cands[0]
		for _, c := range cands[1:] {
			if c.Before(nxt) {
				nxt = c
			}
		}
	}
	ts := nxt.Unix()
	_ = h.Store.SetSetting("weather_next_at", strconv.FormatInt(ts, 10))
	return ts
}

// GetWeatherSettings returns the weather configuration payload for the H5 API.
func (h *Hub) GetWeatherSettings() map[string]any {
	cities := h.weatherCities()
	times := h.weatherTimes()
	nextAt, _ := strconv.ParseInt(strings.TrimSpace(h.Store.GetSettingOr("weather_next_at", "0")), 10, 64)
	first := City{}
	if len(cities) > 0 {
		first = cities[0]
	}
	firstTime := ""
	if len(times) > 0 {
		firstTime = times[0]
	}
	nextText := ""
	if nextAt != 0 {
		nextText = h.FmtLocal(nextAt)
	}
	if cities == nil {
		cities = []City{}
	}
	if times == nil {
		times = []string{}
	}
	return map[string]any{
		"enabled":    h.Store.GetSettingOr("weather_enabled", "0") == "1",
		"times":      times,
		"time":       firstTime,
		"cities":     cities,
		"city_id":    first.ID,
		"city_name":  first.Name,
		"next_at":    nextAt,
		"next_text":  nextText,
		"configured": h.Cfg.WeatherReady(),
	}
}

// UpdateWeatherSettings validates and saves multi-city/multi-time weather settings.
func (h *Hub) UpdateWeatherSettings(ctx context.Context, enabled bool, times []string, timesSet bool, cities []any, citiesSet bool, timeStr, city string) (map[string]any, error) {
	var rawTimes []string
	if timesSet {
		for _, t := range times {
			if s := strings.TrimSpace(t); s != "" {
				rawTimes = append(rawTimes, s)
			}
		}
	} else if strings.TrimSpace(timeStr) != "" {
		rawTimes = []string{strings.TrimSpace(timeStr)}
	} else {
		rawTimes = h.weatherTimes()
	}
	var normTimes []string
	for _, item := range rawTimes {
		norm, ok := NormalizeHHMM(item)
		if !ok {
			return nil, &weather.WeatherError{Msg: "时间格式应为 HH:MM，例如 07:30"}
		}
		found := false
		for _, t := range normTimes {
			if t == norm {
				found = true
				break
			}
		}
		if !found {
			normTimes = append(normTimes, norm)
		}
	}
	if len(normTimes) == 0 {
		return nil, &weather.WeatherError{Msg: "至少配置一个发送时间"}
	}
	if len(normTimes) > 8 {
		return nil, &weather.WeatherError{Msg: "发送时间最多配置 8 个"}
	}

	var rawCities []any
	if citiesSet {
		for _, c := range cities {
			switch x := c.(type) {
			case string:
				if strings.TrimSpace(x) != "" {
					rawCities = append(rawCities, x)
				}
			case map[string]any:
				id := strings.TrimSpace(weather.ToStr(x["id"]))
				name := strings.TrimSpace(weather.ToStr(x["name"]))
				if id != "" || name != "" {
					rawCities = append(rawCities, x)
				}
			case City:
				if strings.TrimSpace(x.ID) != "" || strings.TrimSpace(x.Name) != "" {
					rawCities = append(rawCities, x)
				}
			default:
				if s := strings.TrimSpace(weather.ToStr(c)); s != "" && s != "<nil>" {
					rawCities = append(rawCities, s)
				}
			}
		}
	} else if strings.TrimSpace(city) != "" {
		rawCities = []any{city}
	} else {
		for _, c := range h.weatherCities() {
			rawCities = append(rawCities, c)
		}
	}
	if len(rawCities) == 0 {
		return nil, &weather.WeatherError{Msg: "至少配置一个城市"}
	}
	if len(rawCities) > 8 {
		return nil, &weather.WeatherError{Msg: "城市最多配置 8 个"}
	}
	if enabled && !h.Cfg.WeatherReady() {
		return nil, &weather.WeatherError{Msg: "未配置 QWEATHER_API_KEY，无法开启天气推送"}
	}

	existing := h.weatherCities()
	byAlias := map[string]City{}
	for _, c := range existing {
		byAlias[c.ID] = c
		byAlias[c.Name] = c
	}
	var resolved []City
	lookup := func(keyword string) (City, error) {
		if !h.Cfg.WeatherReady() {
			return City{}, &weather.WeatherError{Msg: "未配置 QWEATHER_API_KEY，无法查询城市"}
		}
		if h.Weather == nil {
			return City{}, &weather.WeatherError{Msg: "未配置和风天气服务"}
		}
		cid, display, err := h.Weather.LookupCity(ctx, h.Cfg.QWeatherAPIKey, keyword)
		if err != nil {
			return City{}, err
		}
		return City{ID: cid, Name: display}, nil
	}
	for _, item := range rawCities {
		var cityObj City
		switch x := item.(type) {
		case City:
			if strings.TrimSpace(x.ID) != "" {
				name := strings.TrimSpace(x.Name)
				if name == "" {
					name = x.ID
				}
				cityObj = City{ID: strings.TrimSpace(x.ID), Name: name}
			} else {
				obj, err := lookup(strings.TrimSpace(x.Name))
				if err != nil {
					return nil, err
				}
				cityObj = obj
			}
		case map[string]any:
			cid := strings.TrimSpace(weather.ToStr(x["id"]))
			name := strings.TrimSpace(weather.ToStr(x["name"]))
			if cid == "" {
				if name == "" {
					continue
				}
				obj, err := lookup(name)
				if err != nil {
					return nil, err
				}
				cityObj = obj
			} else {
				if name == "" {
					name = cid
				}
				cityObj = City{ID: cid, Name: name}
			}
		default:
			keyword := strings.TrimSpace(weather.ToStr(item))
			if keyword == "" {
				continue
			}
			if hit, ok := byAlias[keyword]; ok {
				cityObj = hit
			} else {
				obj, err := lookup(keyword)
				if err != nil {
					return nil, err
				}
				cityObj = obj
			}
		}
		dup := false
		for _, c := range resolved {
			if c.ID == cityObj.ID {
				dup = true
				break
			}
		}
		if !dup {
			resolved = append(resolved, cityObj)
		}
	}
	if len(resolved) == 0 {
		return nil, &weather.WeatherError{Msg: "至少配置一个有效城市"}
	}
	enabledStr := "0"
	if enabled {
		enabledStr = "1"
	}
	_ = h.Store.SetSetting("weather_enabled", enabledStr)
	h.saveWeatherTimes(normTimes)
	h.saveWeatherCities(resolved)
	h.recalcWeatherNext()
	h.TouchHeartbeat()
	return h.GetWeatherSettings(), nil
}

// ---------- weather text formatting ----------

func (h *Hub) ws(str string, def string) string {
	s := strings.TrimSpace(str)
	if s == "" {
		return def
	}
	return s
}

func sVal(v any, def string) string {
	if v == nil {
		return def
	}
	s := strings.TrimSpace(weather.ToStr(v))
	if s == "" {
		return def
	}
	return s
}

func clockVal(v any) string {
	s := strings.TrimSpace(weather.ToStr(v))
	if runeLen(s) >= 16 && strings.Contains(s, "T") && len(s) >= 16 {
		return s[11:16]
	}
	return s
}

func warningTime(v any) string {
	s := strings.TrimSpace(weather.ToStr(v))
	if len(s) >= 16 && strings.Contains(s, "T") {
		return s[5:10] + " " + s[11:16]
	}
	return ""
}

func uvText(v any) string {
	s := strings.TrimSpace(weather.ToStr(v))
	f, err := strconv.ParseFloat(s, 64)
	if err != nil {
		return ""
	}
	n := int(math.Trunc(f))
	switch {
	case n <= 2:
		return "最弱"
	case n <= 4:
		return "弱"
	case n <= 6:
		return "中等"
	case n <= 8:
		return "强"
	case n <= 10:
		return "很强"
	default:
		return "极强"
	}
}

func windStr(dirc, scale any) string {
	d := strings.TrimSpace(weather.ToStr(dirc))
	s := strings.TrimSpace(weather.ToStr(scale))
	if d != "" && s != "" {
		return d + " " + s + " 级"
	}
	if d != "" {
		return d
	}
	if s != "" {
		return s + " 级"
	}
	return ""
}

var (
	tipSentenceRe = regexp.MustCompile(`[。；;]`)
	tipClauseRe   = regexp.MustCompile(`[，,、]`)
)

func shortTip(text string, maxLen int) string {
	if maxLen <= 0 {
		maxLen = 14
	}
	first := tipSentenceRe.Split(strings.TrimSpace(text), 2)[0]
	var clauses []string
	for _, c := range tipClauseRe.Split(first, -1) {
		if s := strings.TrimSpace(c); s != "" {
			clauses = append(clauses, s)
		}
	}
	tip := ""
	for _, clause := range clauses {
		for _, k := range []string{"建议", "注意", "请", "不宜", "可", "适", "需要", "避免"} {
			if strings.Contains(clause, k) {
				tip = clause
				break
			}
		}
		if tip != "" {
			break
		}
	}
	if tip == "" && len(clauses) > 0 {
		tip = clauses[0]
	}
	if runeLen(tip) > maxLen {
		tip = truncRunes(tip, maxLen-1) + "…"
	}
	return tip
}

func (h *Hub) indexLine(indices []map[string]any, keys []string, icon, label string, withTip bool) string {
	var item map[string]any
	for _, key := range keys {
		for _, it := range indices {
			if strings.Contains(sVal(it["name"], ""), key) {
				item = it
				break
			}
		}
		if item != nil {
			break
		}
	}
	if item == nil {
		return ""
	}
	cat := sVal(item["category"], "")
	if cat == "" {
		return ""
	}
	tip := ""
	if withTip {
		tip = shortTip(sVal(item["text"], ""), 14)
	}
	if tip != "" && !strings.Contains(cat, tip) && !strings.Contains(tip, cat) {
		return fmt.Sprintf("%s %s：%s，%s", icon, label, cat, tip)
	}
	return fmt.Sprintf("%s %s：%s", icon, label, cat)
}

func airLine(air map[string]any) string {
	aqi := sVal(air["aqi"], "")
	if aqi == "" {
		return ""
	}
	cat := sVal(air["category"], "")
	primary := sVal(air["primary"], "")
	line := "💨 空气质量"
	if cat != "" {
		line += " " + cat + " ·"
	}
	line += " AQI " + aqi
	if primary != "" && primary != "无" && primary != "-" && primary != "NA" && primary != "N/A" {
		line += "（首要 " + primary + "）"
	}
	return line
}

// WeatherCityText renders one city's weather block (full or compact).
func (h *Hub) WeatherCityText(b weather.Bundle, compact bool) string {
	now := b.Now
	days := b.Daily
	var today, tomorrow map[string]any
	if len(days) > 0 {
		today = days[0]
	}
	if len(days) > 1 {
		tomorrow = days[1]
	}
	air := b.Air
	indices := b.Indices
	warnings := b.Warnings

	dayText := func(day map[string]any) string {
		d := sVal(day["textDay"], "")
		n := sVal(day["textNight"], "")
		if d != "" && n != "" && n != d {
			return d + "转" + n
		}
		if d != "" {
			return d
		}
		return n
	}
	dayLine := func(prefix string, day map[string]any) string {
		parts := []string{"📅 " + prefix}
		if desc := dayText(day); desc != "" {
			parts = append(parts, desc)
		}
		tmin := sVal(day["tempMin"], "")
		tmax := sVal(day["tempMax"], "")
		if tmin != "" || tmax != "" {
			lo, hi := tmin, tmax
			if lo == "" {
				lo = "?"
			}
			if hi == "" {
				hi = "?"
			}
			parts = append(parts, lo+"~"+hi+"℃")
		}
		line := strings.Join(parts, " ")
		if wd := windStr(day["windDirDay"], day["windScaleDay"]); wd != "" {
			line += " · " + wd
		}
		return line
	}

	type warnLabel struct{ label, end string }
	var labels []warnLabel
	for _, w := range warnings {
		typ := sVal(w["typeName"], "")
		level := sVal(w["level"], "")
		label := ""
		if typ != "" {
			base := typ
			if strings.Contains(typ, "预警") {
				base = strings.ReplaceAll(typ, "预警", "")
			}
			if level != "" {
				label = base + level + "预警"
			} else {
				label = base + "预警"
			}
		} else {
			label = sVal(w["title"], "气象预警")
			if runeLen(label) > 26 {
				label = truncRunes(label, 25) + "…"
			}
		}
		labels = append(labels, warnLabel{label, warningTime(w["endTime"])})
	}

	nowParts := []string{"🌡 现在"}
	if descNow := sVal(now["text"], ""); descNow != "" {
		nowParts = append(nowParts, descNow)
	}
	if temp := sVal(now["temp"], ""); temp != "" {
		nowParts = append(nowParts, temp+"℃")
	}
	nowLine := strings.Join(nowParts, " ")
	if feels := sVal(now["feelsLike"], ""); feels != "" {
		nowLine += "（体感 " + feels + "℃）"
	}

	var extraNow []string
	if wn := windStr(now["windDir"], now["windScale"]); wn != "" {
		extraNow = append(extraNow, wn)
	}
	if humidity := sVal(now["humidity"], ""); humidity != "" {
		extraNow = append(extraNow, "湿度 "+humidity+"%")
	}
	if vis := sVal(now["vis"], ""); vis != "" {
		extraNow = append(extraNow, "能见度 "+vis+"km")
	}
	airText := airLine(air)

	type idxSpec struct {
		keys  []string
		icon  string
		label string
	}
	specs := []idxSpec{
		{[]string{"穿衣"}, "👕", "穿衣"},
		{[]string{"感冒"}, "🤧", "感冒"},
		{[]string{"洗车"}, "🚗", "洗车"},
		{[]string{"空气污染扩散", "空气扩散"}, "🪟", "空气扩散"},
	}
	var idxLines []string
	for _, sp := range specs {
		if line := h.indexLine(indices, sp.keys, sp.icon, sp.label, !compact); line != "" {
			idxLines = append(idxLines, line)
		}
	}

	if compact {
		var lines []string
		if len(labels) > 0 {
			more := ""
			if len(labels) > 4 {
				more = fmt.Sprintf(" 等 %d 条", len(labels))
			}
			var ls []string
			for _, lb := range labels {
				if len(ls) >= 4 {
					break
				}
				ls = append(ls, lb.label)
			}
			lines = append(lines, "⚠️ "+strings.Join(ls, "、")+more)
		}
		line := nowLine
		if len(extraNow) > 0 {
			line += " · " + strings.Join(extraNow, " · ")
		}
		lines = append(lines, line)
		if airText != "" {
			lines = append(lines, airText)
		}
		if today != nil {
			lines = append(lines, dayLine("今天", today))
		}
		if tomorrow != nil {
			lines = append(lines, dayLine("明天", tomorrow))
		}
		if len(idxLines) > 0 {
			lines = append(lines, strings.Join(idxLines, " · "))
		}
		return strings.Join(lines, "\n")
	}

	var sections []string
	if len(labels) > 0 {
		warnLines := []string{"⚠️ 气象预警"}
		for i, lb := range labels {
			if i >= 4 {
				break
			}
			line := "· " + lb.label
			if lb.end != "" {
				line += "（至 " + lb.end + "）"
			}
			warnLines = append(warnLines, line)
		}
		if len(labels) > 4 {
			warnLines = append(warnLines, fmt.Sprintf("· 另有 %d 条预警", len(labels)-4))
		}
		sections = append(sections, strings.Join(warnLines, "\n"))
	}

	curLines := []string{nowLine}
	if len(extraNow) > 0 {
		curLines = append(curLines, "🌬 "+strings.Join(extraNow, " · "))
	}
	if airText != "" {
		curLines = append(curLines, airText)
	}
	if today != nil {
		curLines = append(curLines, dayLine("今天", today))
		var sunParts []string
		sunrise := clockVal(today["sunrise"])
		sunset := clockVal(today["sunset"])
		if sunrise != "" && sunset != "" {
			sunParts = append(sunParts, fmt.Sprintf("日出 %s / 日落 %s", sunrise, sunset))
		}
		if uv := uvText(today["uvIndex"]); uv != "" {
			sunParts = append(sunParts, "紫外线 "+uv)
		}
		if len(sunParts) > 0 {
			curLines = append(curLines, "🌅 "+strings.Join(sunParts, " · "))
		}
	}
	sections = append(sections, strings.Join(curLines, "\n"))
	if len(idxLines) > 0 {
		sections = append(sections, strings.Join(idxLines, "\n"))
	}
	if tomorrow != nil {
		sections = append(sections, dayLine("明天", tomorrow))
	}
	return strings.Join(sections, "\n\n")
}

// BuildWeatherDigest fetches all configured cities and formats a weather card.
func (h *Hub) BuildWeatherDigest(ctx context.Context, header string) (string, error) {
	if header == "" {
		header = "☀️ 天气早报"
	}
	cities := h.weatherCities()
	if len(cities) == 0 {
		return "", &weather.WeatherError{Msg: "还没有配置天气城市"}
	}
	if h.Weather == nil {
		return "", &weather.WeatherError{Msg: "未配置和风天气服务"}
	}
	type block struct {
		name string
		data weather.Bundle
	}
	var blocks []block
	var failed []string
	for _, c := range cities {
		b, err := h.Weather.FetchBundle(ctx, h.Cfg.QWeatherAPIKey, c.ID, c.Name)
		if err != nil {
			failed = append(failed, fmt.Sprintf("%s（%v）", c.Name, err))
			continue
		}
		blocks = append(blocks, block{c.Name, b})
	}
	if len(failed) > 0 {
		return "", &weather.WeatherError{Msg: "获取天气失败：" + strings.Join(failed, "；")}
	}
	stamp := h.Now().Format("01-02 15:04")
	footer := "🕘 " + stamp + " · 小云助手"
	if len(cities) == 1 {
		return FormatCard(header+" · "+blocks[0].name, h.WeatherCityText(blocks[0].data, false), footer), nil
	}
	var parts []string
	for _, blk := range blocks {
		parts = append(parts, "📍 "+blk.name+"\n"+h.WeatherCityText(blk.data, true))
	}
	return FormatCard(header, strings.Join(parts, "\n\n"), footer), nil
}

// SendWeatherNow sends a manual weather report to @all.
func (h *Hub) SendWeatherNow(ctx context.Context, actor string) (string, error) {
	if !h.Cfg.WeatherReady() {
		return "", &weather.WeatherError{Msg: "未配置 QWEATHER_API_KEY，无法发送天气"}
	}
	text, err := h.BuildWeatherDigest(ctx, "☀️ 天气速报")
	if err != nil {
		return "", err
	}
	if h.App == nil {
		return "", fmt.Errorf("自建应用未初始化")
	}
	if _, err := h.App.SendText(ctx, "@all", text); err != nil {
		return "", err
	}
	var names []string
	for _, c := range h.weatherCities() {
		names = append(names, c.Name)
	}
	joined := strings.Join(names, "、")
	h.Store.AddLog(actor, "weather_sent", "手动发送 · "+joined)
	log.Printf("[hub] 手动天气推送已发送给全员（%s，by %s）", joined, actor)
	return text, nil
}

// ProcessWeather runs the scheduled weather push if due.
func (h *Hub) ProcessWeather(ctx context.Context) {
	if !h.Cfg.WeatherReady() {
		return
	}
	if h.Store.GetSettingOr("weather_enabled", "0") != "1" {
		return
	}
	nextAt, _ := strconv.ParseInt(strings.TrimSpace(h.Store.GetSettingOr("weather_next_at", "0")), 10, 64)
	if nextAt <= 0 {
		h.recalcWeatherNext()
		return
	}
	nowTS := time.Now().Unix()
	if nextAt > nowTS {
		return
	}
	text, err := h.BuildWeatherDigest(ctx, "☀️ 天气早报")
	if err == nil {
		if h.App == nil {
			err = fmt.Errorf("自建应用未初始化")
		} else {
			_, err = h.App.SendText(ctx, "@all", text)
		}
	}
	if err != nil {
		log.Printf("[hub] 天气推送发送失败，10 分钟后重试：%v", err)
		_ = h.Store.SetSetting("weather_next_at", strconv.FormatInt(nowTS+600, 10))
		return
	}
	var names []string
	for _, c := range h.weatherCities() {
		names = append(names, c.Name)
	}
	joined := strings.Join(names, "、")
	log.Printf("[hub] 天气推送已发送给全员（%s）", joined)
	h.Store.AddLog("system", "weather_sent", fmt.Sprintf("自动 · %s · %s", joined, h.FmtLocal(nowTS)))
	ts := h.recalcWeatherNext()
	log.Printf("[hub] 下一次天气推送：%s", h.FmtLocal(ts))
}
