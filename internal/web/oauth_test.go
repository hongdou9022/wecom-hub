package web_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/hongdou9022/wecom-hub/internal/auth"
)

func (e *env) noRedirectClient() *http.Client {
	return &http.Client{
		Jar: e.client.Jar,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
}

func (e *env) getNoRedirect(path string) *http.Response {
	e.t.Helper()
	resp, err := e.noRedirectClient().Get(e.srv.URL + path)
	if err != nil {
		e.t.Fatal(err)
	}
	defer resp.Body.Close()
	return resp
}

func mockWXExchange(t *testing.T, e *env) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/sns/oauth2/access_token" {
			http.NotFound(w, r)
			return
		}
		switch r.URL.Query().Get("code") {
		case "code-a":
			_ = json.NewEncoder(w).Encode(map[string]any{"access_token": "at", "expires_in": 7200, "openid": "openid-a", "scope": "snsapi_base"})
		case "code-b":
			_ = json.NewEncoder(w).Encode(map[string]any{"access_token": "at", "expires_in": 7200, "openid": "openid-b", "scope": "snsapi_base"})
		default:
			_ = json.NewEncoder(w).Encode(map[string]any{"errcode": 40029, "errmsg": "invalid code"})
		}
	}))
	t.Cleanup(srv.Close)
	e.ws.WXMP.BaseURL = srv.URL
	e.ws.WXMP.HTTP = srv.Client()
	return srv
}

func (e *env) startOAuth(next string) (state string, location string) {
	e.t.Helper()
	path := "/wx/oauth"
	if next != "" {
		q := url.Values{}
		q.Set("next", next)
		path += "?" + q.Encode()
	}
	resp := e.getNoRedirect(path)
	if resp.StatusCode != http.StatusFound {
		e.t.Fatalf("GET /wx/oauth status=%d", resp.StatusCode)
	}
	loc := resp.Header.Get("Location")
	if !strings.HasPrefix(loc, "https://open.weixin.qq.com/connect/oauth2/authorize?") || !strings.HasSuffix(loc, "#wechat_redirect") {
		e.t.Fatalf("unexpected authorize location: %s", loc)
	}
	rawQuery := strings.TrimSuffix(strings.TrimPrefix(loc, "https://open.weixin.qq.com/connect/oauth2/authorize?"), "#wechat_redirect")
	q, err := url.ParseQuery(rawQuery)
	if err != nil {
		e.t.Fatal(err)
	}
	if q.Get("appid") != "wxapp" || q.Get("scope") != "snsapi_base" || q.Get("response_type") != "code" {
		e.t.Fatalf("unexpected authorize query: %s", rawQuery)
	}
	if q.Get("redirect_uri") != e.cfg.H5BaseURL+"/wx/callback" {
		e.t.Fatalf("redirect_uri=%q", q.Get("redirect_uri"))
	}
	state = q.Get("state")
	if state == "" {
		e.t.Fatal("empty state")
	}
	return state, loc
}

func (e *env) wxCallback(state, code string) string {
	e.t.Helper()
	q := url.Values{}
	q.Set("state", state)
	q.Set("code", code)
	resp := e.getNoRedirect("/wx/callback?" + q.Encode())
	if resp.StatusCode != http.StatusFound {
		e.t.Fatalf("GET /wx/callback status=%d", resp.StatusCode)
	}
	return resp.Header.Get("Location")
}

func TestWeChatOAuthAutoLoginFlow(t *testing.T) {
	e := newEnv(t)
	mockWXExchange(t, e)
	hash, salt := auth.HashPIN("123456", "")
	if !e.st.SetH5PIN("a", hash, salt) {
		t.Fatal("set PIN failed")
	}

	// 1) 首次从微信打开：未绑定 → 回调带 wx_bind=1 并种短期绑定 Cookie
	state, _ := e.startOAuth("")
	loc := e.wxCallback(state, "code-a")
	if loc != "/?wx_bind=1" {
		t.Fatalf("first callback location=%q", loc)
	}
	if _, ok := e.st.LookupWXUser("openid-a"); ok {
		t.Fatal("should not be bound before PIN login")
	}

	// 2) 在登录页输入个人登录码 → 登录成功同时绑定 openid
	code, data, raw, _ := e.do(http.MethodPost, "/h5/api/login", map[string]any{"userid": "a", "pin": "123456"})
	if code != http.StatusOK || data["ok"] != true {
		t.Fatalf("login status=%d raw=%s", code, raw)
	}
	if uid, ok := e.st.LookupWXUser("openid-a"); !ok || uid != "a" {
		t.Fatalf("binding after login=%q,%v", uid, ok)
	}

	// 3) 清掉 Cookie 模拟下次从微信菜单进入：自动登录成功并回到首页
	e.clearCookies()
	state, _ = e.startOAuth("")
	loc = e.wxCallback(state, "code-a")
	if loc != "/" {
		t.Fatalf("auto-login callback location=%q", loc)
	}
	code, data, raw, _ = e.do(http.MethodGet, "/h5/api/session", nil)
	if code != http.StatusOK || data["ok"] != true {
		t.Fatalf("session after auto-login status=%d raw=%s", code, raw)
	}
	user, _ := data["user"].(map[string]any)
	if user["userid"] != "a" {
		t.Fatalf("auto-login user=%v", data["user"])
	}

	// 4) 管理端成员列表显示绑定状态；解绑后不再自动登录
	code, data, raw, _ = e.do(http.MethodGet, "/h5/api/admin/users", nil)
	if code != http.StatusOK {
		t.Fatalf("admin users status=%d raw=%s", code, raw)
	}
	users, _ := data["users"].([]any)
	boundSeen := false
	for _, it := range users {
		u := it.(map[string]any)
		if u["userid"] == "a" && u["wx_bound"] == true {
			boundSeen = true
		}
		if u["userid"] == "b" && u["wx_bound"] == true {
			t.Fatal("user b should not be bound")
		}
	}
	if !boundSeen {
		t.Fatalf("admin users missing wx_bound: %s", raw)
	}
	code, data, raw, _ = e.do(http.MethodPost, "/h5/api/admin/users/a/wx/unbind", map[string]any{})
	if code != http.StatusOK || data["unbound"] != true {
		t.Fatalf("unbind status=%d raw=%s", code, raw)
	}
	if _, ok := e.st.LookupWXUser("openid-a"); ok {
		t.Fatal("binding should be removed")
	}
	e.clearCookies()
	state, _ = e.startOAuth("")
	loc = e.wxCallback(state, "code-a")
	if loc != "/?wx_bind=1" {
		t.Fatalf("callback after unbind location=%q", loc)
	}
}

func TestWeChatOAuthBindFromExistingSessionAndErrors(t *testing.T) {
	e := newEnv(t)
	mockWXExchange(t, e)
	hash, salt := auth.HashPIN("123456", "")
	if !e.st.SetH5PIN("b", hash, salt) {
		t.Fatal("set PIN failed")
	}
	// 已通过登录码登录（非管理员 b），随后微信授权未绑定的 openid → 直接绑定到当前登录成员
	code, _, raw, _ := e.do(http.MethodPost, "/h5/api/login", map[string]any{"userid": "b", "pin": "123456"})
	if code != http.StatusOK {
		t.Fatalf("login status=%d raw=%s", code, raw)
	}
	state, _ := e.startOAuth("")
	loc := e.wxCallback(state, "code-b")
	if loc != "/" {
		t.Fatalf("bind-from-session location=%q", loc)
	}
	if uid, ok := e.st.LookupWXUser("openid-b"); !ok || uid != "b" {
		t.Fatalf("binding=%q,%v", uid, ok)
	}
	// 非管理员不能解绑
	code, _, raw, _ = e.do(http.MethodPost, "/h5/api/admin/users/b/wx/unbind", map[string]any{})
	if code != http.StatusForbidden {
		t.Fatalf("non-admin unbind status=%d raw=%s", code, raw)
	}

	// state 不匹配 → wx_error=1
	e.clearCookies()
	state, _ = e.startOAuth("")
	loc = e.wxCallback("wrong-state", "code-a")
	if loc != "/?wx_error=1" {
		t.Fatalf("state mismatch location=%q", loc)
	}
	// 微信 code 无效 → wx_error=1
	e.clearCookies()
	state, _ = e.startOAuth("")
	loc = e.wxCallback(state, "bad-code")
	if loc != "/?wx_error=1" {
		t.Fatalf("bad code location=%q", loc)
	}
	// 不安全的 next 被忽略，回到首页
	e.clearCookies()
	state, _ = e.startOAuth("//evil.example/")
	loc = e.wxCallback(state, "code-b")
	if loc != "/" {
		t.Fatalf("unsafe next location=%q", loc)
	}
	// 未配置测试公众号时 /wx/oauth 退回普通登录页
	e.ws.Cfg.WXMPAppID = ""
	resp := e.getNoRedirect("/wx/oauth")
	if resp.StatusCode != http.StatusFound || resp.Header.Get("Location") != "/" {
		t.Fatalf("disabled oauth status=%d loc=%q", resp.StatusCode, resp.Header.Get("Location"))
	}
}
