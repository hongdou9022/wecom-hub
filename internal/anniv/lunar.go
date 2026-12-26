package anniv

import "time"

// lunarInfo is the 1900–2099 lunar year table ported from lunardate's YEAR_INFOS.
var lunarInfo = [200]int{
	19416, 19168, 42352, 21717, 53856, 55632, 91476, 22176, 39632, 21970,
	19168, 42422, 42192, 53840, 119381, 46400, 54944, 44450, 38320, 84343,
	18800, 42160, 46261, 27216, 27968, 109396, 11104, 38256, 21234, 18800,
	25958, 54432, 59984, 92821, 23248, 11104, 100067, 37600, 116951, 51536,
	54432, 120998, 46416, 22176, 107956, 9680, 37584, 53938, 43344, 46423,
	27808, 46416, 86869, 19872, 42416, 83315, 21168, 43432, 59728, 27296,
	44710, 43856, 19296, 43748, 42352, 21088, 62051, 55632, 23383, 22176,
	38608, 19925, 19152, 42192, 54484, 53840, 54616, 46400, 46752, 103846,
	38320, 18864, 43380, 42160, 45690, 27216, 27968, 44870, 43872, 38256,
	19189, 18800, 25776, 29859, 59984, 27480, 23232, 43872, 38613, 37600,
	51552, 55636, 54432, 55888, 30034, 22176, 43959, 9680, 37584, 51893,
	43344, 46240, 47780, 44368, 21977, 19360, 42416, 86390, 21168, 43312,
	31060, 27296, 44368, 23378, 19296, 42726, 42208, 53856, 60005, 54576,
	23200, 30371, 38608, 19195, 19152, 42192, 118966, 53840, 54560, 56645,
	46496, 22224, 21938, 18864, 42359, 42160, 43600, 111189, 27936, 44448,
	84835, 37744, 18936, 18800, 25776, 92326, 59984, 27296, 108228, 43744,
	37600, 53987, 51552, 54615, 54432, 55888, 23893, 22176, 42704, 21972,
	21200, 43448, 43344, 46240, 46758, 44368, 21920, 43940, 42416, 21168,
	45683, 26928, 29495, 27296, 44368, 84821, 19296, 42352, 21732, 53600,
	59752, 54560, 55968, 92838, 22224, 19168, 43476, 41680, 53584, 62034,
}

var lunarEpoch = time.Date(1900, 1, 31, 0, 0, 0, 0, time.UTC)

// Lunar is a lunar calendar date.
type Lunar struct {
	Year   int
	Month  int
	Day    int
	IsLeap bool
}

func yearInfo(year int) (int, bool) {
	if year < 1900 || year >= 1900+len(lunarInfo) {
		return 0, false
	}
	return lunarInfo[year-1900], true
}

// LunarLeapMonth returns the leap month (1–12) of a lunar year, or 0 if none.
func LunarLeapMonth(year int) int {
	info, ok := yearInfo(year)
	if !ok {
		return 0
	}
	return leapMonthOf(info)
}

func leapMonthOf(info int) int {
	m := info % 16
	if m >= 1 && m <= 12 {
		return m
	}
	return 0
}

type lunarMonth struct {
	month  int
	days   int
	isLeap bool
}

func enumMonths(info int) []lunarMonth {
	leap := leapMonthOf(info)
	out := make([]lunarMonth, 0, 13)
	for m := 1; m <= 12; m++ {
		days := (info>>(16-m))%2 + 29
		out = append(out, lunarMonth{month: m, days: days})
		if leap != 0 && m == leap {
			leapDays := (info>>16)%2 + 29
			out = append(out, lunarMonth{month: leap, days: leapDays, isLeap: true})
		}
	}
	return out
}

func yearDays(info int) int {
	res := 29 * 12
	leap := 0
	if info%16 != 0 {
		leap = 1
		res += 29
	}
	v := info / 16
	for i := 0; i < 12+leap; i++ {
		if v%2 == 1 {
			res++
		}
		v /= 2
	}
	return res
}

func solarDayNumber(y, m, d int) (int64, bool) {
	t := time.Date(y, time.Month(m), d, 0, 0, 0, 0, time.UTC)
	if t.Year() != y || int(t.Month()) != m || t.Day() != d {
		return 0, false
	}
	return int64(t.Sub(lunarEpoch).Hours() / 24), true
}

// SolarToLunar converts a solar date to a lunar date.
func SolarToLunar(y, m, d int) (Lunar, bool) {
	offset, ok := solarDayNumber(y, m, d)
	if !ok {
		return Lunar{}, false
	}
	if offset < 0 {
		return Lunar{}, false
	}
	for idx := 0; idx < len(lunarInfo); idx++ {
		yd := int64(yearDays(lunarInfo[idx]))
		if offset < yd {
			info := lunarInfo[idx]
			rest := int(offset)
			for _, lm := range enumMonths(info) {
				if rest < lm.days {
					return Lunar{Year: 1900 + idx, Month: lm.month, Day: rest + 1, IsLeap: lm.isLeap}, true
				}
				rest -= lm.days
			}
			return Lunar{}, false
		}
		offset -= yd
	}
	return Lunar{}, false
}

// LunarToSolarStrict validates year/month/day/leap and converts to a UTC-midnight date.
func LunarToSolarStrict(year, month, day int, isLeap bool) (time.Time, bool) {
	info, ok := yearInfo(year)
	if !ok || month < 1 || month > 12 || day < 1 || day > 30 {
		return time.Time{}, false
	}
	leap := leapMonthOf(info)
	if isLeap && leap != month {
		return time.Time{}, false
	}
	offset := 0
	for y := 1900; y < year; y++ {
		offset += yearDays(lunarInfo[y-1900])
	}
	for _, lm := range enumMonths(info) {
		if lm.month == month && lm.isLeap == isLeap {
			if day > lm.days {
				return time.Time{}, false
			}
			return lunarEpoch.AddDate(0, 0, offset+day-1), true
		}
		offset += lm.days
	}
	return time.Time{}, false
}

// LunarToSolar converts with lenient fallback (leap→normal month, 30→29).
func LunarToSolar(year, month, day int, isLeap bool) (time.Time, bool) {
	type attempt struct {
		leap bool
		day  int
	}
	attempts := []attempt{{isLeap, day}, {false, day}}
	if day == 30 {
		attempts = append(attempts, attempt{isLeap, 29}, attempt{false, 29})
	}
	seen := map[attempt]bool{}
	for _, a := range attempts {
		if seen[a] {
			continue
		}
		seen[a] = true
		if t, ok := LunarToSolarStrict(year, month, a.day, a.leap); ok {
			return t, true
		}
	}
	return time.Time{}, false
}
