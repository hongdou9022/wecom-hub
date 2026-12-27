package parser

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/hongdou9022/wecom-hub/internal/store"
)

// ParseError is a user-facing instruction parsing error.
type ParseError struct{ Msg string }

func (e *ParseError) Error() string { return e.Msg }

// ParsedTime is a parsed time prefix with the remaining text.
type ParsedTime struct {
	Due    time.Time
	Repeat string
	Rest   string
}

// ReminderCommand is a fully parsed reminder instruction.
type ReminderCommand struct {
	TargetUserID string
	TargetName   string
	Due          time.Time
	Repeat       string
	Content      string
}

var repeatPrefixes = []struct{ prefix, repeat string }{
	{"每天", "daily"},
	{"每周", "weekly"},
	{"每月", "monthly"},
	{"工作日", "workdays"},
}

var allTargetNames = map[string]bool{
	"所有人": true, "全员": true, "大家": true, "全体": true, "全部": true,
}

var (
	relRe     = regexp.MustCompile(`^(?:(\d+)\s*(秒钟?|分钟?|小时|钟头|天)|半\s*小时)\s*后\s*`)
	dateFull  = regexp.MustCompile(`^(\d{4})\s*[-/年]\s*(\d{1,2})\s*[-/月]\s*(\d{1,2})\s*[日号]?\s*`)
	dateMDRe  = regexp.MustCompile(`^(\d{1,2})\s*月\s*(\d{1,2})\s*[日号]?\s*`)
	dayWordRe = regexp.MustCompile(`^(今天|明天|后天)\s*`)
	clockRe   = regexp.MustCompile(`^(上午|早上|凌晨|中午|下午|晚上)?\s*(\d{1,2})\s*(?:[:：]|点|时)\s*(\d{1,2})?\s*分?`)
)

// StripLeadingMentions removes one leading @mention (e.g. "@小云助手 ") from a group message.
func StripLeadingMentions(text string) string {
	s := strings.TrimSpace(text)
	if !strings.HasPrefix(s, "@") {
		return s
	}
	runes := []rune(s)
	i := 1
	for i < len(runes) && !unicode.IsSpace(runes[i]) {
		i++
	}
	if i >= len(runes) {
		return s
	}
	j := i
	for j < len(runes) && unicode.IsSpace(runes[j]) {
		j++
	}
	return strings.TrimSpace(string(runes[j:]))
}

func applyMod(hour int, mod string) int {
	switch mod {
	case "下午", "晚上":
		if hour < 12 {
			hour += 12
		}
	case "中午":
		if hour < 11 {
			hour += 12
		}
	case "上午", "早上", "凌晨":
		if hour == 12 {
			hour = 0
		}
	}
	return hour
}

func group(s string, m []int, idx int) (string, bool) {
	start := m[idx*2]
	end := m[idx*2+1]
	if start < 0 || end < 0 {
		return "", false
	}
	return s[start:end], true
}

func matchClock(text string) (hour, minute, consumed int, ok bool) {
	m := clockRe.FindStringSubmatchIndex(text)
	if m == nil {
		return 0, 0, 0, false
	}
	h, _ := strconv.Atoi(text[m[4]:m[5]])
	if mod, has := group(text, m, 1); has {
		h = applyMod(h, mod)
	}
	mi := 0
	if raw, has := group(text, m, 3); has {
		mi, _ = strconv.Atoi(raw)
	}
	if h < 0 || h > 23 || mi < 0 || mi > 59 {
		return 0, 0, 0, false
	}
	return h, mi, m[1], true
}

func makeDateTime(y int, mo int, d int, h int, mi int, loc *time.Location) (time.Time, bool) {
	t := time.Date(y, time.Month(mo), d, h, mi, 0, 0, loc)
	if t.Year() != y || int(t.Month()) != mo || t.Day() != d || t.Hour() != h || t.Minute() != mi {
		return time.Time{}, false
	}
	return t, true
}

// ParseTimePrefix parses a time expression at the start of text.
func ParseTimePrefix(text string, now time.Time) *ParsedTime {
	s := strings.TrimSpace(text)
	if s == "" {
		return nil
	}
	loc := now.Location()

	for _, rp := range repeatPrefixes {
		if strings.HasPrefix(s, rp.prefix) {
			tail := strings.TrimLeftFunc(s[len(rp.prefix):], unicode.IsSpace)
			h, mi, consumed, ok := matchClock(tail)
			if !ok {
				continue
			}
			due, valid := makeDateTime(now.Year(), int(now.Month()), now.Day(), h, mi, loc)
			if !valid {
				continue
			}
			if !due.After(now) {
				due = due.AddDate(0, 0, 1)
			}
			if rp.repeat == "workdays" {
				for due.Weekday() == time.Saturday || due.Weekday() == time.Sunday {
					due = due.AddDate(0, 0, 1)
				}
			}
			return &ParsedTime{Due: due, Repeat: rp.repeat, Rest: strings.TrimSpace(tail[consumed:])}
		}
	}

	if m := relRe.FindStringSubmatchIndex(s); m != nil {
		due := now
		if rawNum, has := group(s, m, 1); has {
			num, _ := strconv.Atoi(rawNum)
			unit, _ := group(s, m, 2)
			switch {
			case strings.HasPrefix(unit, "秒"):
				due = now.Add(time.Duration(num) * time.Second)
			case strings.HasPrefix(unit, "分"):
				due = now.Add(time.Duration(num) * time.Minute)
			case strings.HasPrefix(unit, "小时") || unit == "钟头":
				due = now.Add(time.Duration(num) * time.Hour)
			default:
				due = now.AddDate(0, 0, num)
			}
		} else {
			due = now.Add(30 * time.Minute)
		}
		return &ParsedTime{Due: due, Rest: strings.TrimSpace(s[m[1]:])}
	}

	if m := dateFull.FindStringSubmatchIndex(s); m != nil {
		y, _ := strconv.Atoi(s[m[2]:m[3]])
		mo, _ := strconv.Atoi(s[m[4]:m[5]])
		d, _ := strconv.Atoi(s[m[6]:m[7]])
		restText := s[m[1]:]
		h, mi, consumed, ok := matchClock(restText)
		if !ok {
			return nil
		}
		due, valid := makeDateTime(y, mo, d, h, mi, loc)
		if !valid {
			return nil
		}
		return &ParsedTime{Due: due, Rest: strings.TrimSpace(restText[consumed:])}
	}

	if m := dateMDRe.FindStringSubmatchIndex(s); m != nil {
		restText := s[m[1]:]
		h, mi, consumed, ok := matchClock(restText)
		if !ok {
			return nil
		}
		month, _ := strconv.Atoi(s[m[2]:m[3]])
		dayNum, _ := strconv.Atoi(s[m[4]:m[5]])
		due, valid := makeDateTime(now.Year(), month, dayNum, h, mi, loc)
		if !valid {
			return nil
		}
		if !due.After(now) {
			due, valid = makeDateTime(now.Year()+1, month, dayNum, h, mi, loc)
			if !valid {
				return nil
			}
		}
		return &ParsedTime{Due: due, Rest: strings.TrimSpace(restText[consumed:])}
	}

	if m := dayWordRe.FindStringSubmatchIndex(s); m != nil {
		restText := s[m[1]:]
		h, mi, consumed, ok := matchClock(restText)
		if !ok {
			return nil
		}
		word := s[m[2]:m[3]]
		offset := map[string]int{"今天": 0, "明天": 1, "后天": 2}[word]
		base := now.AddDate(0, 0, offset)
		due, valid := makeDateTime(base.Year(), int(base.Month()), base.Day(), h, mi, loc)
		if !valid {
			return nil
		}
		return &ParsedTime{Due: due, Rest: strings.TrimSpace(restText[consumed:])}
	}

	if h, mi, consumed, ok := matchClock(s); ok {
		due, valid := makeDateTime(now.Year(), int(now.Month()), now.Day(), h, mi, loc)
		if !valid {
			return nil
		}
		if !due.After(now) {
			due = due.AddDate(0, 0, 1)
		}
		return &ParsedTime{Due: due, Rest: strings.TrimSpace(s[consumed:])}
	}

	return nil
}

// MatchUserToken reports whether token matches a member's userid, remark name, or original name.
func MatchUserToken(token string, u store.User) bool {
	key := strings.TrimSpace(strings.TrimLeft(strings.TrimSpace(token), "@"))
	if key == "" {
		return false
	}
	if strings.EqualFold(key, u.UserID) || strings.EqualFold(key, u.DisplayName()) {
		return true
	}
	original := strings.TrimSpace(u.Name)
	return original != "" && strings.EqualFold(key, original)
}

// ResolveUser matches a member by exact userid, remark name, or original name (case-insensitive).
func ResolveUser(token string, users []store.User) (string, string, error) {
	key := strings.TrimSpace(strings.TrimLeft(strings.TrimSpace(token), "@"))
	if key == "" {
		return "", "", &ParseError{Msg: "缺少提醒对象。"}
	}
	type match struct{ uid, name string }
	var matches []match
	for _, u := range users {
		if MatchUserToken(key, u) {
			matches = append(matches, match{u.UserID, u.DisplayName()})
		}
	}
	if len(matches) == 0 {
		known := knownUsersHint(users)
		hint := ""
		if known != "" {
			hint = " 目前可选：" + known
		}
		return "", "", &ParseError{Msg: fmt.Sprintf("找不到成员「%s」。%s", key, hint)}
	}
	if len(matches) > 1 {
		return "", "", &ParseError{Msg: fmt.Sprintf("「%s」匹配到多个成员，请改用 userid 指定。", key)}
	}
	return matches[0].uid, matches[0].name, nil
}

func knownUsersHint(users []store.User) string {
	limit := len(users)
	if limit > 30 {
		limit = 30
	}
	names := make([]string, 0, limit)
	for _, u := range users[:limit] {
		names = append(names, u.DisplayName())
	}
	return strings.Join(names, "、")
}

func splitFirstWord(body string) (string, string) {
	body = strings.TrimSpace(body)
	if body == "" {
		return "", ""
	}
	runes := []rune(body)
	for i, r := range runes {
		if unicode.IsSpace(r) {
			first := string(runes[:i])
			j := i
			for j < len(runes) && unicode.IsSpace(runes[j]) {
				j++
			}
			return first, strings.TrimSpace(string(runes[j:]))
		}
	}
	return body, ""
}

// ParseReminder parses a full reminder instruction (without the leading 提醒 keyword).
func ParseReminder(text, senderUserID, senderName string, users []store.User, now time.Time) (*ReminderCommand, error) {
	body := strings.TrimSpace(text)
	first, remainder := splitFirstWord(body)

	targetUID, targetName := "", ""
	timeText := body

	if first == "我" || first == "自己" || first == "我本人" {
		targetUID, targetName = senderUserID, senderName
		timeText = remainder
	} else if allTargetNames[strings.TrimLeft(first, "@")] {
		targetUID, targetName = "@all", "全员"
		timeText = remainder
	} else {
		matched := strings.HasPrefix(first, "@")
		if !matched {
			for _, u := range users {
				if MatchUserToken(first, u) {
					matched = true
					break
				}
			}
		}
		if matched {
			uid, name, err := ResolveUser(first, users)
			if err != nil {
				return nil, err
			}
			targetUID, targetName = uid, name
			timeText = remainder
		}
	}

	parsed := ParseTimePrefix(timeText, now)
	if parsed != nil {
		if targetUID == "" {
			targetUID, targetName = senderUserID, senderName
		}
		if parsed.Rest == "" {
			return nil, &ParseError{Msg: "缺少提醒内容，例如：提醒 张三 明天 9:00 交房租"}
		}
		return &ReminderCommand{
			TargetUserID: targetUID,
			TargetName:   targetName,
			Due:          parsed.Due,
			Repeat:       parsed.Repeat,
			Content:      parsed.Rest,
		}, nil
	}

	if targetUID != "" && targetUID != senderUserID {
		return nil, &ParseError{Msg: "没识别到时间。支持：明天 9:00 / 今天 18:30 / 12月25日 09:00 / 10分钟后 / 每天 8:00"}
	}
	if targetUID == "" && remainder != "" {
		if p := ParseTimePrefix(remainder, now); p != nil {
			known := knownUsersHint(users)
			hint := ""
			if known != "" {
				hint = " 目前可选：" + known
			}
			return nil, &ParseError{Msg: fmt.Sprintf("找不到成员「%s」。%s", strings.TrimLeft(first, "@"), hint)}
		}
	}
	return nil, &ParseError{Msg: "没看懂这条提醒。格式：提醒 张三 明天 9:00 交房租；发「帮助」查看完整用法。"}
}
