package web

import (
	"fmt"
	"net/http"
	"strings"

	"github.com/hongdou9022/wecom-hub/internal/hub"
)

func briefJSON(s hub.DailyBriefSetting) map[string]any {
	return map[string]any{
		"ok":                    true,
		"enabled":               s.Enabled,
		"time":                  s.Time,
		"include_reminders":     s.IncludeReminders,
		"include_todos":         s.IncludeTodos,
		"include_anniversaries": s.IncludeAnniversaries,
		"next_at":               s.NextAt,
	}
}

func (s *Server) getBriefSetting(w http.ResponseWriter, r *http.Request) {
	user := s.requireAuth(w, r)
	if user == nil {
		return
	}
	setting := s.Hub.GetDailyBriefSetting(user.UserID)
	writeJSON(w, http.StatusOK, briefJSON(setting))
}

func (s *Server) saveBriefSetting(w http.ResponseWriter, r *http.Request) {
	user := s.requireAuth(w, r)
	if user == nil {
		return
	}
	data, err := readJSONMap(r)
	if err != nil {
		writeErr(w, "请求格式错误", http.StatusBadRequest)
		return
	}
	enabled := parseBoolish(data["enabled"])
	hhmm := fieldStr(data, "time")
	if hhmm == "" {
		hhmm = hub.DailyBriefDefaultTime
	}
	in := hub.DailyBriefSetting{
		Enabled:              enabled,
		Time:                 hhmm,
		IncludeReminders:     parseBoolish(data["include_reminders"]),
		IncludeTodos:         parseBoolish(data["include_todos"]),
		IncludeAnniversaries: parseBoolish(data["include_anniversaries"]),
	}
	if enabled && !in.IncludeReminders && !in.IncludeTodos && !in.IncludeAnniversaries {
		writeErr(w, "开启每日简报时至少选择一项内容", http.StatusBadRequest)
		return
	}
	saved, err := s.Hub.SaveDailyBriefSetting(user.UserID, in)
	if err != nil {
		status := http.StatusInternalServerError
		if _, ok := err.(*hub.UserError); ok {
			status = http.StatusBadRequest
		}
		writeErr(w, err.Error(), status)
		return
	}
	detail := "关闭每日简报"
	if saved.Enabled {
		parts := make([]string, 0, 3)
		if saved.IncludeReminders {
			parts = append(parts, "提醒")
		}
		if saved.IncludeTodos {
			parts = append(parts, "待办")
		}
		if saved.IncludeAnniversaries {
			parts = append(parts, "纪念日")
		}
		detail = fmt.Sprintf("开启每日简报 %s（%s）", saved.Time, strings.Join(parts, "/"))
	}
	s.Store.AddLog(user.UserID, "brief_update", detail)
	writeJSON(w, http.StatusOK, briefJSON(saved))
}

func (s *Server) getMyWXBinding(w http.ResponseWriter, r *http.Request) {
	user := s.requireAuth(w, r)
	if user == nil {
		return
	}
	boundAt, bound := s.Store.GetWXBinding(user.UserID)
	boundText := ""
	if bound && boundAt > 0 {
		boundText = s.Hub.FmtLocal(boundAt)
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":            true,
		"bound":         bound,
		"bound_at":      boundAt,
		"bound_at_text": boundText,
		"member_name":   user.DisplayName(),
	})
}
