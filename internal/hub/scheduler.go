package hub

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"log"
	"math/big"
	"strings"
	"time"

	"github.com/hongdou9022/wecom-hub/internal/anniv"
	"github.com/hongdou9022/wecom-hub/internal/store"
)

// NextDue computes the next due time for a repeat rule.
func NextDue(dueDT time.Time, repeat string) time.Time {
	switch repeat {
	case "daily":
		return dueDT.AddDate(0, 0, 1)
	case "weekly":
		return dueDT.AddDate(0, 0, 7)
	case "monthly":
		year := dueDT.Year()
		month := int(dueDT.Month()) + 1
		if month > 12 {
			month = 1
			year++
		}
		// last day of target month
		last := time.Date(year, time.Month(month)+1, 0, dueDT.Hour(), dueDT.Minute(), dueDT.Second(), dueDT.Nanosecond(), dueDT.Location()).Day()
		day := dueDT.Day()
		if day > last {
			day = last
		}
		return time.Date(year, time.Month(month), day, dueDT.Hour(), dueDT.Minute(), dueDT.Second(), dueDT.Nanosecond(), dueDT.Location())
	case "workdays":
		nxt := dueDT.AddDate(0, 0, 1)
		for nxt.Weekday() == time.Saturday || nxt.Weekday() == time.Sunday {
			nxt = nxt.AddDate(0, 0, 1)
		}
		return nxt
	}
	return dueDT.AddDate(0, 0, 1)
}

const confirmAlphabet = "23456789abcdefghjkmnpqrstuvwxyzABCDEFGHJKMNPQRSTUVWXYZ"

func randomConfirmCode(n int) string {
	var b strings.Builder
	for i := 0; i < n; i++ {
		idx, err := rand.Int(rand.Reader, big.NewInt(int64(len(confirmAlphabet))))
		if err != nil {
			b.WriteByte('2')
			continue
		}
		b.WriteByte(confirmAlphabet[idx.Int64()])
	}
	return b.String()
}

// ConfirmLink returns (and lazily assigns) the confirm short link for a delivered reminder.
func (h *Hub) ConfirmLink(row *store.Reminder) string {
	if h.Cfg.H5BaseURL == "" {
		return ""
	}
	token := row.ConfirmToken
	if token != "" && len(token) > 8 && row.Status == "pending" {
		token = ""
	}
	if token == "" {
		for i := 0; i < 30; i++ {
			candidate := randomConfirmCode(5)
			if existing, _ := h.Store.GetByConfirmToken(candidate); existing == nil {
				token = candidate
				break
			}
		}
		if token == "" {
			buf := make([]byte, 4)
			_, _ = rand.Read(buf)
			token = hex.EncodeToString(buf)
		}
		_ = h.Store.SetConfirmToken(row.ID, token)
		row.ConfirmToken = token
	}
	return h.Cfg.H5BaseURL + "/c/" + token
}

// SchedulerLoop runs all periodic processors every 5 seconds until ctx is cancelled.
func (h *Hub) SchedulerLoop(ctx context.Context) {
	log.Printf("[hub] 提醒调度器已启动")
	run := func(name string, fn func(context.Context)) {
		defer func() {
			if r := recover(); r != nil {
				log.Printf("[hub] %s panic：%v", name, r)
			}
		}()
		fn(ctx)
	}
	for {
		run("处理到期提醒失败", h.ProcessDue)
		run("处理回执催办失败", h.ProcessFollowups)
		run("处理天气早报失败", h.ProcessWeather)
		run("处理每日简报失败", h.ProcessDailyBrief)
		run("处理纪念日提醒失败", h.ProcessAnniversaries)
		run("处理待办提醒失败", h.ProcessTodos)
		TouchHeartbeat()
		select {
		case <-ctx.Done():
			log.Printf("[hub] 提醒调度器已停止")
			return
		case <-time.After(5 * time.Second):
		}
	}
}

// ProcessDue sends pending reminders whose due time has arrived.
func (h *Hub) ProcessDue(ctx context.Context) {
	nowTS := time.Now().Unix()
	nameMap := h.storedDisplayNames()
	for _, row := range h.Store.DueReminders(nowTS, 20) {
		rid := row.ID
		dueDT := time.Unix(row.DueAt, 0).In(h.Loc)
		creatorName := h.UserName(ctx, row.Creator)
		targetName := h.displayNameWithFallback(nameMap, row.TargetUserID, row.TargetName)
		dueText := dueDT.Format("01-02 15:04")
		isAll := row.TargetUserID == "@all"
		title := "⏰ 定时提醒"
		if isAll {
			title = "📢 定时通报"
		}
		meta := fmt.Sprintf("👤 来自 %s · 原定 %s", creatorName, dueText)
		content := FormatCard(title, row.Content, meta)
		if !isAll {
			if link := h.ConfirmLink(&row); link != "" {
				content = strings.Join([]string{
					title, Rule, row.Content, "", meta, Rule,
					"✅ 点开链接确认收到 / 稍后提醒", link,
				}, "\n")
			}
		}
		if _, err := h.App.SendText(ctx, row.TargetUserID, content); err != nil {
			retries := row.Retries + 1
			h.Store.MarkRetry(rid, retries, nowTS+60*int64(retries), 5)
			log.Printf("[hub] 提醒 #%d 发送失败（第 %d 次）：%v", rid, retries, err)
			continue
		}
		h.Store.MarkSent(rid, time.Now().Unix())
		h.Store.AddLog("system", "reminder_sent", fmt.Sprintf("#%d → %s：%s", rid, targetName, truncRunes(row.Content, 120)))
		log.Printf("[hub] 提醒 #%d 已发送给 %s（%s）", rid, targetName, row.TargetUserID)

		if row.Repeat != "" {
			nxt := NextDue(dueDT, row.Repeat)
			_, _ = h.Store.AddReminder(store.AddReminderParams{
				Creator:      row.Creator,
				TargetUserID: row.TargetUserID,
				TargetName:   targetName,
				Content:      row.Content,
				DueAt:        nxt.Unix(),
				Repeat:       row.Repeat,
				ChatType:     row.ChatType,
				ChatID:       row.ChatID,
			})
		}
		if h.Cfg.NotifyCreator && row.Creator != row.TargetUserID {
			notice := FormatCard("✅ 提醒已送达",
				fmt.Sprintf("收件人：%s\n事项：%s\n原定：%s", targetName, row.Content, dueText), "")
			if _, err := h.App.SendText(ctx, row.Creator, notice); err != nil {
				log.Printf("[hub] 通知创建者失败：%v", err)
			}
		}
	}
}

// ProcessFollowups sends confirmation nags and creator escalations.
func (h *Hub) ProcessFollowups(ctx context.Context) {
	nowTS := time.Now().Unix()
	nagMin := h.Cfg.ConfirmNagMin
	if nagMin < 1 {
		nagMin = 1
	}
	nagBefore := nowTS - int64(nagMin)*60
	for _, row := range h.Store.UnconfirmedForNag(nagBefore, 20) {
		rid := row.ID
		link := h.ConfirmLink(&row)
		var text string
		if link != "" {
			text = strings.Join([]string{
				"⏰ 提醒还没确认", Rule, row.Content, "", "✅ 点开链接确认收到 / 稍后提醒", link,
			}, "\n")
		} else {
			text = FormatCard("⏰ 提醒还没确认", row.Content, "发「稍后 10分钟」可再次提醒")
		}
		if _, err := h.App.SendText(ctx, row.TargetUserID, text); err != nil {
			h.Store.MarkNagged(rid, nowTS)
			log.Printf("[hub] 催办提醒 #%d 失败：%v", rid, err)
		} else {
			h.Store.MarkNagged(rid, nowTS)
			log.Printf("[hub] 提醒 #%d 已催办（%s 未确认）", rid, row.TargetName)
		}
	}

	escMin := h.Cfg.ConfirmEscalMin
	if escMin < 1 {
		escMin = 1
	}
	escBefore := nowTS - int64(escMin)*60
	nameMap := h.storedDisplayNames()
	for _, row := range h.Store.UnconfirmedForEscalate(escBefore, 20) {
		rid := row.ID
		targetName := h.displayNameWithFallback(nameMap, row.TargetUserID, row.TargetName)
		body := fmt.Sprintf("你给 %s 的提醒「%s」\n已超过 %d 分钟仍未确认", targetName, row.Content, escMin)
		notice := FormatCard("⚠️ 提醒未确认", body, "🕘 "+h.Now().Format("01-02 15:04")+" · 小云助手")
		if _, err := h.App.SendText(ctx, row.Creator, notice); err != nil {
			h.Store.MarkEscalated(rid, nowTS)
			log.Printf("[hub] 通知创建者失败 #%d：%v", rid, err)
		} else {
			h.Store.MarkEscalated(rid, nowTS)
			h.Store.AddLog("system", "reminder_escalated", fmt.Sprintf("#%d → 通知创建者 %s", rid, row.Creator))
			log.Printf("[hub] 提醒 #%d 未确认，已通知创建者 %s", rid, row.Creator)
		}
	}
}

// ProcessAnniversaries sends anniversary reminders only to each row's creator.
func (h *Hub) ProcessAnniversaries(ctx context.Context) {
	now := h.Now()
	today := anniv.DateOnly(now)
	todayS := today.Format("2006-01-02")
	hm := now.Format("15:04")
	nowTS := now.Unix()
	for _, row := range h.Store.ListAnniversaries("") {
		if !row.RemindEnabled {
			continue
		}
		payload := anniv.Payload(row, today, nil)
		if payload == nil || !payload.IsToday {
			continue
		}
		remindTime := row.RemindTime
		if remindTime == "" {
			remindTime = "09:00"
		}
		if hm < remindTime {
			continue
		}
		if row.LastNotified == todayS {
			continue
		}
		aid := row.ID
		creator := strings.TrimSpace(row.Creator)
		if creator == "" {
			log.Printf("[hub] 纪念日 #%d 没有创建者，跳过推送", aid)
			continue
		}
		h.retryMu.Lock()
		retryAt := h.annivRetry[aid]
		h.retryMu.Unlock()
		if retryAt > nowTS {
			continue
		}
		text := anniv.Message(row, today)
		if _, err := h.App.SendText(ctx, creator, text); err != nil {
			h.retryMu.Lock()
			h.annivRetry[aid] = nowTS + 600
			h.retryMu.Unlock()
			log.Printf("[hub] 纪念日 #%d 推送失败，10 分钟后重试：%v", aid, err)
			continue
		}
		h.retryMu.Lock()
		delete(h.annivRetry, aid)
		h.retryMu.Unlock()
		h.Store.MarkAnniversaryNotified(aid, todayS)
		h.Store.AddLog("system", "anniversary_sent", fmt.Sprintf("#%d %s · %s · 仅推送创建者", aid, row.Title, todayS))
		log.Printf("[hub] 纪念日 #%d「%s」已推送给 %s（%s）", aid, row.Title, creator, todayS)
	}
}

// ProcessTodos sends due todo reminders (assignee primary, creator CC; unassigned to creator).
func (h *Hub) ProcessTodos(ctx context.Context) {
	now := h.Now()
	nowTS := now.Unix()
	nameMap := h.storedDisplayNames()
	for _, row := range h.Store.ListTodos(true) {
		if row.Done {
			continue
		}
		dueDate := strings.TrimSpace(row.DueDate)
		remindTime := strings.TrimSpace(row.RemindTime)
		if dueDate == "" || remindTime == "" {
			continue
		}
		dueDT, err := time.ParseInLocation("2006-01-02 15:04", dueDate+" "+remindTime, h.Loc)
		if err != nil {
			continue
		}
		if dueDT.After(now) {
			continue
		}
		if now.Sub(dueDT) > 12*time.Hour {
			continue
		}
		key := dueDate + " " + remindTime
		if row.LastNotified == key {
			continue
		}
		tid := row.ID
		h.retryMu.Lock()
		retryAt := h.todoRetry[tid]
		h.retryMu.Unlock()
		if retryAt > nowTS {
			continue
		}
		creator := strings.TrimSpace(row.Creator)
		assigneeUID := strings.TrimSpace(row.AssigneeUserID)
		target := assigneeUID
		if target == "" {
			target = creator
		}
		if target == "" {
			log.Printf("[hub] 待办 #%d 没有创建者/指派人，跳过提醒", tid)
			continue
		}
		assigneeName := strings.TrimSpace(row.AssigneeName)
		if row.AssigneeUserID != "" {
			assigneeName = h.displayNameWithFallback(nameMap, row.AssigneeUserID, assigneeName)
		}
		lines := []string{row.Title, fmt.Sprintf("📅 %s %s", dueDate, remindTime)}
		if assigneeName != "" {
			lines = append(lines, "👤 指派给："+assigneeName)
		}
		lines = append(lines, "完成后记得在待办里勾选掉～")
		stamp := now.Format("01-02 15:04")
		text := FormatCard("📝 待办提醒", strings.Join(lines, "\n"), "🕘 "+stamp+" · 小云助手")
		sentPrimary := false
		if _, err := h.App.SendText(ctx, target, text); err != nil {
			h.retryMu.Lock()
			h.todoRetry[tid] = nowTS + 600
			h.retryMu.Unlock()
			log.Printf("[hub] 待办 #%d 提醒失败，10 分钟后重试：%v", tid, err)
			continue
		}
		sentPrimary = true
		if assigneeUID != "" && creator != "" && creator != assigneeUID {
			name := assigneeName
			if name == "" {
				name = "对方"
			}
			copyText := FormatCard("📝 待办已提醒",
				fmt.Sprintf("已提醒 %s：%s\n📅 %s %s", name, row.Title, dueDate, remindTime),
				"🕘 "+stamp+" · 小云助手")
			if _, err := h.App.SendText(ctx, creator, copyText); err != nil {
				log.Printf("[hub] 待办 #%d 已提醒 %s，但抄送创建者失败：%v", tid, target, err)
			}
		}
		if !sentPrimary {
			continue
		}
		h.retryMu.Lock()
		delete(h.todoRetry, tid)
		h.retryMu.Unlock()
		h.Store.MarkTodoNotified(tid, key)
		h.Store.AddLog("system", "todo_sent", fmt.Sprintf("#%d %s · %s", tid, row.Title, key))
		log.Printf("[hub] 待办 #%d「%s」已提醒 %s（%s）", tid, row.Title, target, key)
	}
}
