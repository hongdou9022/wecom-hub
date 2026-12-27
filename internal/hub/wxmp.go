package hub

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/hongdou9022/wecom-hub/internal/parser"
	"github.com/hongdou9022/wecom-hub/internal/store"
)

const (
	// WXMPBindGuide is shown when a WeChat official-account visitor has not bound an H5 account yet.
	WXMPBindGuide = "你还没有绑定成员账号。\n请点击公众号菜单「小云助手」打开面板并登录，绑定后再试～"
	// WXMPWelcome is shown after following the official account.
	WXMPWelcome     = "欢迎使用小云助手 ☁️\n点击菜单「小云助手」打开面板并登录后，即可在公众号里发「今日」「通知」「提醒」「待办」「天气」等指令；主动提醒仍通过企业微信自建应用推送。"
	wxmpNoBroadcast = "⚠️ 公众号内暂不支持全员通报，请在企业微信或小云助手中操作。"
)

// WXMPHelpText describes the safe subset of commands supported in the official account.
const WXMPHelpText = `🤖 小云助手 · 公众号指令
━━━━━━━━━━━━━━
• 今日：查看今天的提醒、待办、纪念日
• 提醒 明天 9:00 交房租（可写「提醒 张三 ...」）
• 通知 张健 11:27 你好（给指定成员发通知，也可写「通知 张健 你好」立即发送）
• 提醒列表 / 取消提醒 3 / 暂停提醒 3 / 恢复提醒 3
• 待办 买菜 / 待办 张三 交房租
• 待办列表 / 完成 2
• 天气：查看最新天气
• 稍后 10分钟 / 稍后 1小时
• 帮助：显示本说明

主动提醒由企业微信自建应用推送；公众号只处理对话指令。`

// WXMPSendHelpText is returned by the official-account "帮助" menu and explains all sending methods.
const WXMPSendHelpText = `📨 小云助手 · 发送方式
━━━━━━━━━━━━━━
1️⃣ 企业微信智能机器人
单聊或群里 @小云助手：
• 发 张三 今晚不回家吃饭
• 通知 明天上午停水，请提前储水
• 通知 明天 9:00 停水（定时全员）
• 提醒 张三 明天 9:00 交房租
• 待办 张三 交房租

2️⃣ 小云助手 H5 面板
点菜单「小云助手」登录 →「发送」页：
• 选人 / 全员，立即发送或定时发送
• 可使用常用模板

3️⃣ 微信公众号（当前）
• 给指定成员发通知：通知 张健 11:27 你好（定时，也可用「发 张健 ...」）
• 立即通知：通知 张健 你好
• 个人指令：今日 / 提醒 ... / 待办 ... / 天气
• 全员通报请用上面两种方式

提醒、简报、天气等主动通知仍由企业微信自建应用推送。`

// IsWXMPWeatherCommand reports whether text asks for weather (handled asynchronously by the web callback).
func IsWXMPWeatherCommand(text string) bool {
	switch strings.TrimSpace(text) {
	case "天气", "查天气", "天气怎么样", "今天天气":
		return true
	}
	return false
}

func wxmpSnoozeText(h *Hub, sender, num, unit string) string {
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
	nowTS := h.Now().Unix()
	row := h.Store.LatestSentForTarget(sender, nowTS-48*3600)
	if row == nil {
		return "最近 48 小时没有发给你的提醒可以稍后～"
	}
	dueAt := nowTS + int64(minutes)*60
	newID, err := h.Store.AddReminder(store.AddReminderParams{
		Creator:      row.Creator,
		TargetUserID: row.TargetUserID,
		TargetName:   row.TargetName,
		Content:      row.Content,
		DueAt:        dueAt,
		Repeat:       "",
		ChatType:     row.ChatType,
		ChatID:       row.ChatID,
	})
	if err != nil {
		return "❌ 稍后提醒失败：" + err.Error()
	}
	h.Store.AddLog(sender, "reminder_snooze", fmt.Sprintf("#%d 稍后 %d 分钟（原 #%d）", newID, minutes, row.ID))
	return fmt.Sprintf("✅ 好的，%d 分钟后再提醒你一次：%s", minutes, row.Content)
}

func (h *Hub) createWXMPReminder(ctx context.Context, sender, bodyText string) string {
	return h.createWXMPPersonal(ctx, sender, bodyText, "提醒")
}

func (h *Hub) createWXMPPersonal(ctx context.Context, sender, bodyText, label string) string {
	if h.App == nil {
		return "❌ 自建应用未初始化，暂时无法识别成员。"
	}
	users, err := h.App.ListUsers(ctx, false)
	if err != nil {
		return "❌ 读取成员失败：" + err.Error()
	}
	senderName := sender
	found := false
	for _, u := range users {
		if u.UserID == sender {
			if u.Name != "" {
				senderName = u.Name
			}
			found = true
			break
		}
	}
	if !found {
		users = append(users, store.User{UserID: sender, Name: senderName})
	}
	parsed, err := parser.ParseReminder(bodyText, sender, senderName, users, h.Now())
	if err != nil {
		var pe *parser.ParseError
		if errors.As(err, &pe) {
			return "⚠️ " + pe.Error()
		}
		return "❌ 设置提醒失败：" + err.Error()
	}
	if parsed.TargetUserID == "@all" {
		return wxmpNoBroadcast
	}
	if !parsed.Due.After(h.Now().Add(1 * time.Second)) {
		return fmt.Sprintf("⚠️ 时间已经过去了：%s，请重新设置。", parsed.Due.Format("2006-01-02 15:04"))
	}
	rid, err := h.Store.AddReminder(store.AddReminderParams{
		Creator:      sender,
		TargetUserID: parsed.TargetUserID,
		TargetName:   parsed.TargetName,
		Content:      parsed.Content,
		DueAt:        parsed.Due.Unix(),
		Repeat:       parsed.Repeat,
		ChatType:     "single",
		ChatID:       "wxmp:" + sender,
	})
	if err != nil {
		return "❌ 设置提醒失败：" + err.Error()
	}
	h.Store.AddLog(sender, "reminder_create", fmt.Sprintf("#%d → %s @ %s：%s", rid, parsed.TargetName, parsed.Due.Format("01-02 15:04"), truncRunes(parsed.Content, 120)))
	repeatNote := ""
	if label := RepeatLabels[parsed.Repeat]; label != "" {
		repeatNote = fmt.Sprintf("（%s重复）", label)
	}
	return fmt.Sprintf("✅ 已设置%s #%d%s\n• 时间：%s（%s）\n• 对象：%s\n• 内容：%s",
		label, rid, repeatNote, parsed.Due.Format("2006-01-02 15:04"), h.Cfg.TZ, parsed.TargetName, parsed.Content)
}

// handleWXMPNotice handles personal notices from the official account:
// "通知 张健 11:27 你好" schedules a personal reminder, and "通知 张健 你好" sends immediately.
// All-member notices and broadcasts remain rejected.
func (h *Hub) handleWXMPNotice(ctx context.Context, sender, rest string) string {
	rest = strings.TrimSpace(rest)
	if rest == "" {
		return "请写上通知对象和内容，例如：通知 张健 11:27 你好"
	}
	if h.App == nil {
		return "❌ 自建应用未初始化，暂时无法发送通知。"
	}
	users, err := h.App.ListUsers(ctx, false)
	if err != nil {
		return "❌ 读取成员失败：" + err.Error()
	}
	first, tail := splitFirstWord(rest)
	firstKey := strings.TrimLeft(first, "@")
	if first == "" || allTargetNames[firstKey] {
		return wxmpNoBroadcast
	}
	uid, targetName, err := parser.ResolveUser(first, users)
	if err != nil {
		if strings.Contains(rest, " ") {
			if p := parser.ParseTimePrefix(rest, h.Now()); p != nil && strings.TrimSpace(p.Rest) != "" {
				// 时间开头的写法（通知 明天 9:00 停水）属于全员通报格式，不在公众号开放。
				return wxmpNoBroadcast
			}
		}
		return fmt.Sprintf("⚠️ 没找到成员「%s」，请用姓名或 userid，例如：通知 张健 11:27 你好", first)
	}
	tail = strings.TrimSpace(tail)
	if tail == "" {
		return "请写上通知内容，例如：通知 张健 11:27 你好"
	}
	if p := parser.ParseTimePrefix(tail, h.Now()); p != nil {
		if strings.TrimSpace(p.Rest) == "" {
			return "缺少通知内容，例如：通知 张健 11:27 你好"
		}
		return h.createWXMPPersonal(ctx, sender, rest, "通知")
	}
	name, err := h.SendImmediate(ctx, sender, uid, tail)
	if err != nil {
		var ue *UserError
		if errors.As(err, &ue) {
			return "⚠️ " + ue.Msg
		}
		return "❌ 发送通知失败：" + err.Error()
	}
	if name == "" {
		name = targetName
	}
	return fmt.Sprintf("✅ 已通知 %s：%s", name, truncRunes(tail, 80))
}

func (h *Hub) addWXMPTodo(ctx context.Context, sender, rest string) string {
	var users []store.User
	if h.App != nil {
		if list, err := h.App.ListUsers(ctx, false); err == nil {
			users = list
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
		name := users[i].Name
		if name == "" {
			name = users[i].UserID
		}
		if candidate == users[i].UserID || strings.EqualFold(candidate, name) {
			matched = &users[i]
			break
		}
	}
	if matched != nil && remainder != "" {
		assigneeUID = matched.UserID
		assigneeName = matched.Name
		if assigneeName == "" {
			assigneeName = assigneeUID
		}
		title = remainder
	}
	if title == "" {
		return "请写待办内容，例如：待办 买菜；待办 张三 交房租"
	}
	tid, err := h.Store.AddTodo(store.AddTodoParams{
		Creator:        sender,
		Title:          title,
		AssigneeUserID: assigneeUID,
		AssigneeName:   assigneeName,
	})
	if err != nil {
		return "❌ 添加待办失败：" + err.Error()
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
	return fmt.Sprintf("✅ 已添加待办 #%d：%s %s", tid, title, suffix)
}

func (h *Hub) doneWXMPTodo(sender, rawID string) string {
	tid, _ := strconv.ParseInt(rawID, 10, 64)
	row := h.Store.GetTodo(tid)
	if row == nil {
		return fmt.Sprintf("没找到待办 #%d。", tid)
	}
	if row.Done {
		return fmt.Sprintf("待办 #%d「%s」已经完成啦～", tid, row.Title)
	}
	updated, err := h.Store.ToggleTodo(tid, sender)
	if err != nil {
		return "❌ 操作失败：" + err.Error()
	}
	if updated == nil {
		return fmt.Sprintf("操作失败：没找到待办 #%d。", tid)
	}
	h.Store.AddLog(sender, "todo_done", fmt.Sprintf("#%d %s", tid, row.Title))
	return fmt.Sprintf("✅ 已完成待办 #%d：%s", tid, row.Title)
}

// HandleWXMPText handles one official-account text command for a bound member and returns the reply text.
// It intentionally supports personal commands only; sending/broadcasts stay in WeCom.
func (h *Hub) HandleWXMPText(ctx context.Context, sender, text string) string {
	cmd := strings.TrimSpace(text)
	if cmd == "" {
		return "发「帮助」查看用法。"
	}
	low := strings.ToLower(cmd)

	if low == "帮助" || low == "help" || low == "?" || low == "？" || low == "菜单" || low == "h" || strings.HasPrefix(cmd, "帮助") {
		return WXMPHelpText
	}
	if cmd == "ping" || cmd == "PING" {
		return "pong 🏓"
	}
	if cmd == "我是谁" || cmd == "谁" || cmd == "id" || cmd == "ID" || cmd == "我的id" {
		role := ""
		if h.IsAdmin(sender) {
			role = "（管理员）"
		}
		return strings.TrimRight("你的 userid："+sender+" "+role, " ")
	}
	if cmd == "今日" || cmd == "今天" || cmd == "今日简报" || cmd == "简报" || cmd == "查看今日简报" {
		return h.FormatTodayBrief(sender)
	}
	if IsWXMPWeatherCommand(cmd) {
		return "请稍候查看天气结果，或发送「天气」重试。"
	}
	if strings.HasPrefix(cmd, "提醒列表") || strings.HasPrefix(cmd, "我的提醒") || strings.HasPrefix(cmd, "列表") {
		return h.FormatReminderList(sender)
	}
	if m := reCancel.FindStringSubmatch(cmd); m != nil {
		rid, _ := strconv.ParseInt(m[1], 10, 64)
		if h.Store.CancelReminder(rid, sender, h.IsAdmin(sender)) {
			h.Store.AddLog(sender, "reminder_cancel", fmt.Sprintf("#%d", rid))
			return fmt.Sprintf("✅ 已取消提醒 #%d", rid)
		}
		return fmt.Sprintf("没找到可取消的提醒 #%d（只能取消自己创建的待提醒/已暂停项）。", rid)
	}
	if m := rePause.FindStringSubmatch(cmd); m != nil {
		rid, _ := strconv.ParseInt(m[1], 10, 64)
		ok, msg := h.PauseReminder(rid, sender, h.IsAdmin(sender))
		if ok {
			return "✅ " + msg
		}
		return "⚠️ " + msg
	}
	if m := reResume.FindStringSubmatch(cmd); m != nil {
		rid, _ := strconv.ParseInt(m[1], 10, 64)
		ok, msg := h.ResumeReminder(rid, sender, h.IsAdmin(sender))
		if ok {
			return "✅ " + msg
		}
		return "⚠️ " + msg
	}
	if m := reSnooze.FindStringSubmatch(cmd); m != nil {
		num, unit := "", ""
		if len(m) > 1 {
			num = m[1]
		}
		if len(m) > 2 {
			unit = m[2]
		}
		return wxmpSnoozeText(h, sender, num, unit)
	}
	if cmd == "待办列表" || cmd == "待办清单" || cmd == "我的待办" || cmd == "待办" {
		return h.FormatTodoList()
	}
	if m := reAddTodo.FindStringSubmatch(cmd); m != nil {
		return h.addWXMPTodo(ctx, sender, strings.TrimSpace(m[1]))
	}
	if m := reDoneTodo.FindStringSubmatch(cmd); m != nil {
		return h.doneWXMPTodo(sender, m[1])
	}
	if m := reDeleteTodo.FindStringSubmatch(cmd); m != nil {
		tid, _ := strconv.ParseInt(m[1], 10, 64)
		row := h.Store.GetTodo(tid)
		if row == nil {
			return fmt.Sprintf("没找到待办 #%d。", tid)
		}
		ok, err := h.Store.DeleteTodo(tid, sender, h.IsAdmin(sender))
		if err != nil {
			return "❌ 删除失败：" + err.Error()
		}
		if !ok {
			return "只能删除自己创建的待办（管理员可删任意）。"
		}
		h.Store.AddLog(sender, "todo_delete", fmt.Sprintf("#%d %s", tid, row.Title))
		return fmt.Sprintf("🗑 已删除待办 #%d：%s", tid, row.Title)
	}
	if m := reSendCmd.FindStringSubmatch(cmd); m != nil {
		return h.handleWXMPNotice(ctx, sender, strings.TrimSpace(m[1]))
	}
	if m := reNoticeCmd.FindStringSubmatch(cmd); m != nil {
		return h.handleWXMPNotice(ctx, sender, strings.TrimSpace(m[1]))
	}
	if m := reReminderCmd.FindStringSubmatch(cmd); m != nil {
		return h.createWXMPReminder(ctx, sender, strings.TrimSpace(m[1]))
	}
	for _, kw := range h.loadFAQ() {
		if strings.Contains(strings.ToLower(cmd), strings.ToLower(kw[0])) {
			return kw[1]
		}
	}
	return "没看懂这条指令～发「帮助」查看用法，例如：\n• 今日\n• 提醒 明天 9:00 交房租\n• 待办 买菜"
}
