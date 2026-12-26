package portal

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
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
