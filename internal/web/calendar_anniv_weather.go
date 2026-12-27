package web

import (
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"math"
	"net/http"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/hongdou9022/wecom-hub/internal/anniv"
	"github.com/hongdou9022/wecom-hub/internal/auth"
	"github.com/hongdou9022/wecom-hub/internal/hub"
	"github.com/hongdou9022/wecom-hub/internal/store"
	"github.com/hongdou9022/wecom-hub/internal/weather"
)

func ensureBucket(days map[string]map[string][]any, key string) map[string][]any {
	if b, ok := days[key]; ok {
		return b
	}
	b := map[string][]any{"reminders": {}, "todos": {}, "anniversaries": {}}
	days[key] = b
	return b
}

func (s *Server) calendarView(w http.ResponseWriter, r *http.Request) {
	user := s.requireAuth(w, r)
	if user == nil {
		return
	}
	month := strings.TrimSpace(r.URL.Query().Get("month"))
	if month == "" {
		month = s.Hub.Now().Format("2006-01")
	}
	var start time.Time
	var err error
	start, err = time.ParseInLocation("2006-01", month, s.Hub.Loc)
	if err != nil {
		start, err = time.ParseInLocation("2006-1", month, s.Hub.Loc)
	}
	if err != nil {
		writeErr(w, "月份格式应为 YYYY-MM", http.StatusBadRequest)
		return
	}
	start = time.Date(start.Year(), start.Month(), 1, 0, 0, 0, 0, s.Hub.Loc)
	end := start.AddDate(0, 1, 0)
	showAll := r.URL.Query().Get("all") == "1" && user.IsAdmin
	users, err := s.syncedUsers(r.Context())
	if err != nil {
		writeErr(w, "加载成员失败："+err.Error(), http.StatusInternalServerError)
		return
	}
	nameMap := nameMapOf(users)
	days := map[string]map[string][]any{}

	creator := user.UserID
	if showAll {
		creator = ""
	}
	for _, rm := range s.Store.ListActiveReminders(creator, 500) {
		dueDT := time.Unix(rm.DueAt, 0).In(s.Hub.Loc)
		repeat := rm.Repeat
		var occurrences []time.Time
		if rm.Status == "paused" {
			if !dueDT.Before(start) && dueDT.Before(end) {
				occurrences = append(occurrences, dueDT)
			}
		} else if repeat != "" {
			cur := dueDT
			guard := 0
			for cur.Before(start) && guard < 500 {
				cur = hub.NextDue(cur, repeat)
				guard++
			}
			guard = 0
			for cur.Before(end) && guard < 62 {
				occurrences = append(occurrences, cur)
				cur = hub.NextDue(cur, repeat)
				guard++
			}
		} else if !dueDT.Before(start) && dueDT.Before(end) {
			occurrences = append(occurrences, dueDT)
		}
		for _, occ := range occurrences {
			key := occ.Format("2006-01-02")
			b := ensureBucket(days, key)
			targetName := rm.TargetName
			if rm.TargetUserID == "@all" {
				targetName = "全员"
			} else if n := strings.TrimSpace(nameMap[rm.TargetUserID]); n != "" {
				targetName = n
			}
			b["reminders"] = append(b["reminders"], map[string]any{
				"id":           rm.ID,
				"time":         occ.Format("15:04"),
				"target_name":  targetName,
				"content":      rm.Content,
				"repeat":       repeat,
				"repeat_label": hub.RepeatLabels[repeat],
				"paused":       rm.Status == "paused",
				"creator":      rm.Creator,
				"creator_name": userNameFromMap(nameMap, rm.Creator),
			})
		}
	}
	for _, t := range s.Store.ListTodos(false) {
		dueDate := t.DueDate
		if strings.HasPrefix(dueDate, month) {
			b := ensureBucket(days, dueDate)
			assigneeName := t.AssigneeName
			if t.AssigneeUserID != "" {
				if n := strings.TrimSpace(nameMap[t.AssigneeUserID]); n != "" {
					assigneeName = n
				}
			}
			b["todos"] = append(b["todos"], map[string]any{
				"id":            t.ID,
				"title":         t.Title,
				"done":          t.Done,
				"assignee_name": assigneeName,
				"remind_time":   t.RemindTime,
			})
		}
	}
	// 纪念日属于个人：只显示当前登录用户自己创建的
	anniversaries := s.Store.ListAnniversaries(user.UserID)
	daysInMonth := int(end.Sub(start).Hours() / 24)
	startDay := time.Date(start.Year(), start.Month(), start.Day(), 0, 0, 0, 0, time.UTC)
	for offset := 0; offset < daysInMonth; offset++ {
		day := startDay.AddDate(0, 0, offset)
		for _, row := range anniversaries {
			occ, _ := anniv.Occurrence(row, day)
			if !occ.Equal(day) {
				continue
			}
			item := anniv.Payload(row, day, nameMap)
			if item == nil {
				continue
			}
			b := ensureBucket(days, day.Format("2006-01-02"))
			b["anniversaries"] = append(b["anniversaries"], map[string]any{
				"id":            item.ID,
				"title":         item.Title,
				"kind":          item.Kind,
				"kind_label":    item.KindLabel,
				"occasion_text": item.OccasionText,
				"calendar_type": item.CalendarType,
				"lunar_text":    item.LunarText,
			})
		}
	}
	scope := "mine"
	if showAll {
		scope = "all"
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "month": month, "scope": scope, "days": days})
}

// ---------- anniversaries ----------

func (s *Server) listAnniversaries(w http.ResponseWriter, r *http.Request) {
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
	today := anniv.DateOnly(s.Hub.Now())
	var items []*anniv.View
	for _, row := range s.Store.ListAnniversaries(user.UserID) {
		if item := anniv.Payload(row, today, nameMap); item != nil {
			items = append(items, item)
		}
	}
	sort.SliceStable(items, func(i, j int) bool {
		if items[i].DaysUntil != items[j].DaysUntil {
			return items[i].DaysUntil < items[j].DaysUntil
		}
		if items[i].NextDate != items[j].NextDate {
			return items[i].NextDate < items[j].NextDate
		}
		return items[i].ID < items[j].ID
	})
	if items == nil {
		items = []*anniv.View{}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":            true,
		"today":         today.Format("2006-01-02"),
		"anniversaries": items,
	})
}

func intStrict(v any) (int, bool) {
	switch x := v.(type) {
	case nil:
		return 0, false
	case float64:
		if math.IsNaN(x) || math.IsInf(x, 0) {
			return 0, false
		}
		return int(math.Trunc(x)), true
	case json.Number:
		if n, err := x.Int64(); err == nil {
			return int(n), true
		}
		if f, err := x.Float64(); err == nil {
			return int(math.Trunc(f)), true
		}
	case string:
		s := strings.TrimSpace(x)
		if n, err := strconv.Atoi(s); err == nil {
			return n, true
		}
		if f, err := strconv.ParseFloat(s, 64); err == nil {
			return int(math.Trunc(f)), true
		}
	case bool:
		if x {
			return 1, true
		}
		return 0, true
	}
	return 0, false
}

// parseDateField mimics Python strptime("%Y-%m-%d") + canonical format check.
func parseDateField(s string) (time.Time, string) {
	if t, err := time.Parse("2006-01-02", s); err == nil {
		return t, ""
	}
	if _, err := time.Parse("2006-1-2", s); err == nil {
		return time.Time{}, "日期无效"
	}
	return time.Time{}, "日期格式应为 YYYY-MM-DD"
}

func parseBoolish(v any) bool {
	if x, ok := v.(string); ok {
		s := strings.ToLower(strings.TrimSpace(x))
		return s != "" && s != "0" && s != "false" && s != "off" && s != "no"
	}
	return boolFromAny(v)
}

func (s *Server) lunarLeapMonthInfo(w http.ResponseWriter, r *http.Request) {
	if s.requireAuth(w, r) == nil {
		return
	}
	year, err := strconv.Atoi(strings.TrimSpace(r.URL.Query().Get("year")))
	if err != nil || year < 1900 || year > 2099 {
		writeErr(w, "年份需在 1900–2099 之间", http.StatusBadRequest)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "year": year, "leap_month": anniv.LunarLeapMonth(year)})
}

func (s *Server) createAnniversary(w http.ResponseWriter, r *http.Request) {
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
	dateStr := fieldStr(data, "date")
	kind := fieldStrOr(data, "kind", "anniversary")
	note := fieldStr(data, "note")
	calType := strings.ToLower(fieldStrOr(data, "calendar_type", "solar"))
	if calType != "solar" && calType != "lunar" {
		calType = "solar"
	}
	remindTime, ok := hub.NormalizeHHMM(fieldStrOr(data, "remind_time", "09:00"))
	if !ok {
		writeErr(w, "推送时间格式应为 HH:MM，例如 09:00", http.StatusBadRequest)
		return
	}
	remindEnabled := true
	if v, exists := data["remind_enabled"]; exists {
		remindEnabled = parseBoolish(v)
	}
	if title == "" {
		writeErr(w, "请填写纪念日名称", http.StatusBadRequest)
		return
	}
	if runeLen(title) > 50 {
		writeErr(w, "名称太长（最多 50 字）", http.StatusBadRequest)
		return
	}
	if _, ok := anniv.KindLabels[kind]; !ok {
		kind = "anniversary"
	}
	if runeLen(note) > 100 {
		writeErr(w, "备注太长（最多 100 字）", http.StatusBadRequest)
		return
	}
	lunarYear, lunarMonth, lunarDay := 0, 0, 0
	isLeap := false
	if calType == "lunar" {
		var ly, lm, ld int
		if dateStr != "" {
			parsed, errMsg := parseDateField(dateStr)
			if errMsg != "" {
				writeErr(w, errMsg, http.StatusBadRequest)
				return
			}
			ly, lm, ld = parsed.Year(), int(parsed.Month()), parsed.Day()
		} else {
			rawLY, ok1 := data["lunar_year"]
			rawLM, ok2 := data["lunar_month"]
			rawLD, ok3 := data["lunar_day"]
			if !ok1 || !ok2 || !ok3 || rawLY == nil || rawLM == nil || rawLD == nil || rawLY == "" || rawLM == "" || rawLD == "" {
				writeErr(w, "请填写日期", http.StatusBadRequest)
				return
			}
			var a, b, c bool
			ly, a = intStrict(rawLY)
			lm, b = intStrict(rawLM)
			ld, c = intStrict(rawLD)
			if !a || !b || !c {
				writeErr(w, "日期格式不正确", http.StatusBadRequest)
				return
			}
		}
		if ly < 1900 || ly > 2099 {
			writeErr(w, "农历年份需在 1900–2099 之间", http.StatusBadRequest)
			return
		}
		if lm < 1 || lm > 12 || ld < 1 || ld > 30 {
			writeErr(w, "农历月份需为 1–12，日期需为 1–30", http.StatusBadRequest)
			return
		}
		// The leap month of a lunar year is computed by the server; the client
		// only tells us whether the user picked the computed leap-month entry.
		leapMonth := anniv.LunarLeapMonth(ly)
		leap := parseBoolish(data["is_leap"])
		if leap && leapMonth != lm {
			writeErr(w, fmt.Sprintf("农历 %d 年没有闰%d月", ly, lm), http.StatusBadRequest)
			return
		}
		conv, ok := anniv.LunarToSolarStrict(ly, lm, ld, leap)
		if !ok {
			monthLabel := fmt.Sprintf("%d月", lm)
			if leap {
				monthLabel = fmt.Sprintf("闰%d月", lm)
			}
			writeErr(w, fmt.Sprintf("农历 %d 年%s没有%d日，请检查日期", ly, monthLabel, ld), http.StatusBadRequest)
			return
		}
		dateStr = conv.Format("2006-01-02")
		lunarYear, lunarMonth, lunarDay, isLeap = ly, lm, ld, leap
	} else {
		if dateStr == "" {
			writeErr(w, "请填写日期", http.StatusBadRequest)
			return
		}
		_, errMsg := parseDateField(dateStr)
		if errMsg != "" {
			writeErr(w, errMsg, http.StatusBadRequest)
			return
		}
	}
	aid, err := s.Store.AddAnniversary(store.AddAnniversaryParams{
		Creator:       user.UserID,
		Title:         title,
		Date:          dateStr,
		Kind:          kind,
		Note:          note,
		CalendarType:  calType,
		LunarYear:     lunarYear,
		LunarMonth:    lunarMonth,
		LunarDay:      lunarDay,
		IsLeap:        isLeap,
		RemindTime:    remindTime,
		RemindEnabled: remindEnabled,
	})
	if err != nil {
		writeErr(w, "添加纪念日失败："+err.Error(), http.StatusInternalServerError)
		return
	}
	typeLabel := "公历"
	dateLabel := dateStr
	if calType == "lunar" {
		typeLabel = "农历"
		dateLabel = "农历" + anniv.LunarMDText(lunarMonth, lunarDay, isLeap)
	}
	pushLabel := "不推送"
	if remindEnabled {
		pushLabel = remindTime
	}
	s.Store.AddLog(user.UserID, "anniversary_add", fmt.Sprintf("#%d %s · %s · %s · 当天 %s", aid, title, dateLabel, typeLabel, pushLabel))
	row := s.Store.GetAnniversary(aid)
	users, err := s.syncedUsers(r.Context())
	if err != nil {
		writeErr(w, "加载成员失败："+err.Error(), http.StatusInternalServerError)
		return
	}
	nameMap := nameMapOf(users)
	now := s.Hub.Now()
	today := anniv.DateOnly(now)
	var payload *anniv.View
	if row != nil {
		payload = anniv.Payload(*row, today, nameMap)
	}
	// 新建时若今天就是纪念日且已过今天的推送时间，今天不再补推，避免刚添加就打扰自己
	if row != nil && payload != nil && payload.IsToday && remindEnabled && now.Format("15:04") >= remindTime {
		s.Store.MarkAnniversaryNotified(aid, today.Format("2006-01-02"))
		row = s.Store.GetAnniversary(aid)
		payload = nil
		if row != nil {
			payload = anniv.Payload(*row, today, nameMap)
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "anniversary": payload})
}

func (s *Server) deleteAnniversary(w http.ResponseWriter, r *http.Request) {
	user := s.requireAuth(w, r)
	if user == nil {
		return
	}
	aid, err := strconv.ParseInt(r.PathValue("aid"), 10, 64)
	if err != nil {
		writeErr(w, "纪念日编号不正确", http.StatusBadRequest)
		return
	}
	row := s.Store.GetAnniversary(aid)
	if row == nil {
		writeErr(w, "纪念日不存在", http.StatusNotFound)
		return
	}
	ok, err := s.Store.DeleteAnniversary(aid, user.UserID, user.IsAdmin)
	if err != nil {
		writeErr(w, "删除失败："+err.Error(), http.StatusInternalServerError)
		return
	}
	if !ok {
		writeErr(w, "只能删除自己创建的纪念日（管理员可删任意）", http.StatusForbidden)
		return
	}
	s.Store.AddLog(user.UserID, "anniversary_delete", fmt.Sprintf("#%d %s · %s", aid, row.Title, row.Date))
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

// ---------- weather ----------

func (s *Server) getWeather(w http.ResponseWriter, r *http.Request) {
	user := s.requireAuth(w, r)
	if user == nil {
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "weather": s.Hub.GetWeatherSettings()})
}

func enabledTruthy(v any) bool {
	switch x := v.(type) {
	case bool:
		return x
	case float64:
		return x == 1
	case int:
		return x == 1
	case string:
		return x == "1" || x == "true" || x == "yes" || x == "on"
	}
	return false
}

func (s *Server) adminWeather(w http.ResponseWriter, r *http.Request) {
	user := s.requireAuth(w, r)
	if user == nil {
		return
	}
	if !user.IsAdmin {
		writeErr(w, "需要管理员权限", http.StatusForbidden)
		return
	}
	data, err := readJSONMap(r)
	if err != nil {
		writeErr(w, "请求格式错误", http.StatusBadRequest)
		return
	}
	enabled := false
	if v, ok := data["enabled"]; ok {
		enabled = enabledTruthy(v)
	}
	var times []string
	timesSet := false
	if arr, ok := data["times"].([]any); ok {
		timesSet = true
		for _, it := range arr {
			times = append(times, pyStr(it))
		}
	}
	var cities []any
	citiesSet := false
	if arr, ok := data["cities"].([]any); ok {
		citiesSet = true
		cities = append(cities, arr...)
	}
	timeStr := fieldStr(data, "time")
	city := fieldStr(data, "city")
	settings, err := s.Hub.UpdateWeatherSettings(r.Context(), enabled, times, timesSet, cities, citiesSet, timeStr, city)
	if err != nil {
		var we *weather.WeatherError
		if errors.As(err, &we) {
			writeErr(w, we.Msg, http.StatusBadRequest)
			return
		}
		writeErr(w, err.Error(), http.StatusBadRequest)
		return
	}
	var cityNames, timeTexts []string
	if cs, ok := settings["cities"].([]hub.City); ok {
		for _, c := range cs {
			cityNames = append(cityNames, c.Name)
		}
	}
	if ts, ok := settings["times"].([]string); ok {
		timeTexts = ts
	}
	state := "关闭"
	if enabled {
		state = "开启"
	}
	s.Store.AddLog(user.UserID, "weather_update", fmt.Sprintf("%s · %s · %s", state, strings.Join(timeTexts, "、"), strings.Join(cityNames, "、")))
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "weather": settings})
}

func (s *Server) adminWeatherSend(w http.ResponseWriter, r *http.Request) {
	user := s.requireAuth(w, r)
	if user == nil {
		return
	}
	if !user.IsAdmin {
		writeErr(w, "需要管理员权限", http.StatusForbidden)
		return
	}
	text, err := s.Hub.SendWeatherNow(r.Context(), user.UserID)
	if err != nil {
		var we *weather.WeatherError
		if errors.As(err, &we) {
			writeErr(w, we.Msg, http.StatusBadRequest)
			return
		}
		log.Printf("[web] 立即发送天气失败：%v", err)
		writeErr(w, "发送失败："+err.Error(), http.StatusBadRequest)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "text": text})
}

// ---------- PIN management ----------

var pinDigitsRe = regexp.MustCompile(`^[0-9]{4,8}$`)

func (s *Server) changeOwnPin(w http.ResponseWriter, r *http.Request) {
	user := s.requireAuth(w, r)
	if user == nil {
		return
	}
	data, err := readJSONMap(r)
	if err != nil {
		writeErr(w, "请求格式错误", http.StatusBadRequest)
		return
	}
	oldPin := fieldStr(data, "old_pin")
	newPin := fieldStr(data, "new_pin")
	if oldPin == "" || newPin == "" {
		writeErr(w, "请填写原登录码和新登录码", http.StatusBadRequest)
		return
	}
	if !pinDigitsRe.MatchString(newPin) {
		writeErr(w, "新登录码需为 4–8 位数字", http.StatusBadRequest)
		return
	}
	if oldPin == newPin {
		writeErr(w, "新登录码不能和原登录码相同", http.StatusBadRequest)
		return
	}
	fresh := s.Store.GetH5User(user.UserID)
	if fresh == nil || !auth.VerifyPIN(oldPin, fresh.PinHash, fresh.PinSalt) {
		writeErr(w, "原登录码不正确", http.StatusUnauthorized)
		return
	}
	hash, salt := auth.HashPIN(newPin, "")
	s.Store.SetH5PIN(user.UserID, hash, salt)
	s.failsMu.Lock()
	delete(s.fails, user.UserID)
	s.failsMu.Unlock()
	s.Store.AddLog(user.UserID, "pin_change", "修改了自己的登录码")
	log.Printf("[web] 成员 %s 修改了自己的 H5 登录码", user.UserID)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) adminUsers(w http.ResponseWriter, r *http.Request) {
	user := s.requireAuth(w, r)
	if user == nil {
		return
	}
	if !user.IsAdmin {
		writeErr(w, "需要管理员权限", http.StatusForbidden)
		return
	}
	if _, err := s.syncedUsers(r.Context()); err != nil {
		writeErr(w, "加载成员失败："+err.Error(), http.StatusInternalServerError)
		return
	}
	rows := s.Store.ListH5Users()
	wxBound := s.Store.ListWXBoundUsers()
	out := make([]map[string]any, 0, len(rows))
	for _, u := range rows {
		boundAt, _ := s.Store.GetWXBinding(u.UserID)
		originalName := strings.TrimSpace(u.Name)
		if originalName == "" {
			originalName = u.UserID
		}
		out = append(out, map[string]any{
			"userid":        u.UserID,
			"name":          u.DisplayName(),
			"original_name": originalName,
			"remark_name":   u.RemarkName,
			"has_pin":       u.PinHash != "",
			"is_admin":      u.IsAdmin,
			"wx_bound":      wxBound[u.UserID],
			"wx_bound_at":   boundAt,
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "users": out})
}

func (s *Server) adminSetRemark(w http.ResponseWriter, r *http.Request) {
	user := s.requireAuth(w, r)
	if user == nil {
		return
	}
	if !user.IsAdmin {
		writeErr(w, "需要管理员权限", http.StatusForbidden)
		return
	}
	targetUID := strings.TrimSpace(r.PathValue("userid"))
	data, err := readJSONMap(r)
	if err != nil {
		writeErr(w, "请求格式错误", http.StatusBadRequest)
		return
	}
	remark := fieldStr(data, "remark")
	if runeLen(remark) > 20 {
		writeErr(w, "备注名最多 20 个字", http.StatusBadRequest)
		return
	}
	for _, ch := range remark {
		if unicode.IsControl(ch) {
			writeErr(w, "备注名不能包含换行或控制字符", http.StatusBadRequest)
			return
		}
	}
	if _, err := s.syncedUsers(r.Context()); err != nil {
		writeErr(w, "加载成员失败："+err.Error(), http.StatusInternalServerError)
		return
	}
	target := s.Store.GetH5User(targetUID)
	if target == nil {
		writeErr(w, "成员不存在", http.StatusNotFound)
		return
	}
	originalName := strings.TrimSpace(target.Name)
	if originalName == "" {
		originalName = targetUID
	}
	if !s.Store.SetH5Remark(targetUID, remark) {
		writeErr(w, "保存备注名失败，请重试", http.StatusInternalServerError)
		return
	}
	updated := s.Store.GetH5User(targetUID)
	if updated == nil {
		writeErr(w, "成员不存在", http.StatusNotFound)
		return
	}
	detail := fmt.Sprintf("清空了 %s 的备注名", originalName)
	if remark != "" {
		detail = fmt.Sprintf("将 %s 的备注名设为「%s」", originalName, remark)
	}
	s.Store.AddLog(user.UserID, "remark_set", detail)
	log.Printf("[web] 管理员 %s 修改了 %s 的备注名", user.UserID, targetUID)
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":            true,
		"userid":        targetUID,
		"name":          updated.DisplayName(),
		"original_name": originalName,
		"remark_name":   updated.RemarkName,
	})
}

func (s *Server) adminResetPin(w http.ResponseWriter, r *http.Request) {
	user := s.requireAuth(w, r)
	if user == nil {
		return
	}
	if !user.IsAdmin {
		writeErr(w, "需要管理员权限", http.StatusForbidden)
		return
	}
	targetUID := r.PathValue("userid")
	data, err := readJSONMap(r)
	if err != nil {
		data = map[string]any{}
	}
	if _, err := s.syncedUsers(r.Context()); err != nil {
		writeErr(w, "加载成员失败："+err.Error(), http.StatusInternalServerError)
		return
	}
	target := s.Store.GetH5User(targetUID)
	if target == nil {
		writeErr(w, "成员不存在", http.StatusNotFound)
		return
	}
	pin := fieldStr(data, "pin")
	if pin != "" {
		if !pinDigitsRe.MatchString(pin) {
			writeErr(w, "登录码需为 4–8 位数字", http.StatusBadRequest)
			return
		}
	} else {
		pin = auth.GenPIN(6)
	}
	hash, salt := auth.HashPIN(pin, "")
	s.Store.SetH5PIN(targetUID, hash, salt)
	s.failsMu.Lock()
	delete(s.fails, targetUID)
	s.failsMu.Unlock()
	targetName := target.DisplayName()
	s.Store.AddLog(user.UserID, "pin_reset", fmt.Sprintf("重置了 %s 的登录码", targetName))
	log.Printf("[web] 管理员 %s 重置了 %s 的 H5 登录码", user.UserID, targetUID)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "userid": targetUID, "name": targetName, "pin": pin})
}
