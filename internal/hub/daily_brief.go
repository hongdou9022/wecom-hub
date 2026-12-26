package hub

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"strings"
	"time"

	"github.com/hongdou9022/wecom-hub/internal/anniv"
	"github.com/hongdou9022/wecom-hub/internal/store"
	"github.com/hongdou9022/wecom-hub/internal/weather"
)

const (
	// DailyBriefDefaultTime is the default delivery time for the personal daily brief.
	DailyBriefDefaultTime = "07:30"
	dailyBriefKeyPrefix   = "daily_brief:"
)

// DailyBriefSetting is the per-user daily brief preference.
type DailyBriefSetting struct {
	Enabled              bool   `json:"enabled"`
	Time                 string `json:"time"`
	IncludeReminders     bool   `json:"include_reminders"`
	IncludeTodos         bool   `json:"include_todos"`
	IncludeAnniversaries bool   `json:"include_anniversaries"`
	NextAt               int64  `json:"next_at"`
}

// DefaultDailyBriefSetting returns the safe default: disabled, 07:30, all sections on.
func DefaultDailyBriefSetting() DailyBriefSetting {
	return DailyBriefSetting{
		Enabled:              false,
		Time:                 DailyBriefDefaultTime,
		IncludeReminders:     true,
		IncludeTodos:         true,
		IncludeAnniversaries: true,
	}
}

func dailyBriefKey(userid string) string {
	return dailyBriefKeyPrefix + strings.TrimSpace(userid)
}

// GetDailyBriefSetting reads a member's daily brief setting, filling defaults.
func (h *Hub) GetDailyBriefSetting(userid string) DailyBriefSetting {
	s := DefaultDailyBriefSetting()
	if strings.TrimSpace(userid) == "" {
		return s
	}
	if raw, ok := h.Store.GetSetting(dailyBriefKey(userid)); ok && strings.TrimSpace(raw) != "" {
		_ = json.Unmarshal([]byte(raw), &s)
	}
	s.Time = strings.TrimSpace(s.Time)
	if s.Time == "" {
		s.Time = DailyBriefDefaultTime
	}
	if !s.Enabled {
		s.NextAt = 0
	}
	return s
}

func (h *Hub) saveDailyBriefSettingRaw(userid string, s DailyBriefSetting) error {
	raw, err := json.Marshal(s)
	if err != nil {
		return err
	}
	return h.Store.SetSetting(dailyBriefKey(userid), string(raw))
}

func (h *Hub) nextDailyBriefTime(hhmm string) time.Time {
	now := h.Now()
	target, err := weather.NextDailyAt(now, hhmm)
	if err != nil {
		// Stored settings are validated on save; fall back to tomorrow's default.
		target, _ = weather.NextDailyAt(now, DailyBriefDefaultTime)
	}
	return target
}

// SaveDailyBriefSetting validates and persists a member's daily brief preference.
func (h *Hub) SaveDailyBriefSetting(userid string, in DailyBriefSetting) (DailyBriefSetting, error) {
	userid = strings.TrimSpace(userid)
	if userid == "" {
		return DailyBriefSetting{}, &UserError{Msg: "成员不能为空"}
	}
	hhmm := strings.TrimSpace(in.Time)
	if hhmm == "" {
		hhmm = DailyBriefDefaultTime
	}
	next, err := weather.NextDailyAt(h.Now(), hhmm)
	if err != nil {
		return DailyBriefSetting{}, &UserError{Msg: err.Error()}
	}
	out := DailyBriefSetting{
		Enabled:              in.Enabled,
		Time:                 hhmm,
		IncludeReminders:     in.IncludeReminders,
		IncludeTodos:         in.IncludeTodos,
		IncludeAnniversaries: in.IncludeAnniversaries,
	}
	if out.Enabled {
		out.NextAt = next.Unix()
	}
	if err := h.saveDailyBriefSettingRaw(userid, out); err != nil {
		return DailyBriefSetting{}, err
	}
	return out, nil
}

func (h *Hub) weekdayCN(t time.Time) string {
	return [...]string{"周日", "周一", "周二", "周三", "周四", "周五", "周六"}[int(t.Weekday())]
}

// reminderOccurrenceOnDay reports whether a reminder occurs on [dayStart, dayEnd).
func (h *Hub) reminderOccurrenceOnDay(r store.Reminder, dayStart, dayEnd time.Time) (time.Time, bool) {
	due := time.Unix(r.DueAt, 0).In(h.Loc)
	if r.Repeat == "" {
		if !due.Before(dayStart) && due.Before(dayEnd) {
			return due, true
		}
		return time.Time{}, false
	}
	cur := due
	guard := 0
	for cur.Before(dayStart) && guard < 5000 {
		cur = NextDue(cur, r.Repeat)
		guard++
	}
	if cur.Before(dayStart) || !cur.Before(dayEnd) {
		return time.Time{}, false
	}
	return cur, true
}

// personalTodoForBrief keeps uncompleted todos assigned to the member, or unassigned todos they created,
// and only those due today or overdue.
func personalTodoForBrief(t store.Todo, userid, today string) (string, bool) {
	if t.Done {
		return "", false
	}
	if !(t.AssigneeUserID == userid || (t.AssigneeUserID == "" && t.Creator == userid)) {
		return "", false
	}
	due := strings.TrimSpace(t.DueDate)
	if due == "" || due > today {
		return "", false
	}
	label := "今天"
	if due < today {
		if len(due) >= 10 {
			label = due[5:10] + " 已逾期"
		} else {
			label = due + " 已逾期"
		}
	}
	return fmt.Sprintf("• #%d %s（%s）", t.ID, t.Title, label), true
}

// BuildDailyBrief renders today's personal brief. ok=false means there is no content to send.
func (h *Hub) BuildDailyBrief(userid string) (string, bool) {
	userid = strings.TrimSpace(userid)
	if userid == "" {
		return "", false
	}
	setting := h.GetDailyBriefSetting(userid)
	now := h.Now()
	dayStart := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, h.Loc)
	dayEnd := dayStart.AddDate(0, 0, 1)
	today := dayStart.Format("2006-01-02")

	sections := make([]string, 0, 3)

	if setting.IncludeReminders {
		lines := make([]string, 0)
		for _, r := range h.Store.ListActiveReminders("", 1000) {
			if r.TargetUserID != userid || r.Status != "pending" {
				continue
			}
			occ, ok := h.reminderOccurrenceOnDay(r, dayStart, dayEnd)
			if !ok {
				continue
			}
			lines = append(lines, fmt.Sprintf("• %s %s", occ.Format("15:04"), r.Content))
		}
		if len(lines) > 0 {
			sections = append(sections, "⏰ 今日提醒\n"+strings.Join(lines, "\n"))
		}
	}

	if setting.IncludeTodos {
		lines := make([]string, 0)
		for _, t := range h.Store.ListTodos(true) {
			if line, ok := personalTodoForBrief(t, userid, today); ok {
				lines = append(lines, line)
			}
		}
		if len(lines) > 0 {
			sections = append(sections, "📝 待办（今日/逾期）\n"+strings.Join(lines, "\n"))
		}
	}

	if setting.IncludeAnniversaries {
		lines := make([]string, 0)
		todayDate := anniv.DateOnly(now)
		for _, row := range h.Store.ListAnniversaries(userid) {
			p := anniv.Payload(row, todayDate, nil)
			if p == nil || !p.IsToday {
				continue
			}
			line := "• " + row.Title
			if p.OccasionText != "" {
				line += " · " + p.OccasionText
			}
			if row.Note != "" {
				line += "（" + row.Note + "）"
			}
			lines = append(lines, line)
		}
		if len(lines) > 0 {
			sections = append(sections, "🎂 纪念日\n"+strings.Join(lines, "\n"))
		}
	}

	if len(sections) == 0 {
		return "", false
	}
	title := fmt.Sprintf("☀️ 每日简报 · %d月%d日 %s", int(now.Month()), now.Day(), h.weekdayCN(now))
	return FormatCard(title, strings.Join(sections, "\n\n"), "—— 小云助手"), true
}

// FormatTodayBrief is used by the WeChat official-account "今日" command and menu click.
func (h *Hub) FormatTodayBrief(userid string) string {
	text, ok := h.BuildDailyBrief(userid)
	if !ok {
		return "今天没有提醒、待办或纪念日，今日简报不会推送。"
	}
	return text
}

// ProcessDailyBrief sends due personal daily briefs through the WeCom self-built app.
// It never sends when the member disabled the brief or when today's content is empty.
func (h *Hub) ProcessDailyBrief(ctx context.Context) {
	now := h.Now()
	nowTS := now.Unix()
	for _, u := range h.Store.ListH5Users() {
		uid := strings.TrimSpace(u.UserID)
		if uid == "" {
			continue
		}
		s := h.GetDailyBriefSetting(uid)
		if !s.Enabled {
			continue
		}
		if s.Time == "" {
			s.Time = DailyBriefDefaultTime
		}
		if s.NextAt <= 0 {
			s.NextAt = h.nextDailyBriefTime(s.Time).Unix()
			_ = h.saveDailyBriefSettingRaw(uid, s)
			continue
		}
		if s.NextAt > nowTS {
			continue
		}
		text, hasContent := h.BuildDailyBrief(uid)
		if !hasContent {
			s.NextAt = h.nextDailyBriefTime(s.Time).Unix()
			_ = h.saveDailyBriefSettingRaw(uid, s)
			log.Printf("[hub] 每日简报 %s 今日内容为空，跳过推送", uid)
			continue
		}
		if h.App == nil {
			s.NextAt = nowTS + 600
			_ = h.saveDailyBriefSettingRaw(uid, s)
			log.Printf("[hub] 每日简报 %s 未发送：自建应用未初始化", uid)
			continue
		}
		if _, err := h.App.SendText(ctx, uid, text); err != nil {
			s.NextAt = nowTS + 600
			_ = h.saveDailyBriefSettingRaw(uid, s)
			log.Printf("[hub] 每日简报 %s 发送失败：%v", uid, err)
			continue
		}
		s.NextAt = h.nextDailyBriefTime(s.Time).Unix()
		_ = h.saveDailyBriefSettingRaw(uid, s)
		h.Store.AddLog("system", "brief_sent", fmt.Sprintf("%s · %s", uid, now.Format("2006-01-02")))
		log.Printf("[hub] 每日简报已发送给 %s", uid)
	}
}
