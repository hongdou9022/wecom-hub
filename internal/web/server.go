package web

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io"
	"log"
	"math"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/hongdou9022/wecom-hub/app/static"
	"github.com/hongdou9022/wecom-hub/internal/auth"
	"github.com/hongdou9022/wecom-hub/internal/config"
	"github.com/hongdou9022/wecom-hub/internal/hub"
	"github.com/hongdou9022/wecom-hub/internal/portal"
	"github.com/hongdou9022/wecom-hub/internal/store"
	"github.com/hongdou9022/wecom-hub/internal/weather"
)

const (
	cookieDays = 30
	maxFails   = 5
	lockSecs   = 15 * 60
)

// ActionLabels maps audit action codes to Chinese labels.
var ActionLabels = map[string]string{
	"reminder_create":    "创建提醒",
	"reminder_cancel":    "取消提醒",
	"reminder_edit":      "编辑提醒",
	"reminder_snooze":    "稍后提醒",
	"reminder_pause":     "暂停提醒",
	"reminder_resume":    "恢复提醒",
	"reminder_sent":      "发送提醒",
	"reminder_escalated": "未确认通知",
	"broadcast":          "全员通报",
	"send_immediate":     "即时消息",
	"todo_add":           "添加待办",
	"todo_done":          "完成待办",
	"todo_undo":          "恢复待办",
	"todo_delete":        "删除待办",
	"todo_sent":          "待办提醒",
	"template_add":       "添加模板",
	"template_delete":    "删除模板",
	"anniversary_add":    "添加纪念日",
	"anniversary_delete": "删除纪念日",
	"anniversary_sent":   "纪念日提醒",
	"pin_reset":          "重置登录码",
	"pin_change":         "修改登录码",
	"wx_bind":            "绑定微信",
	"wx_unbind":          "解绑微信",
	"weather_update":     "天气设置",
	"weather_sent":       "天气早报",
}

type loginState struct {
	count       int
	lockedUntil float64
}

// Server exposes the H5 panel, management API and confirm pages.
type Server struct {
	Cfg     config.Config
	Hub     *hub.Hub
	Store   *store.Store
	WXMP    *portal.Service
	Secret  string
	mux     *http.ServeMux
	failsMu sync.Mutex
	fails   map[string]*loginState
}

// New creates a web server and registers all routes.
func New(cfg config.Config, h *hub.Hub) *Server {
	s := &Server{
		Cfg:    cfg,
		Hub:    h,
		Store:  h.Store,
		WXMP:   portal.NewService(cfg.WXMPAppID, cfg.WXMPAppSecret, cfg.WXMPMenuURL, cfg.WXMPMenuName),
		Secret: auth.SessionSecret(cfg.H5SessionSecret, cfg.APIKey),
		mux:    http.NewServeMux(),
		fails:  map[string]*loginState{},
	}
	s.registerRoutes()
	return s
}

// Handler returns the root HTTP handler.
func (s *Server) Handler() http.Handler { return s.mux }

func (s *Server) registerRoutes() {
	m := s.mux
	m.HandleFunc("GET /{$}", s.index)
	m.HandleFunc("GET /favicon.ico", s.favicon)
	m.HandleFunc("GET /c/{token}", s.confirmPage)

	m.HandleFunc("GET /healthz", s.healthz)
	m.HandleFunc("POST /api/broadcast", s.apiBroadcast)
	m.HandleFunc("POST /api/send", s.apiSend)
	m.HandleFunc("GET /api/help", s.apiHelp)

	m.HandleFunc("GET /h5/api/members", s.members)
	m.HandleFunc("POST /h5/api/login", s.login)
	m.HandleFunc("POST /h5/api/logout", s.logout)
	m.HandleFunc("GET /h5/api/session", s.sessionInfo)
	m.HandleFunc("GET /wx/oauth", s.wxOAuthStart)
	m.HandleFunc("GET /wx/callback", s.wxOAuthCallback)

	m.HandleFunc("GET /h5/api/reminders", s.listReminders)
	m.HandleFunc("POST /h5/api/reminders", s.createReminder)
	m.HandleFunc("POST /h5/api/reminders/{rid}", s.editReminder)
	m.HandleFunc("DELETE /h5/api/reminders/{rid}", s.cancelReminder)
	m.HandleFunc("POST /h5/api/reminders/{rid}/snooze", s.snoozeReminder)
	m.HandleFunc("POST /h5/api/reminders/{rid}/pause", s.pauseReminder)
	m.HandleFunc("POST /h5/api/reminders/{rid}/resume", s.resumeReminder)
	m.HandleFunc("GET /h5/api/history", s.history)
	m.HandleFunc("POST /h5/api/send", s.sendNow)
	m.HandleFunc("POST /h5/api/broadcast", s.broadcast)

	m.HandleFunc("GET /h5/api/todos", s.listTodos)
	m.HandleFunc("POST /h5/api/todos", s.createTodo)
	m.HandleFunc("POST /h5/api/todos/{tid}/toggle", s.toggleTodo)
	m.HandleFunc("DELETE /h5/api/todos/{tid}", s.deleteTodo)

	m.HandleFunc("GET /h5/api/templates", s.listTemplates)
	m.HandleFunc("POST /h5/api/templates", s.createTemplate)
	m.HandleFunc("DELETE /h5/api/templates/{tid}", s.deleteTemplate)

	m.HandleFunc("GET /h5/api/calendar", s.calendarView)
	m.HandleFunc("GET /h5/api/lunar/leap-month", s.lunarLeapMonthInfo)
	m.HandleFunc("GET /h5/api/anniversaries", s.listAnniversaries)
	m.HandleFunc("POST /h5/api/anniversaries", s.createAnniversary)
	m.HandleFunc("DELETE /h5/api/anniversaries/{aid}", s.deleteAnniversary)

	m.HandleFunc("GET /h5/api/logs", s.listLogs)
	m.HandleFunc("GET /h5/api/weather", s.getWeather)
	m.HandleFunc("POST /h5/api/admin/weather", s.adminWeather)
	m.HandleFunc("POST /h5/api/admin/weather/send", s.adminWeatherSend)
	m.HandleFunc("POST /h5/api/me/pin", s.changeOwnPin)
	m.HandleFunc("GET /h5/api/admin/users", s.adminUsers)
	m.HandleFunc("POST /h5/api/admin/users/{userid}/pin", s.adminResetPin)
	m.HandleFunc("POST /h5/api/admin/users/{userid}/wx/unbind", s.adminUnbindWX)
}

// ---------- JSON / request helpers ----------

func writeJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(payload)
}

func writeErr(w http.ResponseWriter, msg string, status int) {
	writeJSON(w, status, map[string]any{"ok": false, "error": msg})
}

func readJSONMap(r *http.Request) (map[string]any, error) {
	body, err := io.ReadAll(r.Body)
	if err != nil {
		return nil, err
	}
	var data map[string]any
	if err := json.Unmarshal(body, &data); err != nil {
		return nil, err
	}
	if data == nil {
		return nil, errors.New("not an object")
	}
	return data, nil
}

func pyStr(v any) string {
	switch x := v.(type) {
	case nil:
		return "None"
	case string:
		return x
	case float64:
		if x == math.Trunc(x) && !math.IsInf(x, 0) {
			return strconv.FormatInt(int64(x), 10)
		}
		return strconv.FormatFloat(x, 'f', -1, 64)
	case json.Number:
		return x.String()
	case bool:
		if x {
			return "True"
		}
		return "False"
	case int:
		return strconv.Itoa(x)
	case int64:
		return strconv.FormatInt(x, 10)
	default:
		return fmt.Sprint(x)
	}
}

// fieldStr mirrors str(data.get(key, "")).strip() for string fields.
func fieldStr(data map[string]any, key string) string {
	v, ok := data[key]
	if !ok || v == nil {
		return ""
	}
	return strings.TrimSpace(pyStr(v))
}

func fieldStrOr(data map[string]any, key, def string) string {
	v, ok := data[key]
	if !ok || v == nil {
		return def
	}
	s := strings.TrimSpace(pyStr(v))
	if s == "" {
		return def
	}
	return s
}

func boolFromAny(v any) bool {
	switch x := v.(type) {
	case nil:
		return false
	case bool:
		return x
	case float64:
		return x != 0
	case int:
		return x != 0
	case string:
		s := strings.ToLower(strings.TrimSpace(x))
		return s != "" && s != "0" && s != "false" && s != "off" && s != "no"
	default:
		return true
	}
}

func runeLen(s string) int { return utf8.RuneCountInString(s) }

func truncRunes(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n])
}

func (s *Server) syncedUsers(ctx context.Context) ([]store.User, error) {
	if s.Hub.App == nil {
		return nil, nil
	}
	users, err := s.Hub.App.ListUsers(ctx, false)
	if err != nil {
		return nil, err
	}
	if err := s.Store.SyncH5Users(users, s.Cfg.AdminUserIDs); err != nil {
		return nil, err
	}
	return users, nil
}

func nameMapOf(users []store.User) map[string]string {
	m := make(map[string]string, len(users))
	for _, u := range users {
		name := u.Name
		if name == "" {
			name = u.UserID
		}
		m[u.UserID] = name
	}
	return m
}

func userNameFromMap(m map[string]string, uid string) string {
	if uid == "" {
		return ""
	}
	if n, ok := m[uid]; ok {
		return n
	}
	return uid
}

func userPayload(u *store.H5User) map[string]any {
	name := u.Name
	if name == "" {
		name = u.UserID
	}
	return map[string]any{
		"userid":   u.UserID,
		"name":     name,
		"is_admin": u.IsAdmin,
	}
}

func (s *Server) writeAuthErr(w http.ResponseWriter, status int, msg string) {
	writeErr(w, msg, status)
}

func (s *Server) authUser(r *http.Request) (*store.H5User, bool) {
	c, err := r.Cookie(auth.CookieName)
	if err != nil {
		return nil, false
	}
	sess, err := auth.ParseToken(s.Secret, c.Value)
	if err != nil {
		return nil, false
	}
	user := s.Store.GetH5User(sess.UID)
	if user == nil {
		return nil, false
	}
	return user, true
}

// requireAuth writes the 401 response and returns nil when unauthenticated.
func (s *Server) requireAuth(w http.ResponseWriter, r *http.Request) *store.H5User {
	c, err := r.Cookie(auth.CookieName)
	if err != nil {
		writeErr(w, "请先登录", http.StatusUnauthorized)
		return nil
	}
	sess, err := auth.ParseToken(s.Secret, c.Value)
	if err != nil {
		writeErr(w, "请先登录", http.StatusUnauthorized)
		return nil
	}
	user := s.Store.GetH5User(sess.UID)
	if user == nil {
		writeErr(w, "账号不存在，请重新登录", http.StatusUnauthorized)
		return nil
	}
	return user
}

func (s *Server) writeAppErr(w http.ResponseWriter, err error) {
	var ue *hub.UserError
	if errors.As(err, &ue) {
		if ue.Forbidden {
			writeErr(w, ue.Msg, http.StatusForbidden)
		} else {
			writeErr(w, ue.Msg, http.StatusBadRequest)
		}
		return
	}
	var we *weather.WeatherError
	if errors.As(err, &we) {
		writeErr(w, we.Msg, http.StatusBadRequest)
		return
	}
	writeErr(w, err.Error(), http.StatusInternalServerError)
}

// ---------- static / confirm / health ----------

func (s *Server) index(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-cache")
	_, _ = w.Write(static.IndexHTML)
}

func (s *Server) favicon(w http.ResponseWriter, r *http.Request) {
	w.WriteHeader(http.StatusNoContent)
}

func confirmPageHTML(title, message, detail string, ok bool) string {
	color := "#e5484d"
	icon := "⚠️"
	if ok {
		color = "#12a150"
		icon = "✅"
	}
	detailHTML := ""
	if detail != "" {
		detailHTML = `<div class="detail">` + html.EscapeString(detail) + `</div>`
	}
	return fmt.Sprintf(`<!doctype html>
<html lang="zh-CN"><head><meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<title>%s</title>
<style>
  body{margin:0;padding:0;background:#f3f4f8;font-family:-apple-system,BlinkMacSystemFont,"PingFang SC","Microsoft YaHei",sans-serif;color:#1f2430;}
  .wrap{max-width:420px;margin:0 auto;padding:80px 20px 20px;text-align:center;}
  .card{background:#fff;border-radius:18px;padding:30px 22px;box-shadow:0 4px 18px rgba(20,24,40,.06);}
  .icon{font-size:46px;line-height:1;}
  h1{font-size:20px;margin:14px 0 8px;color:%s;}
  p{font-size:14px;color:#7a8194;line-height:1.6;margin:6px 0;word-break:break-word;}
  .detail{margin-top:14px;background:#f7f8fc;border-radius:12px;padding:12px;font-size:14px;color:#1f2430;}
</style></head><body><div class="wrap"><div class="card">
<div class="icon">%s</div><h1>%s</h1><p>%s</p>
%s
</div></div></body></html>`, html.EscapeString(title), color, icon, html.EscapeString(title), html.EscapeString(message), detailHTML)
}

func (s *Server) confirmPage(w http.ResponseWriter, r *http.Request) {
	token := strings.TrimSpace(r.PathValue("token"))
	var row *store.Reminder
	if token != "" {
		row, _ = s.Store.GetByConfirmToken(token)
	}
	writeHTML := func(status int, page string) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.WriteHeader(status)
		_, _ = io.WriteString(w, page)
	}
	if row == nil {
		writeHTML(http.StatusNotFound, confirmPageHTML("链接无效", "没找到对应的提醒，可能链接不完整。", "", false))
		return
	}
	if row.Status != "sent" {
		writeHTML(http.StatusBadRequest, confirmPageHTML("提醒还未发送", "这条提醒尚未发出，暂时不用确认。", row.Content, false))
		return
	}
	if row.ConfirmedAt != 0 {
		when := s.Hub.FmtLocal(row.ConfirmedAt)
		writeHTML(http.StatusOK, confirmPageHTML("已经确认过啦", "确认时间："+when, row.Content, true))
		return
	}
	s.Store.MarkConfirmed(row.ID, time.Now().Unix())
	writeHTML(http.StatusOK, confirmPageHTML("已确认完成", "已记录你的确认，感谢反馈！", row.Content, true))
}

func (s *Server) healthz(w http.ResponseWriter, r *http.Request) {
	connected := s.Hub.WS != nil && s.Hub.WS.IsConnected()
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":                true,
		"bot_connected":     connected,
		"app_ready":         s.Cfg.AppReady(),
		"pending_reminders": s.Store.CountPending(),
	})
}

// ---------- management API ----------

func (s *Server) checkAPIKey(w http.ResponseWriter, r *http.Request) bool {
	if s.Cfg.APIKey == "" {
		writeErr(w, "未配置 API_KEY，管理接口已禁用", http.StatusServiceUnavailable)
		return false
	}
	if r.Header.Get("X-API-Key") != s.Cfg.APIKey {
		writeErr(w, "X-API-Key 不正确", http.StatusUnauthorized)
		return false
	}
	return true
}

func (s *Server) apiBroadcast(w http.ResponseWriter, r *http.Request) {
	if !s.checkAPIKey(w, r) {
		return
	}
	data, err := readJSONMap(r)
	if err != nil {
		writeErr(w, "请求体需为 JSON", http.StatusBadRequest)
		return
	}
	content := fieldStr(data, "content")
	if content == "" {
		writeErr(w, "缺少 content", http.StatusBadRequest)
		return
	}
	if s.Hub.App == nil {
		writeErr(w, "自建应用未初始化", http.StatusBadGateway)
		return
	}
	msgids, err := s.Hub.App.SendText(r.Context(), "@all", hub.FormatCard("📢 全员通报", content, ""))
	if err != nil {
		log.Printf("[web] HTTP 全员通报失败：%v", err)
		writeErr(w, err.Error(), http.StatusBadGateway)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "msgids": msgids})
}

func (s *Server) apiSend(w http.ResponseWriter, r *http.Request) {
	if !s.checkAPIKey(w, r) {
		return
	}
	data, err := readJSONMap(r)
	if err != nil {
		writeErr(w, "请求体需为 JSON", http.StatusBadRequest)
		return
	}
	userid := fieldStr(data, "userid")
	content := fieldStr(data, "content")
	if userid == "" || content == "" {
		writeErr(w, "需要 userid 和 content", http.StatusBadRequest)
		return
	}
	if s.Hub.App == nil {
		writeErr(w, "自建应用未初始化", http.StatusBadGateway)
		return
	}
	msgids, err := s.Hub.App.SendText(r.Context(), userid, content)
	if err != nil {
		log.Printf("[web] HTTP 单发失败：%v", err)
		writeErr(w, err.Error(), http.StatusBadGateway)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "msgids": msgids})
}

func (s *Server) apiHelp(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{"help": hub.HelpText})
}

// ---------- auth endpoints ----------

func (s *Server) members(w http.ResponseWriter, r *http.Request) {
	if _, err := s.syncedUsers(r.Context()); err != nil {
		writeErr(w, "加载成员失败："+err.Error(), http.StatusInternalServerError)
		return
	}
	rows := s.Store.ListH5Users()
	members := make([]map[string]any, 0, len(rows))
	for _, u := range rows {
		name := u.Name
		if name == "" {
			name = u.UserID
		}
		members = append(members, map[string]any{"userid": u.UserID, "name": name})
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "members": members})
}

func (s *Server) login(w http.ResponseWriter, r *http.Request) {
	data, err := readJSONMap(r)
	if err != nil {
		writeErr(w, "请求格式错误", http.StatusBadRequest)
		return
	}
	userid := fieldStr(data, "userid")
	pin := fieldStr(data, "pin")
	if userid == "" || pin == "" {
		writeErr(w, "请选择成员并输入登录码", http.StatusBadRequest)
		return
	}
	if runeLen(pin) > 32 {
		writeErr(w, "登录码不正确", http.StatusUnauthorized)
		return
	}
	nowF := float64(time.Now().UnixNano()) / 1e9
	s.failsMu.Lock()
	state := s.fails[userid]
	if state != nil && state.lockedUntil > nowF {
		remaining := state.lockedUntil - nowF
		mins := int(remaining/60) + 1
		s.failsMu.Unlock()
		writeErr(w, fmt.Sprintf("登录码错误次数过多，请 %d 分钟后再试", mins), http.StatusTooManyRequests)
		return
	}
	s.failsMu.Unlock()

	if _, err := s.syncedUsers(r.Context()); err != nil {
		writeErr(w, "加载成员失败："+err.Error(), http.StatusInternalServerError)
		return
	}
	user := s.Store.GetH5User(userid)
	if user == nil {
		writeErr(w, "成员不存在，请刷新页面重试", http.StatusUnauthorized)
		return
	}
	if !auth.VerifyPIN(pin, user.PinHash, user.PinSalt) {
		s.failsMu.Lock()
		state = s.fails[userid]
		if state == nil {
			state = &loginState{}
			s.fails[userid] = state
		}
		state.count++
		if state.count >= maxFails {
			state.count = 0
			state.lockedUntil = nowF + lockSecs
		}
		shown := state.count
		if shown == 0 {
			shown = maxFails
		}
		s.failsMu.Unlock()
		log.Printf("[web] H5 登录失败：%s（连续 %d 次）", userid, shown)
		writeErr(w, "登录码不正确", http.StatusUnauthorized)
		return
	}
	s.failsMu.Lock()
	delete(s.fails, userid)
	s.failsMu.Unlock()
	if err := s.setSessionForUser(w, r, user); err != nil {
		writeErr(w, "登录失败，请重试", http.StatusInternalServerError)
		return
	}
	s.maybeBindWX(w, r, userid)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "user": userPayload(user)})
}

func (s *Server) logout(w http.ResponseWriter, r *http.Request) {
	http.SetCookie(w, &http.Cookie{
		Name:     auth.CookieName,
		Value:    "",
		Path:     "/",
		MaxAge:   -1,
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
	})
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) sessionInfo(w http.ResponseWriter, r *http.Request) {
	user := s.requireAuth(w, r)
	if user == nil {
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "user": userPayload(user)})
}

// ---------- reminders ----------

func (s *Server) reminderPayload(r store.Reminder, nameMap map[string]string) map[string]any {
	confirmedText := ""
	if r.ConfirmedAt != 0 {
		confirmedText = s.Hub.FmtLocal(r.ConfirmedAt)
	}
	return map[string]any{
		"id":             r.ID,
		"due_at":         r.DueAt,
		"due_text":       s.Hub.FmtLocal(r.DueAt),
		"target_userid":  r.TargetUserID,
		"target_name":    r.TargetName,
		"content":        r.Content,
		"repeat":         r.Repeat,
		"repeat_label":   hub.RepeatLabels[r.Repeat],
		"creator":        r.Creator,
		"creator_name":   userNameFromMap(nameMap, r.Creator),
		"status":         r.Status,
		"confirmed":      r.ConfirmedAt != 0,
		"confirmed_text": confirmedText,
	}
}

func (s *Server) listReminders(w http.ResponseWriter, r *http.Request) {
	user := s.requireAuth(w, r)
	if user == nil {
		return
	}
	showAll := r.URL.Query().Get("all") == "1" && user.IsAdmin
	creator := user.UserID
	if showAll {
		creator = ""
	}
	rows := s.Store.ListActiveReminders(creator, 120)
	users, err := s.syncedUsers(r.Context())
	if err != nil {
		writeErr(w, "加载成员失败："+err.Error(), http.StatusInternalServerError)
		return
	}
	nameMap := nameMapOf(users)
	out := make([]map[string]any, 0, len(rows))
	for _, row := range rows {
		out = append(out, s.reminderPayload(row, nameMap))
	}
	scope := "mine"
	if showAll {
		scope = "all"
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "scope": scope, "reminders": out})
}

func (s *Server) history(w http.ResponseWriter, r *http.Request) {
	user := s.requireAuth(w, r)
	if user == nil {
		return
	}
	showAll := r.URL.Query().Get("all") == "1" && user.IsAdmin
	creator := user.UserID
	if showAll {
		creator = ""
	}
	rows := s.Store.ListRecentReminders(creator, 40)
	users, err := s.syncedUsers(r.Context())
	if err != nil {
		writeErr(w, "加载成员失败："+err.Error(), http.StatusInternalServerError)
		return
	}
	nameMap := nameMapOf(users)
	out := make([]map[string]any, 0, len(rows))
	for _, row := range rows {
		out = append(out, s.reminderPayload(row, nameMap))
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "history": out})
}

func (s *Server) validateReminderFields(user *store.H5User, data map[string]any, users []store.User) (targetUID, targetName, content string, dueTS int64, repeat string, err error) {
	content = fieldStr(data, "content")
	targetUID = fieldStr(data, "target_userid")
	if targetUID == "" {
		targetUID = user.UserID
	}
	dueRaw := fieldStr(data, "due")
	repeat = fieldStr(data, "repeat")
	if repeat == "none" {
		repeat = ""
	}
	if repeat != "" {
		if _, ok := hub.RepeatLabels[repeat]; !ok {
			return "", "", "", 0, "", &hub.UserError{Msg: "重复规则不支持"}
		}
	}
	if content == "" {
		return "", "", "", 0, "", &hub.UserError{Msg: "请填写提醒内容"}
	}
	if runeLen(content) > 500 {
		return "", "", "", 0, "", &hub.UserError{Msg: "提醒内容太长（最多 500 字）"}
	}
	if targetUID == "@all" {
		if !s.Hub.CanBroadcast(user.UserID) {
			return "", "", "", 0, "", &hub.UserError{Msg: "你没有全员通报权限", Forbidden: true}
		}
		targetName = "全员"
	} else {
		found := false
		for _, u := range users {
			if u.UserID == targetUID {
				targetName = u.Name
				if targetName == "" {
					targetName = targetUID
				}
				found = true
				break
			}
		}
		if !found {
			return "", "", "", 0, "", &hub.UserError{Msg: "提醒对象不存在，请刷新页面重试"}
		}
	}
	dueStr := strings.ReplaceAll(dueRaw, "T", " ")
	if len(dueStr) > 16 {
		dueStr = dueStr[:16]
	}
	dueDT, perr := time.ParseInLocation("2006-01-02 15:04", dueStr, s.Hub.Loc)
	if perr != nil {
		return "", "", "", 0, "", &hub.UserError{Msg: "时间格式不正确，应为 2026-12-25 09:00"}
	}
	now := s.Hub.Now()
	if repeat != "" {
		guard := 0
		for !dueDT.After(now) && guard < 1000 {
			dueDT = hub.NextDue(dueDT, repeat)
			guard++
		}
	} else if !dueDT.After(now) {
		return "", "", "", 0, "", &hub.UserError{Msg: "时间已经过去了，请选择未来的时间"}
	}
	return targetUID, targetName, content, dueDT.Unix(), repeat, nil
}

func (s *Server) createReminder(w http.ResponseWriter, r *http.Request) {
	user := s.requireAuth(w, r)
	if user == nil {
		return
	}
	data, err := readJSONMap(r)
	if err != nil {
		writeErr(w, "请求格式错误", http.StatusBadRequest)
		return
	}
	users, err := s.syncedUsers(r.Context())
	if err != nil {
		writeErr(w, "加载成员失败："+err.Error(), http.StatusInternalServerError)
		return
	}
	targetUID, targetName, content, dueTS, repeat, err := s.validateReminderFields(user, data, users)
	if err != nil {
		s.writeAppErr(w, err)
		return
	}
	rid, err := s.Store.AddReminder(store.AddReminderParams{
		Creator:      user.UserID,
		TargetUserID: targetUID,
		TargetName:   targetName,
		Content:      content,
		DueAt:        dueTS,
		Repeat:       repeat,
		ChatType:     "h5",
		ChatID:       "",
	})
	if err != nil {
		writeErr(w, "创建提醒失败："+err.Error(), http.StatusInternalServerError)
		return
	}
	s.Store.AddLog(user.UserID, "reminder_create", fmt.Sprintf("#%d → %s @ %s：%s", rid, targetName, s.Hub.FmtLocal(dueTS), truncRunes(content, 120)))
	log.Printf("[web] H5 新提醒 #%d：%s → %s @ %s (%s)", rid, user.UserID, targetName, s.Hub.FmtLocal(dueTS), nonEmpty(repeat, "once"))
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":       true,
		"id":       rid,
		"due_text": s.Hub.FmtLocal(dueTS),
		"is_all":   targetUID == "@all",
	})
}

func nonEmpty(v, def string) string {
	if v == "" {
		return def
	}
	return v
}

func (s *Server) editReminder(w http.ResponseWriter, r *http.Request) {
	user := s.requireAuth(w, r)
	if user == nil {
		return
	}
	rid, err := strconv.ParseInt(r.PathValue("rid"), 10, 64)
	if err != nil {
		writeErr(w, "请求格式错误", http.StatusBadRequest)
		return
	}
	data, err := readJSONMap(r)
	if err != nil {
		writeErr(w, "请求格式错误", http.StatusBadRequest)
		return
	}
	row := s.Store.GetReminder(rid)
	if row == nil {
		writeErr(w, "没找到这条提醒", http.StatusNotFound)
		return
	}
	if row.Creator != user.UserID && !user.IsAdmin {
		writeErr(w, "只能编辑自己创建的提醒", http.StatusForbidden)
		return
	}
	if row.Status != "pending" && row.Status != "paused" {
		writeErr(w, "只有待提醒或已暂停的提醒可以编辑", http.StatusBadRequest)
		return
	}
	users, err := s.syncedUsers(r.Context())
	if err != nil {
		writeErr(w, "加载成员失败："+err.Error(), http.StatusInternalServerError)
		return
	}
	targetUID, targetName, content, dueTS, repeat, err := s.validateReminderFields(user, data, users)
	if err != nil {
		s.writeAppErr(w, err)
		return
	}
	if row.Status == "paused" && repeat == "" {
		writeErr(w, "已暂停的提醒必须保留重复规则，请先恢复再修改", http.StatusBadRequest)
		return
	}
	if !s.Store.UpdateReminder(rid, targetUID, targetName, content, dueTS, repeat) {
		writeErr(w, "编辑失败，请刷新重试", http.StatusBadRequest)
		return
	}
	s.Store.AddLog(user.UserID, "reminder_edit", fmt.Sprintf("#%d → %s @ %s：%s", rid, targetName, s.Hub.FmtLocal(dueTS), truncRunes(content, 120)))
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "due_text": s.Hub.FmtLocal(dueTS)})
}

func (s *Server) cancelReminder(w http.ResponseWriter, r *http.Request) {
	user := s.requireAuth(w, r)
	if user == nil {
		return
	}
	rid, err := strconv.ParseInt(r.PathValue("rid"), 10, 64)
	if err != nil {
		writeErr(w, "提醒编号不正确", http.StatusBadRequest)
		return
	}
	if !s.Store.CancelReminder(rid, user.UserID, user.IsAdmin) {
		writeErr(w, "没找到可取消的提醒（只能取消自己创建的）", http.StatusNotFound)
		return
	}
	s.Store.AddLog(user.UserID, "reminder_cancel", fmt.Sprintf("#%d", rid))
	log.Printf("[web] H5 取消提醒 #%d by %s", rid, user.UserID)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) snoozeReminder(w http.ResponseWriter, r *http.Request) {
	user := s.requireAuth(w, r)
	if user == nil {
		return
	}
	rid, err := strconv.ParseInt(r.PathValue("rid"), 10, 64)
	if err != nil {
		writeErr(w, "提醒编号不正确", http.StatusBadRequest)
		return
	}
	data, err := readJSONMap(r)
	if err != nil {
		data = map[string]any{}
	}
	minutes := 10
	if v, ok := data["minutes"]; ok {
		minutes = auth.ParseIntLoose(v, 10)
	}
	newID, err := s.Hub.SnoozeReminder(rid, user.UserID, minutes, user.IsAdmin)
	if err != nil {
		writeErr(w, err.Error(), http.StatusBadRequest)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "new_id": newID})
}

func (s *Server) pauseReminder(w http.ResponseWriter, r *http.Request) {
	user := s.requireAuth(w, r)
	if user == nil {
		return
	}
	rid, err := strconv.ParseInt(r.PathValue("rid"), 10, 64)
	if err != nil {
		writeErr(w, "提醒编号不正确", http.StatusBadRequest)
		return
	}
	ok, msg := s.Hub.PauseReminder(rid, user.UserID, user.IsAdmin)
	if !ok {
		writeErr(w, msg, http.StatusBadRequest)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "message": msg})
}

func (s *Server) resumeReminder(w http.ResponseWriter, r *http.Request) {
	user := s.requireAuth(w, r)
	if user == nil {
		return
	}
	rid, err := strconv.ParseInt(r.PathValue("rid"), 10, 64)
	if err != nil {
		writeErr(w, "提醒编号不正确", http.StatusBadRequest)
		return
	}
	ok, msg := s.Hub.ResumeReminder(rid, user.UserID, user.IsAdmin)
	if !ok {
		writeErr(w, msg, http.StatusBadRequest)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "message": msg})
}

// ---------- immediate send / broadcast ----------

func (s *Server) sendNow(w http.ResponseWriter, r *http.Request) {
	user := s.requireAuth(w, r)
	if user == nil {
		return
	}
	data, err := readJSONMap(r)
	if err != nil {
		writeErr(w, "请求格式错误", http.StatusBadRequest)
		return
	}
	target := fieldStr(data, "target_userid")
	content := fieldStr(data, "content")
	if target == "" {
		writeErr(w, "请选择发送对象", http.StatusBadRequest)
		return
	}
	if content == "" {
		writeErr(w, "请填写发送内容", http.StatusBadRequest)
		return
	}
	if runeLen(content) > 1000 {
		writeErr(w, "内容太长（最多 1000 字）", http.StatusBadRequest)
		return
	}
	targetName, err := s.Hub.SendImmediate(r.Context(), user.UserID, target, content)
	if err != nil {
		var ue *hub.UserError
		if errors.As(err, &ue) {
			if ue.Forbidden {
				writeErr(w, ue.Msg, http.StatusForbidden)
			} else {
				writeErr(w, ue.Msg, http.StatusBadRequest)
			}
			return
		}
		log.Printf("[web] H5 即时发送失败：%v", err)
		writeErr(w, "发送失败："+err.Error(), http.StatusBadGateway)
		return
	}
	log.Printf("[web] H5 即时发送 by %s → %s：%s", user.UserID, targetName, truncRunes(content, 60))
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "target_name": targetName})
}

func (s *Server) broadcast(w http.ResponseWriter, r *http.Request) {
	user := s.requireAuth(w, r)
	if user == nil {
		return
	}
	data, err := readJSONMap(r)
	if err != nil {
		writeErr(w, "请求格式错误", http.StatusBadRequest)
		return
	}
	content := fieldStr(data, "content")
	if content == "" {
		writeErr(w, "请填写通报内容", http.StatusBadRequest)
		return
	}
	if runeLen(content) > 1000 {
		writeErr(w, "通报内容太长（最多 1000 字）", http.StatusBadRequest)
		return
	}
	if err := s.Hub.Broadcast(r.Context(), user.UserID, content); err != nil {
		var ue *hub.UserError
		if errors.As(err, &ue) && ue.Forbidden {
			writeErr(w, ue.Msg, http.StatusForbidden)
			return
		}
		log.Printf("[web] H5 全员通报失败：%v", err)
		writeErr(w, "发送失败："+err.Error(), http.StatusBadGateway)
		return
	}
	log.Printf("[web] H5 全员通报 by %s：%s", user.UserID, truncRunes(content, 60))
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

// ---------- todos ----------

func todoPayload(t store.Todo, nameMap map[string]string) map[string]any {
	return map[string]any{
		"id":              t.ID,
		"title":           t.Title,
		"creator":         t.Creator,
		"creator_name":    userNameFromMap(nameMap, t.Creator),
		"assignee_userid": t.AssigneeUserID,
		"assignee_name":   t.AssigneeName,
		"due_date":        t.DueDate,
		"remind_time":     t.RemindTime,
		"done":            t.Done,
		"done_by":         t.DoneBy,
		"done_by_name":    userNameFromMap(nameMap, t.DoneBy),
	}
}

func (s *Server) listTodos(w http.ResponseWriter, r *http.Request) {
	user := s.requireAuth(w, r)
	if user == nil {
		return
	}
	users, err := s.syncedUsers(r.Context())
	if err != nil {
		writeErr(w, "加载成员失败："+err.Error(), http.StatusInternalServerError)
		return
	}
	nameMap := nameMapOf(users)
	rows := s.Store.ListTodos(false)
	out := make([]map[string]any, 0, len(rows))
	for _, t := range rows {
		out = append(out, todoPayload(t, nameMap))
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "todos": out})
}

func (s *Server) createTodo(w http.ResponseWriter, r *http.Request) {
	user := s.requireAuth(w, r)
	if user == nil {
		return
	}
	data, err := readJSONMap(r)
	if err != nil {
		writeErr(w, "请求格式错误", http.StatusBadRequest)
		return
	}
	title := fieldStr(data, "title")
	if title == "" {
		writeErr(w, "请填写待办内容", http.StatusBadRequest)
		return
	}
	if runeLen(title) > 200 {
		writeErr(w, "待办内容太长（最多 200 字）", http.StatusBadRequest)
		return
	}
	assigneeUID := fieldStr(data, "assignee_userid")
	assigneeName := ""
	users, err := s.syncedUsers(r.Context())
	if err != nil {
		writeErr(w, "加载成员失败："+err.Error(), http.StatusInternalServerError)
		return
	}
	if assigneeUID != "" {
		found := false
		for _, u := range users {
			if u.UserID == assigneeUID {
				assigneeName = u.Name
				if assigneeName == "" {
					assigneeName = assigneeUID
				}
				found = true
				break
			}
		}
		if !found {
			writeErr(w, "指派的成员不存在", http.StatusBadRequest)
			return
		}
	}
	dueDate := fieldStr(data, "due_date")
	if dueDate != "" {
		if _, err := time.Parse("2006-01-02", dueDate); err != nil {
			writeErr(w, "日期格式应为 YYYY-MM-DD", http.StatusBadRequest)
			return
		}
	}
	rawRemind := ""
	if v, ok := data["remind_time"]; ok && v != nil {
		rawRemind = strings.TrimSpace(pyStr(v))
	}
	remindTime := ""
	if rawRemind != "" {
		norm, ok := hub.NormalizeHHMM(rawRemind)
		if !ok {
			writeErr(w, "提醒时间格式应为 HH:MM，例如 09:00", http.StatusBadRequest)
			return
		}
		remindTime = norm
		if dueDate == "" {
			writeErr(w, "设置提醒时间时请同时选择日期", http.StatusBadRequest)
			return
		}
	}
	tid, err := s.Store.AddTodo(store.AddTodoParams{
		Creator:        user.UserID,
		Title:          title,
		AssigneeUserID: assigneeUID,
		AssigneeName:   assigneeName,
		DueDate:        dueDate,
		RemindTime:     remindTime,
	})
	if err != nil {
		writeErr(w, "添加待办失败："+err.Error(), http.StatusInternalServerError)
		return
	}
	detail := fmt.Sprintf("#%d %s", tid, title)
	if assigneeName != "" {
		detail += " → " + assigneeName
	}
	if dueDate != "" {
		detail += " · " + strings.TrimSpace(dueDate+" "+remindTime)
	}
	s.Store.AddLog(user.UserID, "todo_add", detail)
	row := s.Store.GetTodo(tid)
	nameMap := nameMapOf(users)
	var payload any
	if row != nil {
		payload = todoPayload(*row, nameMap)
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "todo": payload})
}

func (s *Server) toggleTodo(w http.ResponseWriter, r *http.Request) {
	user := s.requireAuth(w, r)
	if user == nil {
		return
	}
	tid, err := strconv.ParseInt(r.PathValue("tid"), 10, 64)
	if err != nil {
		writeErr(w, "待办编号不正确", http.StatusBadRequest)
		return
	}
	updated, err := s.Store.ToggleTodo(tid, user.UserID)
	if err != nil {
		writeErr(w, "操作失败："+err.Error(), http.StatusInternalServerError)
		return
	}
	if updated == nil {
		writeErr(w, "没找到这条待办", http.StatusNotFound)
		return
	}
	action := "todo_undo"
	if updated.Done {
		action = "todo_done"
	}
	s.Store.AddLog(user.UserID, action, fmt.Sprintf("#%d %s", tid, updated.Title))
	users, err := s.syncedUsers(r.Context())
	if err != nil {
		writeErr(w, "加载成员失败："+err.Error(), http.StatusInternalServerError)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "todo": todoPayload(*updated, nameMapOf(users))})
}

func (s *Server) deleteTodo(w http.ResponseWriter, r *http.Request) {
	user := s.requireAuth(w, r)
	if user == nil {
		return
	}
	tid, err := strconv.ParseInt(r.PathValue("tid"), 10, 64)
	if err != nil {
		writeErr(w, "待办编号不正确", http.StatusBadRequest)
		return
	}
	row := s.Store.GetTodo(tid)
	if row == nil {
		writeErr(w, "没找到这条待办", http.StatusNotFound)
		return
	}
	ok, err := s.Store.DeleteTodo(tid, user.UserID, user.IsAdmin)
	if err != nil {
		writeErr(w, "删除失败："+err.Error(), http.StatusInternalServerError)
		return
	}
	if !ok {
		writeErr(w, "只能删除自己创建的待办（管理员可删任意）", http.StatusForbidden)
		return
	}
	s.Store.AddLog(user.UserID, "todo_delete", fmt.Sprintf("#%d %s", tid, row.Title))
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

// ---------- templates ----------

func (s *Server) listTemplates(w http.ResponseWriter, r *http.Request) {
	user := s.requireAuth(w, r)
	if user == nil {
		return
	}
	users, err := s.syncedUsers(r.Context())
	if err != nil {
		writeErr(w, "加载成员失败："+err.Error(), http.StatusInternalServerError)
		return
	}
	nameMap := nameMapOf(users)
	rows := s.Store.ListTemplates()
	out := make([]map[string]any, 0, len(rows))
	for _, t := range rows {
		createdByName := "系统"
		if t.CreatedBy != "system" {
			createdByName = userNameFromMap(nameMap, t.CreatedBy)
		}
		out = append(out, map[string]any{
			"id":              t.ID,
			"title":           t.Title,
			"content":         t.Content,
			"created_by":      t.CreatedBy,
			"created_by_name": createdByName,
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "templates": out})
}

func (s *Server) createTemplate(w http.ResponseWriter, r *http.Request) {
	user := s.requireAuth(w, r)
	if user == nil {
		return
	}
	data, err := readJSONMap(r)
	if err != nil {
		writeErr(w, "请求格式错误", http.StatusBadRequest)
		return
	}
	title := fieldStr(data, "title")
	content := fieldStr(data, "content")
	if title == "" || content == "" {
		writeErr(w, "请填写模板标题和内容", http.StatusBadRequest)
		return
	}
	if runeLen(title) > 30 {
		writeErr(w, "模板标题太长（最多 30 字）", http.StatusBadRequest)
		return
	}
	if runeLen(content) > 500 {
		writeErr(w, "模板内容太长（最多 500 字）", http.StatusBadRequest)
		return
	}
	tid, err := s.Store.AddTemplate(title, content, user.UserID)
	if err != nil {
		writeErr(w, "添加模板失败："+err.Error(), http.StatusInternalServerError)
		return
	}
	s.Store.AddLog(user.UserID, "template_add", fmt.Sprintf("#%d %s", tid, title))
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "id": tid})
}

func (s *Server) deleteTemplate(w http.ResponseWriter, r *http.Request) {
	user := s.requireAuth(w, r)
	if user == nil {
		return
	}
	tid, err := strconv.ParseInt(r.PathValue("tid"), 10, 64)
	if err != nil {
		writeErr(w, "模板编号不正确", http.StatusBadRequest)
		return
	}
	var row *store.Template
	for _, t := range s.Store.ListTemplates() {
		if t.ID == tid {
			tt := t
			row = &tt
			break
		}
	}
	if row == nil {
		writeErr(w, "模板不存在", http.StatusNotFound)
		return
	}
	ok, err := s.Store.DeleteTemplate(tid, user.UserID, user.IsAdmin)
	if err != nil {
		writeErr(w, "删除失败："+err.Error(), http.StatusInternalServerError)
		return
	}
	if !ok {
		writeErr(w, "只能删除自己创建的模板（系统模板需管理员删除）", http.StatusForbidden)
		return
	}
	s.Store.AddLog(user.UserID, "template_delete", fmt.Sprintf("#%d %s", tid, row.Title))
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

// ---------- logs ----------

func (s *Server) listLogs(w http.ResponseWriter, r *http.Request) {
	user := s.requireAuth(w, r)
	if user == nil {
		return
	}
	if !user.IsAdmin {
		writeErr(w, "需要管理员权限", http.StatusForbidden)
		return
	}
	limit := 80
	if raw := strings.TrimSpace(r.URL.Query().Get("limit")); raw != "" {
		if n, err := strconv.Atoi(raw); err == nil {
			limit = n
		}
	}
	if limit < 1 {
		limit = 1
	}
	if limit > 200 {
		limit = 200
	}
	users, err := s.syncedUsers(r.Context())
	if err != nil {
		writeErr(w, "加载成员失败："+err.Error(), http.StatusInternalServerError)
		return
	}
	nameMap := nameMapOf(users)
	rows := s.Store.ListLogs(limit)
	out := make([]map[string]any, 0, len(rows))
	for _, l := range rows {
		actorName := "系统"
		if l.Actor != "system" {
			actorName = userNameFromMap(nameMap, l.Actor)
		}
		label := l.Action
		if v, ok := ActionLabels[l.Action]; ok {
			label = v
		}
		out = append(out, map[string]any{
			"id":           l.ID,
			"time_text":    s.Hub.FmtLocal(l.TS),
			"actor":        l.Actor,
			"actor_name":   actorName,
			"action":       l.Action,
			"action_label": label,
			"detail":       l.Detail,
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "logs": out})
}
