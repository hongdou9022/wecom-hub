package web

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"strings"
	"time"

	"github.com/hongdou9022/wecom-hub/internal/auth"
	"github.com/hongdou9022/wecom-hub/internal/store"
)

const (
	wxStateCookie = "wecom_hub_wx_oauth"
	wxBindCookie  = "wecom_hub_wx_bind"
	wxOAuthTTL    = 10 * time.Minute
)

type wxStatePayload struct {
	Nonce string `json:"n"`
	Next  string `json:"x,omitempty"`
	Exp   int64  `json:"e"`
}

type wxBindPayload struct {
	OpenID string `json:"o"`
	Exp    int64  `json:"e"`
}

func requestIsHTTPS(r *http.Request) bool {
	if r.TLS != nil {
		return true
	}
	proto := strings.TrimSpace(strings.Split(r.Header.Get("X-Forwarded-Proto"), ",")[0])
	return strings.EqualFold(proto, "https")
}

func (s *Server) setCookie(w http.ResponseWriter, r *http.Request, name, value string, maxAge int, path string) {
	if path == "" {
		path = "/"
	}
	http.SetCookie(w, &http.Cookie{
		Name:     name,
		Value:    value,
		Path:     path,
		MaxAge:   maxAge,
		HttpOnly: true,
		Secure:   requestIsHTTPS(r),
		SameSite: http.SameSiteLaxMode,
	})
}

func (s *Server) clearCookie(w http.ResponseWriter, r *http.Request, name, path string) {
	if path == "" {
		path = "/"
	}
	http.SetCookie(w, &http.Cookie{
		Name:     name,
		Value:    "",
		Path:     path,
		MaxAge:   -1,
		HttpOnly: true,
		Secure:   requestIsHTTPS(r),
		SameSite: http.SameSiteLaxMode,
	})
}

func (s *Server) setSessionForUser(w http.ResponseWriter, r *http.Request, user *store.H5User) error {
	name := user.Name
	if name == "" {
		name = user.UserID
	}
	token, err := auth.MakeToken(s.Secret, user.UserID, name, cookieDays*24*time.Hour)
	if err != nil {
		return err
	}
	s.setCookie(w, r, auth.CookieName, token, cookieDays*86400, "/")
	return nil
}

func (s *Server) signWXPayload(payload any) (string, error) {
	raw, err := json.Marshal(payload)
	if err != nil {
		return "", err
	}
	encoded := base64.RawURLEncoding.EncodeToString(raw)
	mac := hmac.New(sha256.New, []byte(s.Secret))
	mac.Write([]byte(encoded))
	return encoded + "." + hex.EncodeToString(mac.Sum(nil)), nil
}

func (s *Server) parseWXPayload(token string, dest any) bool {
	parts := strings.SplitN(token, ".", 2)
	if len(parts) != 2 {
		return false
	}
	provided, err := hex.DecodeString(parts[1])
	if err != nil {
		return false
	}
	mac := hmac.New(sha256.New, []byte(s.Secret))
	mac.Write([]byte(parts[0]))
	if !hmac.Equal(provided, mac.Sum(nil)) {
		return false
	}
	raw, err := base64.RawURLEncoding.DecodeString(parts[0])
	if err != nil {
		return false
	}
	return json.Unmarshal(raw, dest) == nil
}

func safeNext(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "/"
	}
	if !strings.HasPrefix(raw, "/") || strings.HasPrefix(raw, "//") ||
		strings.Contains(raw, "\\") || strings.ContainsAny(raw, "\r\n") ||
		strings.HasPrefix(raw, "/wx/") {
		return "/"
	}
	return raw
}

func (s *Server) wxOAuthStart(w http.ResponseWriter, r *http.Request) {
	next := safeNext(r.URL.Query().Get("next"))
	if s.WXMP == nil || !s.Cfg.WXMPOAuthReady() {
		http.Redirect(w, r, next, http.StatusFound)
		return
	}
	nonceBytes := make([]byte, 16)
	if _, err := rand.Read(nonceBytes); err != nil {
		log.Printf("[web] 微信授权生成 state 失败：%v", err)
		http.Redirect(w, r, "/?wx_error=1", http.StatusFound)
		return
	}
	nonce := hex.EncodeToString(nonceBytes)
	stateToken, err := s.signWXPayload(wxStatePayload{
		Nonce: nonce,
		Next:  next,
		Exp:   time.Now().Add(wxOAuthTTL).Unix(),
	})
	if err != nil {
		log.Printf("[web] 微信授权生成 state 失败：%v", err)
		http.Redirect(w, r, "/?wx_error=1", http.StatusFound)
		return
	}
	s.setCookie(w, r, wxStateCookie, stateToken, int(wxOAuthTTL.Seconds()), "/wx")
	redirectURI := strings.TrimRight(s.Cfg.H5BaseURL, "/") + "/wx/callback"
	http.Redirect(w, r, s.WXMP.AuthorizeURL(redirectURI, nonce), http.StatusFound)
}

func (s *Server) wxOAuthCallback(w http.ResponseWriter, r *http.Request) {
	fail := func(format string, args ...any) {
		log.Printf("[web] 微信自动登录失败："+format, args...)
		http.Redirect(w, r, "/?wx_error=1", http.StatusFound)
	}
	if s.WXMP == nil || !s.Cfg.WXMPOAuthReady() {
		fail("未配置测试公众号或 H5 地址")
		return
	}
	c, err := r.Cookie(wxStateCookie)
	if err != nil {
		fail("缺少授权状态 Cookie")
		return
	}
	s.clearCookie(w, r, wxStateCookie, "/wx")
	var sp wxStatePayload
	if !s.parseWXPayload(c.Value, &sp) || sp.Nonce == "" || sp.Exp < time.Now().Unix() {
		fail("授权状态无效或已过期")
		return
	}
	state := r.URL.Query().Get("state")
	if state == "" || subtle.ConstantTimeCompare([]byte(state), []byte(sp.Nonce)) != 1 {
		fail("授权 state 不匹配")
		return
	}
	code := strings.TrimSpace(r.URL.Query().Get("code"))
	if code == "" {
		fail("授权回调缺少 code")
		return
	}
	openid, err := s.WXMP.ExchangeCode(r.Context(), code)
	if err != nil {
		fail("%v", err)
		return
	}
	next := safeNext(sp.Next)

	// 已绑定微信：直接签发登录态
	if uid, ok := s.Store.LookupWXUser(openid); ok {
		if user := s.Store.GetH5User(uid); user != nil {
			if err := s.setSessionForUser(w, r, user); err != nil {
				fail("签发登录态失败：%v", err)
				return
			}
			s.clearCookie(w, r, wxBindCookie, "/")
			log.Printf("[web] 微信自动登录成功：%s", uid)
			http.Redirect(w, r, next, http.StatusFound)
			return
		}
		// 成员已不存在：清理悬空绑定后重新走绑定流程
		s.Store.UnbindWXByOpenID(openid)
	}

	// 当前浏览器已登录 H5：直接把该微信绑定到当前成员，下次自动登录
	if cur, ok := s.authUser(r); ok {
		if err := s.Store.BindWX(openid, cur.UserID); err == nil {
			s.Store.AddLog(cur.UserID, "wx_bind", "绑定了微信自动登录")
			log.Printf("[web] 已登录用户 %s 绑定了微信自动登录", cur.UserID)
			s.clearCookie(w, r, wxBindCookie, "/")
			http.Redirect(w, r, next, http.StatusFound)
			return
		} else {
			log.Printf("[web] 已登录用户 %s 绑定微信失败：%v", cur.UserID, err)
		}
	}

	// 未绑定且未登录：暂存 openid 到短期签名 Cookie，登录页输入登录码后自动完成绑定
	bindToken, err := s.signWXPayload(wxBindPayload{
		OpenID: openid,
		Exp:    time.Now().Add(wxOAuthTTL).Unix(),
	})
	if err != nil {
		fail("生成绑定凭证失败：%v", err)
		return
	}
	s.setCookie(w, r, wxBindCookie, bindToken, int(wxOAuthTTL.Seconds()), "/")
	http.Redirect(w, r, "/?wx_bind=1", http.StatusFound)
}

// maybeBindWX completes first-time WeChat binding after a successful PIN login.
func (s *Server) maybeBindWX(w http.ResponseWriter, r *http.Request, userid string) {
	c, err := r.Cookie(wxBindCookie)
	if err != nil {
		return
	}
	s.clearCookie(w, r, wxBindCookie, "/")
	var p wxBindPayload
	if !s.parseWXPayload(c.Value, &p) || p.OpenID == "" || p.Exp < time.Now().Unix() {
		return
	}
	if err := s.Store.BindWX(p.OpenID, userid); err != nil {
		log.Printf("[web] 用户 %s 绑定微信失败：%v", userid, err)
		return
	}
	s.Store.AddLog(userid, "wx_bind", "绑定了微信自动登录")
	log.Printf("[web] 用户 %s 绑定微信自动登录成功", userid)
}

func (s *Server) adminUnbindWX(w http.ResponseWriter, r *http.Request) {
	user := s.requireAuth(w, r)
	if user == nil {
		return
	}
	if !user.IsAdmin {
		writeErr(w, "需要管理员权限", http.StatusForbidden)
		return
	}
	uid := r.PathValue("userid")
	target := s.Store.GetH5User(uid)
	if target == nil {
		writeErr(w, "成员不存在", http.StatusNotFound)
		return
	}
	name := target.Name
	if name == "" {
		name = uid
	}
	removed := s.Store.UnbindWXByUserID(uid)
	if removed {
		s.Store.AddLog(user.UserID, "wx_unbind", fmt.Sprintf("解绑了 %s 的微信自动登录", name))
		log.Printf("[web] 管理员 %s 解绑了 %s 的微信自动登录", user.UserID, uid)
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "userid": uid, "unbound": removed})
}
