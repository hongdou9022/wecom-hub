package hub

import (
	"context"
	"errors"
	"fmt"
	"log"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/go-sphere/wecom-aibot-go-sdk/aibot"

	"github.com/hongdou9022/wecom-hub/internal/auth"
	"github.com/hongdou9022/wecom-hub/internal/parser"
	"github.com/hongdou9022/wecom-hub/internal/store"
	"github.com/hongdou9022/wecom-hub/internal/weather"
)

var (
	reCancel      = regexp.MustCompile(`^(?:取消提醒|取消|删除提醒)\s*#?(\d+)\s*$`)
	rePause       = regexp.MustCompile(`^(?:暂停提醒|暂停)\s*#?(\d+)\s*$`)
	reResume      = regexp.MustCompile(`^(?:恢复提醒|恢复|继续提醒)\s*#?(\d+)\s*$`)
	reSnooze      = regexp.MustCompile(`^稍后(?:再)?\s*(?:(\d+)\s*(分钟|分|小时|钟头))?\s*$`)
	reAddTodo     = regexp.MustCompile(`^(?:加待办|记待办|待办)\s+(.+)$`)
	reDoneTodo    = regexp.MustCompile(`^(?:完成|搞定|做完了?)\s*#?(\d+)\s*$`)
	reDeleteTodo  = regexp.MustCompile(`^(?:删除待办)\s*#?(\d+)\s*$`)
	reSendCmd     = regexp.MustCompile(`(?s)^(?:发消息给|发消息|发给|发|告诉)\s*(.+)$`)
	reNoticeCmd   = regexp.MustCompile(`(?s)^(?:通知|广播|通报|公告|全员)\s*(.+)$`)
	reReminderCmd = regexp.MustCompile(`(?s)^(?:提醒我?|定时)\s*(.+)$`)
)

func splitFirstWord(s string) (string, string) {
	s = strings.TrimSpace(s)
	if s == "" {
		return "", ""
	}
	runes := []rune(s)
	for i, r := range runes {
		if unicode.IsSpace(r) {
			j := i
			for j < len(runes) && unicode.IsSpace(runes[j]) {
				j++
			}
			return string(runes[:i]), strings.TrimSpace(string(runes[j:]))
		}
	}
	return s, ""
}

func preview60(s string) string {
	if runeLen(s) <= 60 {
		return s
	}
	return truncRunes(s, 60) + "…"
}

// ---------- bot callbacks ----------

// Reply sends a text reply to a bot frame.
func (h *Hub) Reply(ctx context.Context, frame *aibot.WsFrame, content string) {
	text := strings.TrimSpace(content)
	if text == "" {
		text = "（空）"
	}
	text = truncRunes(text, 3800)
	if h.WS == nil {
		return
	}
	_, err := h.WS.ReplyStream(frame, aibot.GenerateReqId("stream"), text, true, nil, nil)
	if err != nil {
		log.Printf("[hub] 回复消息失败：%v", err)
	}
}

// OnAuthenticated preheats tokens/contacts and syncs H5 accounts.
func (h *Hub) OnAuthenticated(ctx context.Context) {
	log.Printf("[hub] 智能机器人长连接认证成功")
	TouchHeartbeat()
	if h.App != nil && h.App.Ready() {
		if _, err := h.App.GetToken(ctx, false); err != nil {
			log.Printf("[hub] 自建应用凭据预热失败：%v", err)
			return
		}
		users, err := h.App.ListUsers(ctx, true)
		if err != nil {
			log.Printf("[hub] 自建应用凭据预热失败：%v", err)
			return
		}
		h.SyncH5Accounts(users)
	}
}

// SyncH5Accounts syncs contacts into h5_users and initializes admin PINs that are still empty.
func (h *Hub) SyncH5Accounts(users []store.User) {
	if err := h.Store.SyncH5Users(users, h.Cfg.AdminUserIDs); err != nil {
		log.Printf("[hub] 同步 H5 账号失败：%v", err)
		return
	}
	var admins []store.H5User
	for _, u := range h.Store.ListH5Users() {
		if u.IsAdmin && u.PinHash == "" {
			admins = append(admins, u)
		}
	}
	if len(admins) == 0 {
		return
	}
	if h.Cfg.H5AdminPIN != "" {
		hash, salt := auth.HashPIN(h.Cfg.H5AdminPIN, "")
		for _, u := range admins {
			h.Store.SetH5PIN(u.UserID, hash, salt)
			log.Printf("[hub] 已为管理员 %s 设置 H5 初始登录码（来自 H5_ADMIN_PIN）", u.UserID)
		}
		return
	}
	for _, u := range admins {
		pin := auth.GenPIN(6)
		hash, salt := auth.HashPIN(pin, "")
		h.Store.SetH5PIN(u.UserID, hash, salt)
		log.Printf("[hub] 管理员 %s 未配置 H5 登录码，已生成临时登录码：%s（请尽快登录修改或设置 H5_ADMIN_PIN）", u.UserID, pin)
	}
}

// OnDisconnected logs disconnects.
func (h *Hub) OnDisconnected(reason string) {
	log.Printf("[hub] 长连接断开：%s", reason)
}

// OnReconnecting logs reconnect attempts.
func (h *Hub) OnReconnecting(attempt int) {
	log.Printf("[hub] 长连接重连中（第 %d 次）", attempt)
}

// OnEnterChat replies with the welcome message and help text.
func (h *Hub) OnEnterChat(ctx context.Context, frame *aibot.WsFrame) {
	if h.WS == nil {
		return
	}
	body := aibot.CreateTextReplyBody("你好，我是小云助手～\n\n" + HelpText)
	if _, err := h.WS.ReplyWelcome(frame, body); err != nil {
		log.Printf("[hub] 发送欢迎语失败：%v", err)
	}
}

// OnUnsupported replies to non-text messages.
func (h *Hub) OnUnsupported(ctx context.Context, frame *aibot.WsFrame) {
	h.Reply(ctx, frame, "目前只认文字指令，发「帮助」查看用法。")
}

// OnText parses a text frame and dispatches the command.
func (h *Hub) OnText(ctx context.Context, frame *aibot.WsFrame) {
	var msg aibot.TextMessage
	if err := aibot.ParseMessageBody(frame, &msg); err != nil {
		log.Printf("[hub] 解析文本消息失败：%v", err)
		return
	}
	sender := msg.From.UserID
	chatType := msg.ChatType
	if chatType == "" {
		chatType = "single"
	}
	chatID := msg.ChatID
	raw := msg.Text.Content
	text := parser.StripLeadingMentions(raw)
	if err := h.HandleText(ctx, frame, sender, chatType, chatID, text); err != nil {
		var pe *parser.ParseError
		if errors.As(err, &pe) {
			h.Reply(ctx, frame, "⚠️ "+pe.Error())
			return
		}
		log.Printf("[hub] 处理消息失败：%q: %v", text, err)
		h.Reply(ctx, frame, "❌ 处理失败："+err.Error())
	}
}

// HandleText routes one text command. It returns only unexpected/parse errors that should become replies.
func (h *Hub) HandleText(ctx context.Context, frame *aibot.WsFrame, sender, chatType, chatID, text string) error {
	cmd := strings.TrimSpace(text)
	if cmd == "" {
		h.Reply(ctx, frame, "发「帮助」查看用法。")
		return nil
	}
	low := strings.ToLower(cmd)

	if low == "帮助" || low == "help" || low == "?" || low == "？" || low == "菜单" || low == "h" || strings.HasPrefix(cmd, "帮助") {
		h.Reply(ctx, frame, HelpText)
		return nil
	}
	if cmd == "ping" || cmd == "PING" {
		h.Reply(ctx, frame, "pong 🏓")
		return nil
	}
	if cmd == "我是谁" || cmd == "谁" || cmd == "id" || cmd == "ID" || cmd == "我的id" {
		role := ""
		if h.IsAdmin(sender) {
			role = "（管理员）"
		}
		line := "你的 userid：" + sender
		if role != "" {
			line += " " + role
		}
		h.Reply(ctx, frame, strings.TrimRight(line, " "))
		return nil
	}
	if cmd == "天气" || cmd == "查天气" || cmd == "天气怎么样" || cmd == "今天天气" {
		if !h.Cfg.WeatherReady() {
			h.Reply(ctx, frame, "⚠️ 未配置和风天气 API Key。")
			return nil
		}
		digest, err := h.BuildWeatherDigest(ctx, "☀️ 天气速报")
		if err != nil {
			var we *weather.WeatherError
			if errors.As(err, &we) {
				h.Reply(ctx, frame, "⚠️ "+we.Error())
				return nil
			}
			return err
		}
		h.Reply(ctx, frame, digest)
		return nil
	}
	if strings.HasPrefix(cmd, "提醒列表") || strings.HasPrefix(cmd, "我的提醒") || strings.HasPrefix(cmd, "列表") {
		h.Reply(ctx, frame, h.FormatReminderList(sender))
		return nil
	}

	if m := reCancel.FindStringSubmatch(cmd); m != nil {
		rid, _ := strconv.ParseInt(m[1], 10, 64)
		if h.Store.CancelReminder(rid, sender, h.IsAdmin(sender)) {
			h.Store.AddLog(sender, "reminder_cancel", fmt.Sprintf("#%d", rid))
			h.Reply(ctx, frame, fmt.Sprintf("✅ 已取消提醒 #%d", rid))
		} else {
			h.Reply(ctx, frame, fmt.Sprintf("没找到可取消的提醒 #%d（只能取消自己创建的待提醒/已暂停项）。", rid))
		}
		return nil
	}
	if m := rePause.FindStringSubmatch(cmd); m != nil {
		rid, _ := strconv.ParseInt(m[1], 10, 64)
		ok, msg := h.PauseReminder(rid, sender, h.IsAdmin(sender))
		prefix := "⚠️ "
		if ok {
			prefix = "✅ "
		}
		h.Reply(ctx, frame, prefix+msg)
		return nil
	}
	if m := reResume.FindStringSubmatch(cmd); m != nil {
		rid, _ := strconv.ParseInt(m[1], 10, 64)
		ok, msg := h.ResumeReminder(rid, sender, h.IsAdmin(sender))
		prefix := "⚠️ "
		if ok {
			prefix = "✅ "
		}
		h.Reply(ctx, frame, prefix+msg)
		return nil
	}
	if m := reSnooze.FindStringSubmatch(cmd); m != nil {
		num, unit := "", ""
		if len(m) > 1 {
			num = m[1]
		}
		if len(m) > 2 {
			unit = m[2]
		}
		h.SnoozeLastSent(ctx, frame, sender, num, unit)
		return nil
	}

	// shared todos
	if cmd == "待办列表" || cmd == "待办清单" || cmd == "我的待办" || cmd == "待办" {
		h.Reply(ctx, frame, h.FormatTodoList())
		return nil
	}
	if m := reAddTodo.FindStringSubmatch(cmd); m != nil {
		return h.HandleAddTodo(ctx, frame, sender, strings.TrimSpace(m[1]))
	}
	if m := reDoneTodo.FindStringSubmatch(cmd); m != nil {
		tid, _ := strconv.ParseInt(m[1], 10, 64)
		row := h.Store.GetTodo(tid)
		if row == nil {
			h.Reply(ctx, frame, fmt.Sprintf("没找到待办 #%d。", tid))
			return nil
		}
		if row.Done {
			h.Reply(ctx, frame, fmt.Sprintf("待办 #%d「%s」已经完成啦～", tid, row.Title))
			return nil
		}
		updated, err := h.Store.ToggleTodo(tid, sender)
		if err != nil {
			return err
		}
		if updated != nil {
			h.Store.AddLog(sender, "todo_done", fmt.Sprintf("#%d %s", tid, row.Title))
			h.Reply(ctx, frame, fmt.Sprintf("✅ 已完成待办 #%d：%s", tid, row.Title))
		} else {
			h.Reply(ctx, frame, fmt.Sprintf("操作失败：没找到待办 #%d。", tid))
		}
		return nil
	}
	if m := reDeleteTodo.FindStringSubmatch(cmd); m != nil {
		tid, _ := strconv.ParseInt(m[1], 10, 64)
		row := h.Store.GetTodo(tid)
		if row == nil {
			h.Reply(ctx, frame, fmt.Sprintf("没找到待办 #%d。", tid))
			return nil
		}
		ok, err := h.Store.DeleteTodo(tid, sender, h.IsAdmin(sender))
		if err != nil {
			return err
		}
		if ok {
			h.Store.AddLog(sender, "todo_delete", fmt.Sprintf("#%d %s", tid, row.Title))
			h.Reply(ctx, frame, fmt.Sprintf("🗑 已删除待办 #%d：%s", tid, row.Title))
		} else {
			h.Reply(ctx, frame, "只能删除自己创建的待办（管理员可删任意）。")
		}
		return nil
	}

	if m := reSendCmd.FindStringSubmatch(cmd); m != nil {
		h.HandleSendCmd(ctx, frame, sender, strings.TrimSpace(m[1]))
		return nil
	}
	if m := reNoticeCmd.FindStringSubmatch(cmd); m != nil {
		h.HandleNoticeCmd(ctx, frame, sender, chatType, chatID, strings.TrimSpace(m[1]))
		return nil
	}
	if m := reReminderCmd.FindStringSubmatch(cmd); m != nil {
		return h.CreateReminder(ctx, frame, sender, chatType, chatID, strings.TrimSpace(m[1]))
	}

	for _, kw := range h.loadFAQ() {
		if strings.Contains(strings.ToLower(cmd), strings.ToLower(kw[0])) {
			h.Reply(ctx, frame, kw[1])
			return nil
		}
	}
	h.Reply(ctx, frame, "没看懂这条指令～发「帮助」查看用法，例如：\n• 提醒 张三 明天 9:00 交房租\n• 发 张三 今晚不回家吃饭")
	return nil
}

// ---------- sending / broadcasting ----------

// SendImmediate sends a message now: @all needs broadcast permission, others are direct.
func (h *Hub) SendImmediate(ctx context.Context, senderUID, targetUserID, content string) (string, error) {
	content = strings.TrimSpace(content)
	if content == "" {
		return "", &UserError{Msg: "内容不能为空"}
	}
	if h.App == nil {
		return "", fmt.Errorf("自建应用未初始化")
	}
	senderName := h.UserName(ctx, senderUID)
	stamp := h.Now().Format("01-02 15:04")
	if targetUserID == "@all" {
		if !h.CanBroadcast(senderUID) {
			return "", &UserError{Msg: "你没有全员通报权限", Forbidden: true}
		}
		text := FormatCard("📢 全员通报", content, "👤 "+senderName+" · 🕘 "+stamp)
		if _, err := h.App.SendText(ctx, "@all", text); err != nil {
			return "", err
		}
		h.Store.AddLog(senderUID, "broadcast", truncRunes(content, 200))
		return "全员", nil
	}
	users, err := h.ListUsers(ctx, false)
	if err != nil {
		return "", err
	}
	var target *store.User
	for i := range users {
		if users[i].UserID == targetUserID {
			target = &users[i]
			break
		}
	}
	if target == nil {
		return "", &UserError{Msg: "成员不存在"}
	}
	targetName := target.DisplayName()
	text := FormatCard("📨 "+senderName+" 的消息", content, "🕘 "+stamp+" · 小云助手")
	if _, err := h.App.SendText(ctx, targetUserID, text); err != nil {
		return "", err
	}
	h.Store.AddLog(senderUID, "send_immediate", fmt.Sprintf("给 %s：%s", targetName, truncRunes(content, 200)))
	return targetName, nil
}

// Broadcast sends an @all broadcast.
func (h *Hub) Broadcast(ctx context.Context, senderUID, content string) error {
	_, err := h.SendImmediate(ctx, senderUID, "@all", content)
	return err
}

// HandleSendCmd handles "发 张三 内容".
func (h *Hub) HandleSendCmd(ctx context.Context, frame *aibot.WsFrame, sender, rest string) {
	targetTok, content := splitFirstWord(rest)
	content = strings.TrimSpace(content)
	if targetTok == "" || content == "" {
		h.Reply(ctx, frame, "格式：发 张三 今晚不回家吃饭（也可以发 全员 内容）")
		return
	}
	var targetUID string
	if allTargetNames[strings.TrimLeft(targetTok, "@")] {
		targetUID = "@all"
	} else {
		users, err := h.ListUsers(ctx, false)
		if err != nil {
			h.Reply(ctx, frame, "❌ 发送失败："+err.Error())
			return
		}
		uid, _, err := parser.ResolveUser(targetTok, users)
		if err != nil {
			var pe *parser.ParseError
			if errors.As(err, &pe) {
				h.Reply(ctx, frame, "⚠️ "+pe.Error())
			} else {
				h.Reply(ctx, frame, "❌ 发送失败："+err.Error())
			}
			return
		}
		targetUID = uid
	}
	targetName, err := h.SendImmediate(ctx, sender, targetUID, content)
	if err != nil {
		var ue *UserError
		if errors.As(err, &ue) && ue.Forbidden {
			h.Reply(ctx, frame, fmt.Sprintf("⚠️ %s（需要管理员在 ADMIN_USERIDS 中，或开启 ALLOW_ALL_BROADCAST）", ue.Msg))
			return
		}
		log.Printf("[hub] 立即发送失败：%v", err)
		h.Reply(ctx, frame, "❌ 发送失败："+err.Error())
		return
	}
	h.Reply(ctx, frame, fmt.Sprintf("✅ 已发送给 %s：%s", targetName, preview60(content)))
}

// HandleNoticeCmd handles immediate or scheduled @all notices.
func (h *Hub) HandleNoticeCmd(ctx context.Context, frame *aibot.WsFrame, sender, chatType, chatID, rest string) {
	first, tail, _ := strings.Cut(rest, " ")
	if allTargetNames[strings.TrimLeft(first, "@")] && strings.TrimSpace(tail) != "" {
		rest = strings.TrimSpace(tail)
	}
	if rest == "" {
		h.Reply(ctx, frame, "请写上通报内容，例如：通知 明天上午停水，请提前储水")
		return
	}
	parsed := parser.ParseTimePrefix(rest, h.Now())
	if parsed != nil {
		if parsed.Rest == "" {
			h.Reply(ctx, frame, "缺少通报内容，例如：通知 明天 9:00 停水")
			return
		}
		if !h.CanBroadcast(sender) {
			h.Reply(ctx, frame, "⚠️ 你没有全员通报权限（需要管理员在 ADMIN_USERIDS 中配置，或开启 ALLOW_ALL_BROADCAST）。")
			return
		}
		h.ScheduleReminder(ctx, frame, sender, chatType, chatID, "@all", "全员", parsed.Rest, parsed.Due, parsed.Repeat)
		return
	}
	if !h.CanBroadcast(sender) {
		h.Reply(ctx, frame, "⚠️ 你没有全员通报权限（需要管理员在 ADMIN_USERIDS 中配置，或开启 ALLOW_ALL_BROADCAST）。")
		return
	}
	if err := h.Broadcast(ctx, sender, rest); err != nil {
		log.Printf("[hub] 全员通报发送失败：%v", err)
		h.Reply(ctx, frame, "❌ 全员通报发送失败："+err.Error())
		return
	}
	h.Reply(ctx, frame, "✅ 已向全员通报："+preview60(rest))
}

// ---------- reminders ----------

// CreateReminder parses and schedules a "提醒 ..." command.
func (h *Hub) CreateReminder(ctx context.Context, frame *aibot.WsFrame, sender, chatType, chatID, bodyText string) error {
	if h.App == nil {
		return fmt.Errorf("自建应用未初始化")
	}
	users, err := h.ListUsers(ctx, false)
	if err != nil {
		return err
	}
	senderName := sender
	found := false
	for _, u := range users {
		if u.UserID == sender {
			senderName = u.DisplayName()
			found = true
			break
		}
	}
	if !found {
		senderName = h.UserName(ctx, sender)
		users = append(users, store.User{UserID: sender, Name: senderName})
	}
	parsed, err := parser.ParseReminder(bodyText, sender, senderName, users, h.Now())
	if err != nil {
		return err
	}
	if parsed.TargetUserID == "@all" && !h.CanBroadcast(sender) {
		h.Reply(ctx, frame, "⚠️ 你没有全员通报权限（需要管理员在 ADMIN_USERIDS 中配置，或开启 ALLOW_ALL_BROADCAST）。")
		return nil
	}
	h.ScheduleReminder(ctx, frame, sender, chatType, chatID, parsed.TargetUserID, parsed.TargetName, parsed.Content, parsed.Due, parsed.Repeat)
	return nil
}

// ScheduleReminder stores a reminder and replies with confirmation.
func (h *Hub) ScheduleReminder(ctx context.Context, frame *aibot.WsFrame, sender, chatType, chatID, targetUID, targetName, content string, due time.Time, repeat string) {
	now := h.Now()
	if !due.After(now.Add(1 * time.Second)) {
		h.Reply(ctx, frame, fmt.Sprintf("⚠️ 时间已经过去了：%s，请重新设置。", due.Format("2006-01-02 15:04")))
		return
	}
	rid, err := h.Store.AddReminder(store.AddReminderParams{
		Creator:      sender,
		TargetUserID: targetUID,
		TargetName:   targetName,
		Content:      content,
		DueAt:        due.Unix(),
		Repeat:       repeat,
		ChatType:     chatType,
		ChatID:       chatID,
	})
	if err != nil {
		h.Reply(ctx, frame, "❌ 设置提醒失败："+err.Error())
		return
	}
	h.Store.AddLog(sender, "reminder_create", fmt.Sprintf("#%d → %s @ %s：%s", rid, targetName, due.Format("01-02 15:04"), truncRunes(content, 120)))
	repeatLabel := RepeatLabels[repeat]
	repeatNote := ""
	if repeatLabel != "" {
		repeatNote = fmt.Sprintf("（%s重复）", repeatLabel)
	}
	h.Reply(ctx, frame, fmt.Sprintf("✅ 已设置提醒 #%d%s\n• 时间：%s（%s）\n• 对象：%s\n• 内容：%s",
		rid, repeatNote, due.Format("2006-01-02 15:04"), h.Cfg.TZ, targetName, content))
}

// SnoozeReminder postpones a pending reminder; repeating reminders also get a one-off copy.
func (h *Hub) SnoozeReminder(rid int64, actor string, minutes int, isAdmin bool) (int64, error) {
	row := h.Store.GetReminder(rid)
	if row == nil {
		return 0, &UserError{Msg: "没找到这条提醒"}
	}
	if !isAdmin && row.Creator != actor {
		return 0, &UserError{Msg: "只能操作自己创建的提醒"}
	}
	if row.Status != "pending" {
		return 0, &UserError{Msg: "只有待提醒中的提醒可以稍后"}
	}
	if minutes < 1 {
		minutes = 1
	}
	if minutes > 24*60 {
		minutes = 24 * 60
	}
	nowTS := time.Now().Unix()
	newDue := nowTS + int64(minutes)*60
	targetName := h.displayNameWithFallback(h.storedDisplayNames(), row.TargetUserID, row.TargetName)
	var newID int64
	var detail string
	if row.Repeat != "" {
		dueDT := time.Unix(row.DueAt, 0).In(h.Loc)
		nxt := NextDue(dueDT, row.Repeat)
		for nxt.Unix() <= nowTS {
			nxt = NextDue(nxt, row.Repeat)
		}
		h.Store.SetReminderDue(rid, nxt.Unix())
		id, err := h.Store.AddReminder(store.AddReminderParams{
			Creator:      row.Creator,
			TargetUserID: row.TargetUserID,
			TargetName:   targetName,
			Content:      row.Content,
			DueAt:        newDue,
			Repeat:       "",
			ChatType:     row.ChatType,
			ChatID:       row.ChatID,
		})
		if err != nil {
			return 0, err
		}
		newID = id
		detail = fmt.Sprintf("#%d 稍后 %d 分钟（一次性 #%d @ %s，原周期下次 %s）", rid, minutes, newID, h.FmtLocal(newDue), h.FmtLocal(nxt.Unix()))
	} else {
		h.Store.SetReminderDue(rid, newDue)
		newID = rid
		detail = fmt.Sprintf("#%d 稍后 %d 分钟 → %s", rid, minutes, h.FmtLocal(newDue))
	}
	h.Store.AddLog(actor, "reminder_snooze", detail)
	return newID, nil
}

// PauseReminder pauses a repeating reminder. Callers check ownership via isAdmin.
func (h *Hub) PauseReminder(rid int64, actor string, isAdmin bool) (bool, string) {
	row := h.Store.GetReminder(rid)
	if row == nil {
		return false, fmt.Sprintf("没找到提醒 #%d", rid)
	}
	if !isAdmin && row.Creator != actor {
		return false, "只能操作自己创建的提醒"
	}
	if row.Repeat == "" {
		return false, "只有重复提醒可以暂停"
	}
	if row.Status != "pending" {
		return false, "这条提醒当前不是在待提醒状态"
	}
	h.Store.PauseReminder(rid)
	h.Store.AddLog(actor, "reminder_pause", fmt.Sprintf("#%d %s", rid, truncRunes(row.Content, 100)))
	return true, fmt.Sprintf("已暂停提醒 #%d（%s），发「恢复提醒 %d」可恢复", rid, row.Content, rid)
}

// ResumeReminder resumes a paused reminder with a recomputed next due time.
func (h *Hub) ResumeReminder(rid int64, actor string, isAdmin bool) (bool, string) {
	row := h.Store.GetReminder(rid)
	if row == nil {
		return false, fmt.Sprintf("没找到提醒 #%d", rid)
	}
	if !isAdmin && row.Creator != actor {
		return false, "只能操作自己创建的提醒"
	}
	if row.Status != "paused" {
		return false, "这条提醒没有在暂停中"
	}
	dueDT := time.Unix(row.DueAt, 0).In(h.Loc)
	now := h.Now()
	repeat := row.Repeat
	if repeat == "" {
		repeat = "daily"
	}
	guard := 0
	for !dueDT.After(now) && guard < 1000 {
		dueDT = NextDue(dueDT, repeat)
		guard++
	}
	h.Store.ResumeReminder(rid, dueDT.Unix())
	h.Store.AddLog(actor, "reminder_resume", fmt.Sprintf("#%d 下次 %s", rid, dueDT.Format("01-02 15:04")))
	return true, fmt.Sprintf("已恢复提醒 #%d，下次提醒：%s", rid, dueDT.Format("2006-01-02 15:04"))
}

// SnoozeLastSent handles the bot's "稍后 [N 分钟/小时]" reply.
func (h *Hub) SnoozeLastSent(ctx context.Context, frame *aibot.WsFrame, sender, num, unit string) {
	minutes := 10
	if num != "" {
		n, _ := strconv.Atoi(num)
		minutes = n
		if strings.HasPrefix(unit, "小时") || strings.HasPrefix(unit, "钟头") {
			minutes *= 60
		}
	}
	if minutes < 1 {
		minutes = 1
	}
	if minutes > 24*60 {
		minutes = 24 * 60
	}
	nowTS := time.Now().Unix()
	row := h.Store.LatestSentForTarget(sender, nowTS-48*3600)
	if row == nil {
		h.Reply(ctx, frame, "最近 48 小时没有发给你的提醒可以稍后～")
		return
	}
	dueAt := nowTS + int64(minutes)*60
	newID, err := h.Store.AddReminder(store.AddReminderParams{
		Creator:      row.Creator,
		TargetUserID: row.TargetUserID,
		TargetName:   h.displayNameWithFallback(h.storedDisplayNames(), row.TargetUserID, row.TargetName),
		Content:      row.Content,
		DueAt:        dueAt,
		Repeat:       "",
		ChatType:     row.ChatType,
		ChatID:       row.ChatID,
	})
	if err != nil {
		h.Reply(ctx, frame, "❌ 稍后提醒失败："+err.Error())
		return
	}
	h.Store.AddLog(sender, "reminder_snooze", fmt.Sprintf("#%d 稍后 %d 分钟（原 #%d）", newID, minutes, row.ID))
	h.Reply(ctx, frame, fmt.Sprintf("✅ 好的，%d 分钟后再提醒你一次：%s", minutes, row.Content))
}

// ---------- todos ----------

// HandleAddTodo handles "待办 [给] 张三 交房租".
func (h *Hub) HandleAddTodo(ctx context.Context, frame *aibot.WsFrame, sender, rest string) error {
	var users []store.User
	if h.App != nil {
		var err error
		users, err = h.ListUsers(ctx, false)
		if err != nil {
			return err
		}
	}
	assigneeUID, assigneeName := "", ""
	title := strings.TrimSpace(rest)
	first, remainder := splitFirstWord(rest)
	if first == "给" || first == "指派" {
		if remainder != "" {
			first, remainder = splitFirstWord(remainder)
		}
	}
	candidate := strings.TrimLeft(first, "@")
	var matched *store.User
	for i := range users {
		if parser.MatchUserToken(candidate, users[i]) {
			matched = &users[i]
			break
		}
	}
	if matched != nil && remainder != "" {
		assigneeUID = matched.UserID
		assigneeName = matched.DisplayName()
		title = remainder
	}
	if title == "" {
		h.Reply(ctx, frame, "请写待办内容，例如：待办 买菜；待办 张三 交房租")
		return nil
	}
	tid, err := h.Store.AddTodo(store.AddTodoParams{
		Creator:        sender,
		Title:          title,
		AssigneeUserID: assigneeUID,
		AssigneeName:   assigneeName,
	})
	if err != nil {
		return err
	}
	detail := fmt.Sprintf("#%d %s", tid, title)
	if assigneeName != "" {
		detail += " → " + assigneeName
	}
	h.Store.AddLog(sender, "todo_add", detail)
	suffix := "（全家共享）"
	if assigneeName != "" {
		suffix = fmt.Sprintf("（指派给 %s）", assigneeName)
	}
	h.Reply(ctx, frame, fmt.Sprintf("✅ 已添加待办 #%d：%s %s", tid, title, suffix))
	return nil
}

// FormatTodoList renders open todos for the bot.
func (h *Hub) FormatTodoList() string {
	rows := h.Store.ListTodos(true)
	if len(rows) == 0 {
		return "📭 没有未完成的待办。\n发「待办 买菜」可以添加一条。"
	}
	lines := []string{"📝 未完成待办", Rule}
	nameMap := h.storedDisplayNames()
	for i, r := range rows {
		if i >= 30 {
			break
		}
		who := ""
		if strings.TrimSpace(r.AssigneeName) != "" || r.AssigneeUserID != "" {
			who = " → " + h.displayNameWithFallback(nameMap, r.AssigneeUserID, r.AssigneeName)
		}
		when := strings.TrimSpace(r.DueDate + " " + r.RemindTime)
		due := ""
		if when != "" {
			due = "（" + when + "）"
		}
		lines = append(lines, fmt.Sprintf("#%d  %s%s%s", r.ID, r.Title, who, due))
	}
	lines = append(lines, "", "发「完成 编号」可标记完成")
	return strings.Join(lines, "\n")
}

// FormatReminderList renders active reminders for the bot.
func (h *Hub) FormatReminderList(sender string) string {
	showAll := h.IsAdmin(sender) && len(h.Cfg.AdminUserIDs) > 0
	creator := sender
	if showAll {
		creator = ""
	}
	rows := h.Store.ListActiveReminders(creator, 40)
	if len(rows) == 0 {
		return "📭 目前没有待提醒的事项。"
	}
	lines := []string{"📋 待提醒事项", Rule}
	nameMap := h.storedDisplayNames()
	for _, r := range rows {
		repeat := ""
		if label, ok := RepeatLabels[r.Repeat]; ok {
			repeat = "（" + label + "）"
		}
		paused := ""
		if r.Status == "paused" {
			paused = "⏸ 已暂停 · "
		}
		who := ""
		if showAll && r.Creator != sender {
			who = "[" + h.displayNameWithFallback(nameMap, r.Creator, r.Creator) + "] "
		}
		when := h.FmtLocal(r.DueAt)
		if r.Status == "paused" {
			when = "下次 " + when
		}
		targetName := h.displayNameWithFallback(nameMap, r.TargetUserID, r.TargetName)
		line := fmt.Sprintf("#%d  %s%s → %s：%s%s %s", r.ID, paused, when, targetName, r.Content, repeat, who)
		lines = append(lines, strings.TrimRight(line, " "))
	}
	return strings.Join(lines, "\n")
}
