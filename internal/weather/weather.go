package weather

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
)

// WeatherError is a QWeather API or formatting error.
type WeatherError struct{ Msg string }

func (e *WeatherError) Error() string { return e.Msg }

func werr(format string, args ...any) error {
	return &WeatherError{Msg: fmt.Sprintf(format, args...)}
}

const (
	DefaultGeoURL      = "https://geoapi.qweather.com/v2/city/lookup"
	DefaultNowURL      = "https://devapi.qweather.com/v7/weather/now"
	DefaultForecastURL = "https://devapi.qweather.com/v7/weather/3d"
	DefaultAirURL      = "https://devapi.qweather.com/v7/air/now"
	DefaultIndicesURL  = "https://devapi.qweather.com/v7/indices/1d"
	DefaultWarningURL  = "https://devapi.qweather.com/v7/warning/now"
)

// Service calls QWeather APIs. URL fields are overridable in tests.
type Service struct {
	HTTP        *http.Client
	GeoURL      string
	NowURL      string
	ForecastURL string
	AirURL      string
	IndicesURL  string
	WarningURL  string
}

// NewService creates a Service with default endpoints.
func NewService(client *http.Client) *Service {
	if client == nil {
		client = &http.Client{Timeout: 25 * time.Second}
	}
	return &Service{
		HTTP:        client,
		GeoURL:      DefaultGeoURL,
		NowURL:      DefaultNowURL,
		ForecastURL: DefaultForecastURL,
		AirURL:      DefaultAirURL,
		IndicesURL:  DefaultIndicesURL,
		WarningURL:  DefaultWarningURL,
	}
}

// Bundle is one city's weather data. Air/Indices/Warnings may be empty when optional APIs failed.
type Bundle struct {
	Now      map[string]any
	Daily    []map[string]any
	Air      map[string]any
	Indices  []map[string]any
	Warnings []map[string]any
}

func toStr(v any) string {
	switch x := v.(type) {
	case nil:
		return ""
	case string:
		return x
	case float64:
		if x == float64(int64(x)) {
			return strconv.FormatInt(int64(x), 10)
		}
		return strconv.FormatFloat(x, 'f', -1, 64)
	case json.Number:
		return x.String()
	case int:
		return strconv.Itoa(x)
	case int64:
		return strconv.FormatInt(x, 10)
	case bool:
		if x {
			return "True"
		}
		return "False"
	default:
		return fmt.Sprint(x)
	}
}

func strField(m map[string]any, key string) string {
	if m == nil {
		return ""
	}
	return strings.TrimSpace(toStr(m[key]))
}

func mapSlice(v any) []map[string]any {
	arr, ok := v.([]any)
	if !ok {
		if typed, ok2 := v.([]map[string]any); ok2 {
			return typed
		}
		return nil
	}
	out := make([]map[string]any, 0, len(arr))
	for _, item := range arr {
		if m, ok := item.(map[string]any); ok {
			out = append(out, m)
		}
	}
	return out
}

func asMap(v any) map[string]any {
	m, _ := v.(map[string]any)
	return m
}

func checkCode(data map[string]any, what string) error {
	code := toStr(data["code"])
	if code != "200" {
		return werr("%s接口返回 code=%s", what, code)
	}
	return nil
}

func (s *Service) getJSON(ctx context.Context, endpoint string, params url.Values, what string) (map[string]any, error) {
	reqCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	u := endpoint
	if enc := params.Encode(); enc != "" {
		u += "?" + enc
	}
	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, u, nil)
	if err != nil {
		return nil, werr("%s接口请求失败：%v", what, err)
	}
	req.Header.Set("User-Agent", "wecom-hub/1.0")
	resp, err := s.HTTP.Do(req)
	if err != nil {
		return nil, werr("%s接口请求失败：%v", what, err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, werr("%s接口请求失败：%v", what, err)
	}
	var data map[string]any
	if err := json.Unmarshal(body, &data); err != nil {
		return nil, werr("%s接口请求失败：%v", what, err)
	}
	if data == nil {
		data = map[string]any{}
	}
	if err := checkCode(data, what); err != nil {
		return nil, err
	}
	return data, nil
}

// LookupCity queries a city by name or city id and returns (id, display name).
func (s *Service) LookupCity(ctx context.Context, apiKey, keyword string) (string, string, error) {
	keyword = strings.TrimSpace(keyword)
	if keyword == "" {
		return "", "", werr("城市不能为空")
	}
	params := url.Values{}
	params.Set("location", keyword)
	params.Set("key", apiKey)
	params.Set("number", "1")
	params.Set("lang", "zh")
	data, err := s.getRaw(ctx, s.GeoURL, params, "城市查询")
	if err != nil {
		return "", "", werr("城市查询失败：%v", err)
	}
	if toStr(data["code"]) == "404" {
		return "", "", werr("找不到城市「%s」", keyword)
	}
	if err := checkCode(data, "城市查询"); err != nil {
		return "", "", err
	}
	locs := mapSlice(data["location"])
	if len(locs) == 0 {
		return "", "", werr("找不到城市「%s」", keyword)
	}
	loc := locs[0]
	cityID := strField(loc, "id")
	name := strField(loc, "name")
	if name == "" {
		name = keyword
	}
	adm2 := strField(loc, "adm2")
	adm1 := strField(loc, "adm1")
	display := name
	if adm2 != "" && adm2 != name {
		display = adm2 + "·" + name
	} else if adm1 != "" && adm1 != name {
		display = name + "（" + adm1 + "）"
	}
	if cityID == "" {
		return "", "", werr("城市查询结果缺少城市ID")
	}
	return cityID, display, nil
}

// getRaw is used by LookupCity where code must be checked after the 404 special case.
func (s *Service) getRaw(ctx context.Context, endpoint string, params url.Values, what string) (map[string]any, error) {
	reqCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	u := endpoint
	if enc := params.Encode(); enc != "" {
		u += "?" + enc
	}
	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, u, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "wecom-hub/1.0")
	resp, err := s.HTTP.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, err
	}
	var data map[string]any
	if err := json.Unmarshal(body, &data); err != nil {
		return nil, err
	}
	if data == nil {
		data = map[string]any{}
	}
	return data, nil
}

// FetchBundle fetches one city's weather; now/forecast are mandatory, optional APIs are skipped on failure.
func (s *Service) FetchBundle(ctx context.Context, apiKey, cityID, cityName string) (Bundle, error) {
	if strings.TrimSpace(apiKey) == "" {
		return Bundle{}, werr("未配置 QWEATHER_API_KEY")
	}
	base := url.Values{}
	base.Set("location", cityID)
	base.Set("key", apiKey)
	base.Set("lang", "zh")
	paramsWith := func(extra map[string]string) url.Values {
		v := url.Values{}
		for k, vals := range base {
			v[k] = append([]string(nil), vals...)
		}
		for k, val := range extra {
			v.Set(k, val)
		}
		return v
	}

	var wg sync.WaitGroup
	var nowData, dailyData map[string]any
	var nowErr, dailyErr error
	var airData, idxData, warnData map[string]any

	wg.Add(5)
	go func() {
		defer wg.Done()
		nowData, nowErr = s.getJSON(ctx, s.NowURL, paramsWith(nil), "实时天气")
	}()
	go func() {
		defer wg.Done()
		dailyData, dailyErr = s.getJSON(ctx, s.ForecastURL, paramsWith(nil), "天气预报")
	}()
	go func() {
		defer wg.Done()
		d, err := s.getJSON(ctx, s.AirURL, paramsWith(nil), "空气质量")
		if err != nil {
			log.Printf("[weather] 获取空气质量失败（%s），已跳过：%v", cityName, err)
			return
		}
		airData = d
	}()
	go func() {
		defer wg.Done()
		d, err := s.getJSON(ctx, s.IndicesURL, paramsWith(map[string]string{"type": "0"}), "生活指数")
		if err != nil {
			log.Printf("[weather] 获取生活指数失败（%s），已跳过：%v", cityName, err)
			return
		}
		idxData = d
	}()
	go func() {
		defer wg.Done()
		d, err := s.getJSON(ctx, s.WarningURL, paramsWith(nil), "气象预警")
		if err != nil {
			log.Printf("[weather] 获取气象预警失败（%s），已跳过：%v", cityName, err)
			return
		}
		warnData = d
	}()
	wg.Wait()

	if nowErr != nil {
		return Bundle{}, werr("实时天气获取失败：%v", nowErr)
	}
	if dailyErr != nil {
		return Bundle{}, werr("天气预报获取失败：%v", dailyErr)
	}
	now := asMap(nowData["now"])
	days := mapSlice(dailyData["daily"])
	if len(now) == 0 || len(days) == 0 {
		return Bundle{}, werr("天气接口返回数据为空")
	}
	warnings := make([]map[string]any, 0)
	for _, item := range mapSlice(warnData["warning"]) {
		status := strings.ToLower(strField(item, "status"))
		if status == "" || status == "active" {
			warnings = append(warnings, item)
		}
	}
	return Bundle{
		Now:      now,
		Daily:    days,
		Air:      asMap(airData["now"]),
		Indices:  mapSlice(idxData["daily"]),
		Warnings: warnings,
	}, nil
}

// NextDailyAt returns the next time strictly after now matching HH:MM.
func NextDailyAt(now time.Time, hhmm string) (time.Time, error) {
	parts := strings.Split(strings.TrimSpace(hhmm), ":")
	if len(parts) < 2 {
		return time.Time{}, werr("时间格式应为 HH:MM，例如 07:30")
	}
	h, err1 := strconv.Atoi(parts[0])
	m, err2 := strconv.Atoi(parts[1])
	if err1 != nil || err2 != nil || h < 0 || h > 23 || m < 0 || m > 59 {
		return time.Time{}, werr("时间格式应为 HH:MM，例如 07:30")
	}
	target := time.Date(now.Year(), now.Month(), now.Day(), h, m, 0, 0, now.Location())
	if !target.After(now) {
		target = target.AddDate(0, 0, 1)
	}
	return target, nil
}

// String helpers shared with hub formatting.
func ToStr(v any) string                           { return toStr(v) }
func StrField(m map[string]any, key string) string { return strField(m, key) }
func MapSlice(v any) []map[string]any              { return mapSlice(v) }
func AsMap(v any) map[string]any                   { return asMap(v) }
