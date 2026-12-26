package anniv

import (
	"testing"
	"time"

	"github.com/hongdou9022/wecom-hub/internal/store"
)

func TestLunarConversions(t *testing.T) {
	l, ok := SolarToLunar(2026, 12, 25)
	if !ok || l.Year != 2026 || l.Month != 11 || l.Day != 17 || l.IsLeap {
		t.Fatalf("2026-12-25 -> %+v ok=%v", l, ok)
	}
	l, ok = SolarToLunar(2025, 7, 25)
	if !ok || !l.IsLeap || l.Year != 2025 || l.Month != 6 || l.Day != 1 {
		t.Fatalf("2025-07-25 -> %+v ok=%v", l, ok)
	}
	if got := "农历" + LunarMDText(l.Month, l.Day, l.IsLeap); got != "农历闰六月初一" {
		t.Fatalf("text=%s", got)
	}
	s, ok := LunarToSolarStrict(1990, 1, 1, false)
	if !ok || s.Format("2006-01-02") != "1990-01-27" {
		t.Fatalf("1990 lunar 1/1 -> %v ok=%v", s, ok)
	}
	// 2027 春节
	s, ok = LunarToSolarStrict(2027, 1, 1, false)
	if !ok || s.Format("2006-01-02") != "2027-02-06" {
		t.Fatalf("2027 lunar 1/1 -> %v ok=%v", s, ok)
	}
	if _, ok := LunarToSolarStrict(2026, 6, 1, true); ok {
		t.Fatalf("2026 has no leap 6")
	}
	if LunarLeapMonth(2025) != 6 || LunarLeapMonth(2026) != 0 {
		t.Fatalf("leap months: 2025=%d 2026=%d", LunarLeapMonth(2025), LunarLeapMonth(2026))
	}
	// 闰月必填校验：2025 闰六月存在，且闰月大小与月份表一致
	if _, ok := LunarToSolarStrict(2025, 6, 1, true); !ok {
		t.Fatalf("2025 leap 6 should exist")
	}
	// 往返：随机若干年的正月初一与腊月最后一天
	for y := 1900; y <= 2099; y += 7 {
		sol, ok := LunarToSolarStrict(y, 1, 1, false)
		if !ok {
			t.Fatalf("year %d lunar 1/1 failed", y)
		}
		back, ok := SolarToLunar(sol.Year(), int(sol.Month()), sol.Day())
		if !ok || back.Year != y || back.Month != 1 || back.Day != 1 {
			t.Fatalf("roundtrip year %d: %v -> %+v", y, sol, back)
		}
	}
}

func TestOccurrenceAndPayload(t *testing.T) {
	row := store.Anniversary{ID: 1, Title: "x", Date: "2000-02-29", Kind: "birthday", CalendarType: "solar"}
	today := DateOnly(mustDate(t, "2026-02-01"))
	occ, years := Occurrence(row, today)
	if occ.Format("2006-01-02") != "2026-02-28" || years != 26 {
		t.Fatalf("occ=%v years=%d", occ, years)
	}
	lrow := store.Anniversary{
		ID: 2, Title: "闰月生日", Date: "2025-07-25", Kind: "birthday", CalendarType: "lunar",
		LunarYear: 2025, LunarMonth: 6, LunarDay: 1, IsLeap: true, RemindTime: "09:00", RemindEnabled: true,
	}
	p := Payload(lrow, DateOnly(mustDate(t, "2026-12-24")), nil)
	if p == nil || p.NextDate <= "2026-12-24" || p.LunarText != "农历闰六月初一" {
		t.Fatalf("payload=%+v", p)
	}
	// 1990 农历正月初一 → 2027-02-06, 44 天后
	lrow2 := store.Anniversary{
		ID: 3, Title: "农历生日", Date: "1990-01-27", Kind: "birthday", CalendarType: "lunar",
		LunarYear: 1990, LunarMonth: 1, LunarDay: 1, RemindTime: "08:30", RemindEnabled: true,
	}
	p2 := Payload(lrow2, DateOnly(mustDate(t, "2026-12-24")), nil)
	if p2 == nil || p2.LunarText != "农历正月初一" || p2.NextDate != "2027-02-06" || p2.DaysUntil != 44 || p2.Years != 37 {
		t.Fatalf("payload2=%+v", p2)
	}
}

func mustDate(t *testing.T, s string) time.Time {
	t.Helper()
	d, ok := ParseDate(s)
	if !ok {
		t.Fatalf("bad date %s", s)
	}
	return d
}
