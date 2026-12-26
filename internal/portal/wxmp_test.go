package portal

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/hongdou9022/wecom-hub/internal/store"
)

func TestBuildMenuValidation(t *testing.T) {
	s := NewService("appid", "secret", "https://example.test/", "小云助手")
	payload, raw, err := s.BuildMenu()
	if err != nil {
		t.Fatal(err)
	}
	if len(raw) == 0 {
		t.Fatal("empty payload")
	}
	btns := payload["button"].([]any)
	b := btns[0].(map[string]any)
	if len(btns) != 1 || b["type"] != "view" || b["name"] != "小云助手" || b["url"] != "https://example.test/" {
		t.Fatalf("payload=%v", payload)
	}
	if _, _, err := NewService("a", "s", "ftp://bad", "小云助手").BuildMenu(); err == nil {
		t.Fatal("bad scheme should fail")
	}
	if _, _, err := NewService("a", "s", "https://example.test/", "五个字的名称").BuildMenu(); err == nil {
		t.Fatal("long name should fail")
	}
}

func TestBuildMenuThreeItemsWithH5Base(t *testing.T) {
	s := NewService("appid", "secret", "https://example.test/wx/oauth", "小云助手")
	s.H5BaseURL = "https://h5.example.test"
	payload, _, err := s.BuildMenu()
	if err != nil {
		t.Fatal(err)
	}
	btns := payload["button"].([]any)
	if len(btns) != 3 {
		t.Fatalf("buttons=%v", btns)
	}
	b0 := btns[0].(map[string]any)
	b1 := btns[1].(map[string]any)
	b2 := btns[2].(map[string]any)
	if b0["type"] != "view" || b0["name"] != "小云助手" || b0["url"] != "https://example.test/wx/oauth" {
		t.Fatalf("b0=%v", b0)
	}
	if b1["type"] != "click" || b1["name"] != "今日简报" || b1["key"] != "TODAY_BRIEF" {
		t.Fatalf("b1=%v", b1)
	}
	wantBind := "https://h5.example.test/wx/oauth?next=" + url.QueryEscape("/?view=settings&tab=wx")
	if b2["type"] != "view" || b2["name"] != "我的绑定" || b2["url"] != wantBind {
		t.Fatalf("b2=%v want=%s", b2, wantBind)
	}
}

func TestSyncMenuAndSignatureSkipAndTokenRetry(t *testing.T) {
	st, err := store.Open(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	var tokenCalls, menuCalls int32
	var lastBody string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/cgi-bin/token":
			atomic.AddInt32(&tokenCalls, 1)
			_ = json.NewEncoder(w).Encode(map[string]any{"access_token": "tok", "expires_in": 7200})
		case "/cgi-bin/menu/create":
			n := atomic.AddInt32(&menuCalls, 1)
			raw := make([]byte, r.ContentLength)
			_, _ = r.Body.Read(raw)
			lastBody = string(raw)
			if n == 1 {
				_ = json.NewEncoder(w).Encode(map[string]any{"errcode": 40001, "errmsg": "invalid credential"})
				return
			}
			if r.URL.Query().Get("access_token") != "tok" {
				_ = json.NewEncoder(w).Encode(map[string]any{"errcode": 40001})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"errcode": 0, "errmsg": "ok"})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	s := NewService("appid", "secret", "https://example.test/", "小云助手")
	s.BaseURL = srv.URL
	s.HTTP = srv.Client()
	ctx := context.Background()
	if err := s.SyncMenu(ctx, st, false); err != nil {
		t.Fatal(err)
	}
	if atomic.LoadInt32(&tokenCalls) != 2 || atomic.LoadInt32(&menuCalls) != 2 {
		t.Fatalf("tokenCalls=%d menuCalls=%d", tokenCalls, menuCalls)
	}
	if !strings.Contains(lastBody, `"view"`) || !strings.Contains(lastBody, `"url":"https://example.test/"`) {
		t.Fatalf("menu body=%s", lastBody)
	}
	if sig, ok := st.GetSetting(menuSigKey); !ok || sig == "" {
		t.Fatal("menu signature not saved")
	}
	// 签名未变：跳过所有 API 调用
	if err := s.SyncMenu(ctx, st, false); err != nil {
		t.Fatal(err)
	}
	if atomic.LoadInt32(&tokenCalls) != 2 || atomic.LoadInt32(&menuCalls) != 2 {
		t.Fatalf("unchanged menu should skip API calls")
	}
	// force=true 强制同步
	if err := s.SyncMenu(ctx, st, true); err != nil {
		t.Fatal(err)
	}
	if atomic.LoadInt32(&menuCalls) != 3 {
		t.Fatalf("force should call menu create, got %d", menuCalls)
	}
	// 不完整配置直接返回 nil
	if err := NewService("a", "", "https://x.test", "name").SyncMenu(ctx, st, false); err != nil {
		t.Fatal(err)
	}
}

func TestAuthorizeURLAndExchangeCode(t *testing.T) {
	s := NewService("appid", "secret", "https://example.test/wx/oauth", "小云助手")
	u := s.AuthorizeURL("https://example.test/wx/callback", "abc123")
	for _, want := range []string{
		"https://open.weixin.qq.com/connect/oauth2/authorize?",
		"appid=appid",
		"redirect_uri=https%3A%2F%2Fexample.test%2Fwx%2Fcallback",
		"response_type=code",
		"scope=snsapi_base",
		"state=abc123",
		"#wechat_redirect",
	} {
		if !strings.Contains(u, want) {
			t.Fatalf("authorize url missing %q: %s", want, u)
		}
	}

	var lastQuery string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/sns/oauth2/access_token" {
			http.NotFound(w, r)
			return
		}
		lastQuery = r.URL.RawQuery
		switch r.URL.Query().Get("code") {
		case "good":
			_ = json.NewEncoder(w).Encode(map[string]any{"access_token": "at", "expires_in": 7200, "openid": "o-123", "scope": "snsapi_base"})
		case "bad":
			_ = json.NewEncoder(w).Encode(map[string]any{"errcode": 40029, "errmsg": "invalid code"})
		default:
			_ = json.NewEncoder(w).Encode(map[string]any{"access_token": "at"})
		}
	}))
	defer srv.Close()
	s.BaseURL = srv.URL
	s.HTTP = srv.Client()
	ctx := context.Background()
	openid, err := s.ExchangeCode(ctx, "good")
	if err != nil || openid != "o-123" {
		t.Fatalf("openid=%q err=%v", openid, err)
	}
	if !strings.Contains(lastQuery, "appid=appid") || !strings.Contains(lastQuery, "secret=secret") || !strings.Contains(lastQuery, "grant_type=authorization_code") {
		t.Fatalf("query=%s", lastQuery)
	}
	if _, err := s.ExchangeCode(ctx, "bad"); err == nil || !strings.Contains(err.Error(), "errcode=40029") {
		t.Fatalf("bad code err=%v", err)
	}
	if _, err := s.ExchangeCode(ctx, "missing"); err == nil || !strings.Contains(err.Error(), "缺少 openid") {
		t.Fatalf("missing openid err=%v", err)
	}
	if _, err := s.ExchangeCode(ctx, ""); err == nil {
		t.Fatal("empty code should fail")
	}
}
