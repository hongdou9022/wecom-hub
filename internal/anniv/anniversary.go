package anniv

import (
	"fmt"
	"strings"
	"time"

	"github.com/hongdou9022/wecom-hub/internal/store"
)

// KindLabels maps anniversary kinds to Chinese labels.
var KindLabels = map[string]string{
	"anniversary": "纪念日",
	"birthday":    "生日",
	"other":       "其他",
}

var lunarMonths = []string{"正月", "二月", "三月", "四月", "五月", "六月", "七月", "八月", "九月", "十月", "冬月", "腊月"}

var lunarDays = []string{
	"初一", "初二", "初三", "初四", "初五", "初六", "初七", "初八", "初九", "初十",
	"十一", "十二", "十三", "十四", "十五", "十六", "十七", "十八", "十九", "二十",
	"廿一", "廿二", "廿三", "廿四", "廿五", "廿六", "廿七", "廿八", "廿九", "三十",
}

// LunarMDText renders a lunar month/day like "冬月十七" or "闰六月初一".
func LunarMDText(month, day int, isLeap bool) string {
	m := fmt.Sprintf("%d月", month)
	if month >= 1 && month <= 12 {
		m = lunarMonths[month-1]
	}
	d := fmt.Sprintf("%d日", day)
	if day >= 1 && day <= 30 {
		d = lunarDays[day-1]
	}
	prefix := ""
	if isLeap {
		prefix = "闰"
	}
	return prefix + m + d
}

// DateOnly converts a time to a UTC-midnight date using its displayed calendar date.
func DateOnly(t time.Time) time.Time {
	y, m, d := t.Date()
	return time.Date(y, m, d, 0, 0, 0, 0, time.UTC)
}

// ParseDate parses a strict YYYY-MM-DD date into UTC midnight.
func ParseDate(s string) (time.Time, bool) {
	t, err := time.Parse("2006-01-02", strings.TrimSpace(s))
	if err != nil {
		return time.Time{}, false
	}
	return time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, time.UTC), true
}

// Info holds normalized anniversary calendar metadata.
type Info struct {
	Orig         time.Time
	CalendarType string
	LunarYear    int
	LunarMonth   int
	LunarDay     int
	IsLeap       bool
	LunarText    string
}

// GetInfo extracts solar/lunar metadata from a stored anniversary row.
func GetInfo(row store.Anniversary) Info {
	calType := row.CalendarType
	if calType == "" {
		calType = "solar"
	}
	orig, ok := ParseDate(row.Date)
	if !ok {
		orig = DateOnly(time.Now())
	}
	ly, lm, ld := row.LunarYear, row.LunarMonth, row.LunarDay
	isLeap := row.IsLeap
	lunarText := ""
	if calType == "lunar" && lm > 0 && ld > 0 {
		lunarText = "农历" + LunarMDText(lm, ld, isLeap)
		if ly <= 0 {
			if sol, ok := SolarToLunar(orig.Year(), int(orig.Month()), orig.Day()); ok {
				ly = sol.Year
			}
		}
	} else if calType == "lunar" {
		if sol, ok := SolarToLunar(orig.Year(), int(orig.Month()), orig.Day()); ok {
			ly, lm, ld = sol.Year, sol.Month, sol.Day
			isLeap = sol.IsLeap
			lunarText = "农历" + LunarMDText(lm, ld, isLeap)
		} else {
			calType = "solar"
		}
	}
	return Info{
		Orig:         orig,
		CalendarType: calType,
		LunarYear:    ly,
		LunarMonth:   lm,
		LunarDay:     ld,
		IsLeap:       isLeap,
		LunarText:    lunarText,
	}
}

func safeDate(year, month, day int) time.Time {
	if month < 1 || month > 12 || day < 1 || day > 31 {
		return time.Date(year, 2, 28, 0, 0, 0, 0, time.UTC)
	}
	t := time.Date(year, time.Month(month), day, 0, 0, 0, 0, time.UTC)
	if t.Year() != year || int(t.Month()) != month || t.Day() != day {
		return time.Date(year, 2, 28, 0, 0, 0, 0, time.UTC)
	}
	return t
}

// Occurrence returns the next occurrence date and the years count.
func Occurrence(row store.Anniversary, today time.Time) (time.Time, int) {
	today = DateOnly(today)
	info := GetInfo(row)
	orig := info.Orig
	if info.CalendarType == "lunar" && info.LunarMonth > 0 && info.LunarDay > 0 {
		lm, ld, leap := info.LunarMonth, info.LunarDay, info.IsLeap
		baseYear := today.Year()
		if cur, ok := SolarToLunar(today.Year(), int(today.Month()), today.Day()); ok {
			baseYear = cur.Year
		}
		origLunarYear := info.LunarYear
		if origLunarYear == 0 {
			if oi, ok := SolarToLunar(orig.Year(), int(orig.Month()), orig.Day()); ok {
				origLunarYear = oi.Year
			} else {
				origLunarYear = orig.Year()
			}
		}
		for _, y := range []int{baseYear, baseYear + 1, baseYear + 2} {
			if cand, ok := LunarToSolar(y, lm, ld, leap); ok && !cand.Before(today) {
				years := 0
				if y-origLunarYear > 0 {
					years = y - origLunarYear
				}
				return cand, years
			}
		}
		return safeDate(today.Year()+1, int(today.Month()), today.Day()), 0
	}
	cand := safeDate(today.Year(), int(orig.Month()), orig.Day())
	if cand.Before(today) {
		cand = safeDate(today.Year()+1, int(orig.Month()), orig.Day())
	}
	years := cand.Year() - orig.Year()
	if years < 0 {
		years = 0
	}
	return cand, years
}

// View is the JSON view of an anniversary used by H5 and tests.
type View struct {
	ID            int64  `json:"id"`
	Title         string `json:"title"`
	Date          string `json:"date"`
	Kind          string `json:"kind"`
	KindLabel     string `json:"kind_label"`
	Note          string `json:"note"`
	CalendarType  string `json:"calendar_type"`
	LunarText     string `json:"lunar_text"`
	LunarYear     *int   `json:"lunar_year"`
	LunarMonth    *int   `json:"lunar_month"`
	LunarDay      *int   `json:"lunar_day"`
	IsLeap        bool   `json:"is_leap"`
	RemindTime    string `json:"remind_time"`
	RemindEnabled bool   `json:"remind_enabled"`
	Creator       string `json:"creator"`
	CreatorName   string `json:"creator_name"`
	DaysUntil     int    `json:"days_until"`
	NextDate      string `json:"next_date"`
	Years         int    `json:"years"`
	IsToday       bool   `json:"is_today"`
	OccasionText  string `json:"occasion_text"`
	WhenText      string `json:"when_text"`
}

// Payload builds the H5/API view for one anniversary.
func Payload(row store.Anniversary, today time.Time, nameMap map[string]string) *View {
	today = DateOnly(today)
	info := GetInfo(row)
	occ, years := Occurrence(row, today)
	days := int(occ.Sub(today).Hours() / 24)
	kind := row.Kind
	if _, ok := KindLabels[kind]; !ok {
		kind = "anniversary"
	}
	occasion := ""
	if kind == "birthday" {
		if years > 0 {
			occasion = fmt.Sprintf("%d 岁生日", years)
		} else {
			occasion = "生日"
		}
	} else if kind == "anniversary" {
		if years > 0 {
			occasion = fmt.Sprintf("%d 周年", years)
		} else {
			occasion = "纪念日"
		}
	} else if years > 0 {
		occasion = fmt.Sprintf("%d 周年", years)
	}
	when := occasion
	if days == 0 {
		if occasion != "" {
			when = "今天 · " + occasion
		} else {
			when = "就是今天"
		}
	}
	creatorName := row.Creator
	if nameMap != nil {
		if n, ok := nameMap[row.Creator]; ok && n != "" {
			creatorName = n
		}
	}
	remindTime := row.RemindTime
	if remindTime == "" {
		remindTime = "09:00"
	}
	var ly, lm, ld *int
	if info.CalendarType == "lunar" {
		if info.LunarYear > 0 {
			v := info.LunarYear
			ly = &v
		}
		if info.LunarMonth > 0 {
			v := info.LunarMonth
			lm = &v
		}
		if info.LunarDay > 0 {
			v := info.LunarDay
			ld = &v
		}
	}
	return &View{
		ID:            row.ID,
		Title:         row.Title,
		Date:          row.Date,
		Kind:          kind,
		KindLabel:     KindLabels[kind],
		Note:          row.Note,
		CalendarType:  info.CalendarType,
		LunarText:     info.LunarText,
		LunarYear:     ly,
		LunarMonth:    lm,
		LunarDay:      ld,
		IsLeap:        info.IsLeap,
		RemindTime:    remindTime,
		RemindEnabled: row.RemindEnabled,
		Creator:       row.Creator,
		CreatorName:   creatorName,
		DaysUntil:     days,
		NextDate:      occ.Format("2006-01-02"),
		Years:         years,
		IsToday:       days == 0,
		OccasionText:  occasion,
		WhenText:      when,
	}
}

// Message builds the reminder push text for an anniversary.
func Message(row store.Anniversary, today time.Time) string {
	p := Payload(row, today, nil)
	if p == nil {
		return ""
	}
	lines := []string{"🎂 纪念日提醒", "━━━━━━━━━━━━━━", fmt.Sprintf("今天是「%s」", row.Title)}
	dateLine := "📅 " + p.NextDate
	if p.LunarText != "" {
		dateLine += " · " + p.LunarText
	}
	lines = append(lines, dateLine)
	if p.OccasionText != "" {
		icon := "✨"
		if p.Kind == "birthday" {
			icon = "🎈"
		}
		lines = append(lines, fmt.Sprintf("%s %s", icon, p.OccasionText))
	}
	if row.Note != "" {
		lines = append(lines, "💬 "+row.Note)
	}
	lines = append(lines, "━━━━━━━━━━━━━━", "—— 小云助手")
	return strings.Join(lines, "\n")
}
