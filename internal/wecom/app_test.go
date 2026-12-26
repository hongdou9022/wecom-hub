package wecom

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/hongdou9022/wecom-hub/internal/config"
)

func TestChunkText(t *testing.T) {
	if got := ChunkText("短消息", 1800); len(got) != 1 || got[0] != "短消息" {
		t.Fatalf("short chunk=%v", got)
	}
	line := strings.Repeat("中", 30) + "\n" // 91 bytes incl newline
	text := strings.Repeat(line, 40)       // 3640 bytes
	chunks := ChunkText(text, 1800)
	if len(chunks) < 3 {
		t.Fatalf("chunks=%d", len(chunks))
	}
	var joined strings.Builder
	for _, c := range chunks {
		if len([]byte(c)) > 1800 {
			t.Fatalf("chunk exceeds limit: %d", len([]byte(c)))
		}
		joined.WriteString(c)
	}
	if joined.String() != text {
		t.Fatalf("chunks do not reassemble original")
	}
	// 单行超长也按字节切分
	long := strings.Repeat("a", 4000)
	parts := ChunkText(long, 1800)
	if len(parts) != 3 || len(parts[0]) != 1800 {
		t.Fatalf("long parts=%d", len(parts))
	}
}

func TestSendTextTokenRetryAndPayload(t *testing.T) {
	var tokenCalls, sendCalls int32
	var payloads []map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/gettoken":
			n := atomic.AddInt32(&tokenCalls, 1)
			tok := "tok1"
			if n > 1 {
				tok = "tok2"
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"errcode": 0, "access_token": tok, "expires_in": 7200})
		case "/message/send":
			n := atomic.AddInt32(&sendCalls, 1)
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			payloads = append(payloads, body)
			if n == 1 {
				_ = json.NewEncoder(w).Encode(map[string]any{"errcode": 42001, "errmsg": "access_token expired"})
				return
			}
			if r.URL.Query().Get("access_token") != "tok2" {
				_ = json.NewEncoder(w).Encode(map[string]any{"errcode": 40014, "errmsg": "invalid token"})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"errcode": 0, "errmsg": "ok", "msgid": "m1"})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	cfg := config.LoadFrom(map[string]string{
		"WECOM_CORP_ID": "corp", "WECOM_AGENT_ID": "1000002", "WECOM_AGENT_SECRET": "secret",
	})
	a := NewApp(cfg)
	a.BaseURL = srv.URL
	a.HTTPClient = srv.Client()
	msgids, err := a.SendText(context.Background(), "zhangsan", "hello")
	if err != nil {
		t.Fatal(err)
	}
	if len(msgids) != 1 || msgids[0] != "m1" {
		t.Fatalf("msgids=%v", msgids)
	}
	if atomic.LoadInt32(&tokenCalls) != 2 || atomic.LoadInt32(&sendCalls) != 2 {
		t.Fatalf("tokenCalls=%d sendCalls=%d", tokenCalls, sendCalls)
	}
	p := payloads[0]
	if p["touser"] != "zhangsan" || p["msgtype"] != "text" || p["agentid"].(float64) != 1000002 {
		t.Fatalf("payload=%v", p)
	}
	if txt := p["text"].(map[string]any); txt["content"] != "hello" {
		t.Fatalf("text=%v", txt)
	}

	// 多段：带（i/n）前缀
	atomic.StoreInt32(&sendCalls, 1)
	atomic.StoreInt32(&tokenCalls, 1)
	payloads = nil
	long := strings.Repeat(strings.Repeat("字", 20)+"\n", 40)
	atomic.StoreInt32(&sendCalls, 1)
	atomic.StoreInt32(&tokenCalls, 1)
	msgids, err = a.SendText(context.Background(), "b", long)
	if err != nil || len(msgids) < 2 {
		t.Fatalf("long msgids=%v err=%v", msgids, err)
	}
	first := payloads[0]["text"].(map[string]any)["content"].(string)
	if !strings.HasPrefix(first, "（1/") {
		t.Fatalf("chunk prefix=%q", first[:20])
	}
}

func TestListUsersCacheAndFallback(t *testing.T) {
	var userCalls int32
	var fail int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/gettoken":
			_ = json.NewEncoder(w).Encode(map[string]any{"errcode": 0, "access_token": "tok", "expires_in": 7200})
		case "/user/list":
			atomic.AddInt32(&userCalls, 1)
			if atomic.LoadInt32(&fail) == 1 {
				_ = json.NewEncoder(w).Encode(map[string]any{"errcode": 500, "errmsg": "boom"})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"errcode": 0, "userlist": []any{
				map[string]any{"userid": "a", "name": "甲"},
				map[string]any{"userid": "b", "name": ""},
			}})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	cfg := config.LoadFrom(map[string]string{
		"WECOM_CORP_ID": "corp", "WECOM_AGENT_ID": "1000002", "WECOM_AGENT_SECRET": "secret",
	})
	a := NewApp(cfg)
	a.BaseURL = srv.URL
	a.HTTPClient = srv.Client()
	users, err := a.ListUsers(context.Background(), false)
	if err != nil || len(users) != 2 || users[0].Name != "甲" || users[1].Name != "b" {
		t.Fatalf("users=%+v err=%v", users, err)
	}
	// 缓存命中
	if _, err := a.ListUsers(context.Background(), false); err != nil {
		t.Fatal(err)
	}
	if atomic.LoadInt32(&userCalls) != 1 {
		t.Fatalf("userCalls=%d", userCalls)
	}
	// 强制刷新失败时返回旧缓存
	atomic.StoreInt32(&fail, 1)
	users, err = a.ListUsers(context.Background(), true)
	if err != nil || len(users) != 2 || users[0].UserID != "a" {
		t.Fatalf("fallback users=%+v err=%v", users, err)
	}
	if atomic.LoadInt32(&userCalls) != 2 {
		t.Fatalf("userCalls=%d", userCalls)
	}
}
