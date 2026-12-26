package weather

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestNextDailyAt(t *testing.T) {
	tz := time.FixedZone("CST", 8*3600)
	got, _ := NextDailyAt(time.Date(2026, 12, 24, 8, 0, 0, 0, tz), "07:30")
	if want := time.Date(2026, 12, 25, 7, 30, 0, 0, tz); !got.Equal(want) {
		t.Fatalf("got=%v want=%v", got, want)
	}
	got, _ = NextDailyAt(time.Date(2026, 12, 24, 8, 0, 0, 0, tz), "09:00")
	if want := time.Date(2026, 12, 24, 9, 0, 0, 0, tz); !got.Equal(want) {
		t.Fatalf("got=%v want=%v", got, want)
	}
	got, _ = NextDailyAt(time.Date(2026, 12, 24, 7, 30, 0, 0, tz), "07:30")
	if want := time.Date(2026, 12, 25, 7, 30, 0, 0, tz); !got.Equal(want) {
		t.Fatalf("exact boundary got=%v", got)
	}
}

type fakeHTTP struct{}

func serveJSON(t *testing.T, data map[string]any) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(data)
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestLookupCityDisplay(t *testing.T) {
	district := serveJSON(t, map[string]any{"code": "200", "location": []any{
		map[string]any{"id": "101010300", "name": "朝阳", "adm2": "北京", "adm1": "北京市"},
	}})
	svc := NewService(nil)
	svc.GeoURL = district.URL
	id, name, err := svc.LookupCity(context.Background(), "k", "朝阳区")
	if err != nil || id != "101010300" || name != "北京·朝阳" {
		t.Fatalf("district id=%q name=%q err=%v", id, name, err)
	}
	city := serveJSON(t, map[string]any{"code": "200", "location": []any{
		map[string]any{"id": "101010100", "name": "北京", "adm2": "北京", "adm1": "北京市"},
	}})
	svc.GeoURL = city.URL
	id, name, err = svc.LookupCity(context.Background(), "k", "北京")
	if err != nil || id != "101010100" || name != "北京（北京市）" {
		t.Fatalf("city id=%q name=%q err=%v", id, name, err)
	}
	notFound := serveJSON(t, map[string]any{"code": "404"})
	svc.GeoURL = notFound.URL
	if _, _, err := svc.LookupCity(context.Background(), "k", "不存在"); err == nil || err.Error() != "找不到城市「不存在」" {
		t.Fatalf("notfound err=%v", err)
	}
	bad := serveJSON(t, map[string]any{"code": "403"})
	svc.GeoURL = bad.URL
	if _, _, err := svc.LookupCity(context.Background(), "k", "北京"); err == nil || err.Error() != "城市查询接口返回 code=403" {
		t.Fatalf("bad code err=%v", err)
	}
}

func TestFetchBundleOptionalFailuresAndMandatoryErrors(t *testing.T) {
	var mu sync.Mutex
	paramsByPath := map[string]map[string]string{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		paramsByPath[r.URL.Path] = map[string]string{"location": r.URL.Query().Get("location"), "type": r.URL.Query().Get("type")}
		mu.Unlock()
		switch r.URL.Path {
		case "/now":
			_ = json.NewEncoder(w).Encode(map[string]any{"code": "200", "now": map[string]any{"text": "霾", "temp": "-1", "feelsLike": "-4"}})
		case "/forecast":
			_ = json.NewEncoder(w).Encode(map[string]any{"code": "200", "daily": []any{map[string]any{"fxDate": "2026-12-24", "textDay": "阴", "tempMin": "-4", "tempMax": "1"}}})
		case "/air":
			_ = json.NewEncoder(w).Encode(map[string]any{"code": "200", "now": map[string]any{"aqi": "104", "category": "轻度污染", "primary": "PM2.5"}})
		case "/indices":
			http.Error(w, "indices timeout", http.StatusInternalServerError)
		case "/warning":
			_ = json.NewEncoder(w).Encode(map[string]any{"code": "200", "warning": []any{
				map[string]any{"typeName": "大风", "level": "蓝色", "status": "active", "endTime": "2026-12-25T16:10+08:00"},
				map[string]any{"typeName": "暴雨", "level": "蓝色", "status": "expired", "endTime": "2026-12-24T08:00+08:00"},
			}})
		}
	}))
	defer server.Close()
	svc := NewService(server.Client())
	svc.NowURL = server.URL + "/now"
	svc.ForecastURL = server.URL + "/forecast"
	svc.AirURL = server.URL + "/air"
	svc.IndicesURL = server.URL + "/indices"
	svc.WarningURL = server.URL + "/warning"
	b, err := svc.FetchBundle(context.Background(), "k", "101010100", "北京")
	if err != nil {
		t.Fatal(err)
	}
	if ToStr(b.Now["temp"]) != "-1" || ToStr(b.Air["aqi"]) != "104" || len(b.Indices) != 0 || len(b.Warnings) != 1 || b.Warnings[0]["typeName"] != "大风" {
		t.Fatalf("bundle=%+v", b)
	}
	mu.Lock()
	idx := paramsByPath["/indices"]
	mu.Unlock()
	if idx["type"] != "0" || idx["location"] != "101010100" {
		t.Fatalf("indices params=%v", idx)
	}

	// 必需接口返回错误码时整体报错
	server2 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/forecast":
			_ = json.NewEncoder(w).Encode(map[string]any{"code": "402", "message": "quota exceeded"})
		case "/now":
			_ = json.NewEncoder(w).Encode(map[string]any{"code": "200", "now": map[string]any{"text": "晴", "temp": "5"}})
		default:
			_ = json.NewEncoder(w).Encode(map[string]any{"code": "200"})
		}
	}))
	defer server2.Close()
	svc2 := NewService(server2.Client())
	svc2.NowURL = server2.URL + "/now"
	svc2.ForecastURL = server2.URL + "/forecast"
	svc2.AirURL = server2.URL + "/air"
	svc2.IndicesURL = server2.URL + "/indices"
	svc2.WarningURL = server2.URL + "/warning"
	_, err = svc2.FetchBundle(context.Background(), "k", "101010100", "北京")
	var we *WeatherError
	if !errors.As(err, &we) || !strings.Contains(err.Error(), "天气预报获取失败：天气预报接口返回 code=402") {
		t.Fatalf("err=%v", err)
	}
	if _, err := svc2.FetchBundle(context.Background(), "", "101010100", "北京"); err == nil || err.Error() != "未配置 QWEATHER_API_KEY" {
		t.Fatalf("empty key err=%v", err)
	}
}
