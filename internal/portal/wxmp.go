package portal

import (
	"bytes"
	"context"
	"crypto/sha1"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/hongdou9022/wecom-hub/internal/store"
)

const (
	DefaultBaseURL    = "https://api.weixin.qq.com"
	OAuthAuthorizeURL = "https://open.weixin.qq.com/connect/oauth2/authorize"
	menuSigKey        = "wxmp_menu_sig"
)

// AuthorizeURL builds the WeChat official-account OAuth2 redirect URL (silent snsapi_base).
func (s *Service) AuthorizeURL(redirectURI, state string) string {
	params := url.Values{}
	params.Set("appid", s.AppID)
	params.Set("redirect_uri", redirectURI)
	params.Set("response_type", "code")
	params.Set("scope", "snsapi_base")
	if state != "" {
		params.Set("state", state)
	}
	return OAuthAuthorizeURL + "?" + params.Encode() + "#wechat_redirect"
}

// ExchangeCode exchanges a webpage-authorization code for the visitor's openid.
func (s *Service) ExchangeCode(ctx context.Context, code string) (string, error) {
	code = strings.TrimSpace(code)
	if code == "" {
		return "", fmt.Errorf("微信网页授权失败: code 为空")
	}
	params := url.Values{}
	params.Set("appid", s.AppID)
	params.Set("secret", s.AppSecret)
	params.Set("code", code)
	params.Set("grant_type", "authorization_code")
	data, err := s.doJSON(ctx, http.MethodGet, s.BaseURL+"/sns/oauth2/access_token?"+params.Encode(), nil)
	if err != nil {
		return "", err
	}
	if ec := toInt(data["errcode"]); ec != 0 {
		return "", fmt.Errorf("微信网页授权失败: errcode=%d errmsg=%s", ec, toStr(data["errmsg"]))
	}
	openid := toStr(data["openid"])
	if openid == "" {
		return "", fmt.Errorf("微信网页授权失败: 返回缺少 openid")
	}
	return openid, nil
}

// Service manages the WeChat test official account menu, OAuth, callback signature and replies.
type Service struct {
	AppID     string
	AppSecret string
	MenuURL   string
	MenuName  string
	H5BaseURL string
	Token     string
	BaseURL   string
	HTTP      *http.Client

	mu          sync.Mutex
	token       string
	tokenExpire time.Time
}

// NewService creates a portal service with sensible defaults.
func NewService(appID, appSecret, menuURL, menuName string) *Service {
	if strings.TrimSpace(menuName) == "" {
		menuName = "小云助手"
	}
	return &Service{
		AppID:     strings.TrimSpace(appID),
		AppSecret: strings.TrimSpace(appSecret),
		MenuURL:   strings.TrimSpace(menuURL),
		MenuName:  strings.TrimSpace(menuName),
		BaseURL:   DefaultBaseURL,
		HTTP:      &http.Client{Timeout: 15 * time.Second},
	}
}

// Ready reports whether appid, secret and menu URL are all configured.
func (s *Service) Ready() bool {
	return s != nil && s.AppID != "" && s.AppSecret != "" && s.MenuURL != ""
}

func toInt(v any) int {
	switch x := v.(type) {
	case float64:
		return int(x)
	case int:
		return x
	case json.Number:
		n, _ := x.Int64()
		return int(n)
	case string:
		n, _ := strconv.Atoi(strings.TrimSpace(x))
		return n
	}
	return 0
}

func toStr(v any) string {
	switch x := v.(type) {
	case string:
		return x
	case float64:
		if x == float64(int64(x)) {
			return strconv.FormatInt(int64(x), 10)
		}
		return strconv.FormatFloat(x, 'f', -1, 64)
	case json.Number:
		return x.String()
	}
	return ""
}

func (s *Service) doJSON(ctx context.Context, method, fullURL string, body any) (map[string]any, error) {
	var reader io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			return nil, err
		}
		reader = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, fullURL, reader)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "wecom-hub/1.0")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := s.HTTP.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, err
	}
	var data map[string]any
	if err := json.Unmarshal(raw, &data); err != nil {
		return nil, err
	}
	if data == nil {
		data = map[string]any{}
	}
	return data, nil
}

func (s *Service) fetchToken(ctx context.Context) (string, error) {
	params := url.Values{}
	params.Set("grant_type", "client_credential")
	params.Set("appid", s.AppID)
	params.Set("secret", s.AppSecret)
	data, err := s.doJSON(ctx, http.MethodGet, s.BaseURL+"/cgi-bin/token?"+params.Encode(), nil)
	if err != nil {
		return "", err
	}
	if code := toInt(data["errcode"]); code != 0 {
		return "", fmt.Errorf("获取测试公众号 access_token 失败: errcode=%d errmsg=%s", code, toStr(data["errmsg"]))
	}
	token := toStr(data["access_token"])
	if token == "" {
		return "", fmt.Errorf("获取测试公众号 access_token 失败: 返回为空")
	}
	expiresIn := 7200
	if v, ok := data["expires_in"]; ok {
		expiresIn = toInt(v)
	}
	ttl := expiresIn - 300
	if ttl < 60 {
		ttl = 60
	}
	s.token = token
	s.tokenExpire = time.Now().Add(time.Duration(ttl) * time.Second)
	return token, nil
}

func (s *Service) getToken(ctx context.Context, force bool) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if force || s.token == "" || !time.Now().Before(s.tokenExpire) {
		return s.fetchToken(ctx)
	}
	return s.token, nil
}

// BuildMenu builds the menu JSON payload and validates name/URL.
// When H5BaseURL is set, the menu has three entries: open panel, today's brief, and my binding.
func (s *Service) BuildMenu() (map[string]any, []byte, error) {
	name := strings.TrimSpace(s.MenuName)
	if name == "" {
		return nil, nil, fmt.Errorf("WXMP_MENU_NAME 不能为空")
	}
	if utf8.RuneCountInString(name) > 4 {
		return nil, nil, fmt.Errorf("WXMP_MENU_NAME 最多 4 个汉字")
	}
	menuURL := strings.TrimSpace(s.MenuURL)
	if !strings.HasPrefix(menuURL, "http://") && !strings.HasPrefix(menuURL, "https://") {
		return nil, nil, fmt.Errorf("WXMP_MENU_URL 必须以 http:// 或 https:// 开头")
	}
	buttons := []any{
		map[string]any{"type": "view", "name": name, "url": menuURL},
	}
	if base := strings.TrimRight(strings.TrimSpace(s.H5BaseURL), "/"); base != "" {
		if !strings.HasPrefix(base, "http://") && !strings.HasPrefix(base, "https://") {
			return nil, nil, fmt.Errorf("H5_BASE_URL 必须以 http:// 或 https:// 开头")
		}
		bindURL := base + "/wx/oauth?next=" + url.QueryEscape("/?view=settings&tab=wx")
		buttons = []any{
			map[string]any{"type": "view", "name": name, "url": menuURL},
			map[string]any{"type": "click", "name": "今日简报", "key": "TODAY_BRIEF"},
			map[string]any{"type": "view", "name": "我的绑定", "url": bindURL},
		}
	}
	payload := map[string]any{"button": buttons}
	raw, err := json.Marshal(payload)
	if err != nil {
		return nil, nil, err
	}
	return payload, raw, nil
}

// CallbackReady reports whether callback signature verification is usable.
func (s *Service) CallbackReady() bool {
	return s != nil && strings.TrimSpace(s.Token) != ""
}

// VerifySignature checks WeChat's sha1(token, timestamp, nonce) signature.
func (s *Service) VerifySignature(signature, timestamp, nonce string) bool {
	token := strings.TrimSpace(s.Token)
	signature = strings.ToLower(strings.TrimSpace(signature))
	if token == "" || signature == "" {
		return false
	}
	parts := []string{token, strings.TrimSpace(timestamp), strings.TrimSpace(nonce)}
	sort.Strings(parts)
	sum := sha1.Sum([]byte(strings.Join(parts, "")))
	want := hex.EncodeToString(sum[:])
	if len(want) != len(signature) {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(want), []byte(signature)) == 1
}

// SendCustomText sends a customer-service text reply inside WeChat's 48-hour interaction window.
// It is only used to complete a user-initiated command (for example weather lookup), never for proactive notifications.
func (s *Service) SendCustomText(ctx context.Context, openid, content string) error {
	openid = strings.TrimSpace(openid)
	content = strings.TrimSpace(content)
	if openid == "" || content == "" {
		return fmt.Errorf("客服消息参数为空")
	}
	payload := map[string]any{
		"touser":  openid,
		"msgtype": "text",
		"text":    map[string]any{"content": content},
	}
	var lastErr error
	for attempt := 0; attempt < 2; attempt++ {
		token, err := s.getToken(ctx, attempt > 0)
		if err != nil {
			return err
		}
		params := url.Values{}
		params.Set("access_token", token)
		data, err := s.doJSON(ctx, http.MethodPost, s.BaseURL+"/cgi-bin/message/custom/send?"+params.Encode(), payload)
		if err != nil {
			return err
		}
		code := toInt(data["errcode"])
		if code == 0 {
			return nil
		}
		lastErr = fmt.Errorf("发送公众号客服消息失败: errcode=%d errmsg=%s", code, toStr(data["errmsg"]))
		if code != 40001 && code != 40014 && code != 42001 {
			break
		}
	}
	if lastErr == nil {
		lastErr = fmt.Errorf("发送公众号客服消息失败")
	}
	return lastErr
}

// SyncMenu creates/updates the test account custom menu. It skips API calls when the signature is unchanged.
func (s *Service) SyncMenu(ctx context.Context, st *store.Store, force bool) error {
	if !s.Ready() {
		return nil
	}
	payload, raw, err := s.BuildMenu()
	if err != nil {
		return err
	}
	sum := sha256.Sum256([]byte(s.AppID + "|" + s.MenuURL + "|" + s.MenuName + "|" + string(raw)))
	sig := hex.EncodeToString(sum[:])
	if !force {
		if prev, ok := st.GetSetting(menuSigKey); ok && prev == sig {
			log.Printf("[wxmp] 自定义菜单未变化，跳过同步")
			return nil
		}
	}

	var lastErr error
	for attempt := 0; attempt < 2; attempt++ {
		token, err := s.getToken(ctx, attempt > 0)
		if err != nil {
			return err
		}
		params := url.Values{}
		params.Set("access_token", token)
		data, err := s.doJSON(ctx, http.MethodPost, s.BaseURL+"/cgi-bin/menu/create?"+params.Encode(), payload)
		if err != nil {
			return err
		}
		code := toInt(data["errcode"])
		if code == 0 {
			if err := st.SetSetting(menuSigKey, sig); err != nil {
				return err
			}
			log.Printf("[wxmp] 测试公众号自定义菜单已同步：%s -> %s", s.MenuName, s.MenuURL)
			return nil
		}
		lastErr = fmt.Errorf("创建测试公众号自定义菜单失败: errcode=%d errmsg=%s", code, toStr(data["errmsg"]))
		if code != 40001 && code != 40014 && code != 42001 {
			break
		}
	}
	if lastErr == nil {
		lastErr = fmt.Errorf("创建测试公众号自定义菜单失败")
	}
	return lastErr
}
