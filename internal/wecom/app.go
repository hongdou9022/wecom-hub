package wecom

import (
	"bytes"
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
	"unicode/utf8"

	"github.com/hongdou9022/wecom-hub/internal/config"
	"github.com/hongdou9022/wecom-hub/internal/store"
)

const DefaultBaseURL = "https://qyapi.weixin.qq.com/cgi-bin"

var tokenErrCodes = map[int]bool{40014: true, 42001: true, 42007: true}

// APIError is a WeCom API error.
type APIError struct {
	Errcode int
	Errmsg  string
	API     string
}

func (e *APIError) Error() string {
	return fmt.Sprintf("企业微信接口 %s 失败: errcode=%d errmsg=%s", e.API, e.Errcode, e.Errmsg)
}

// App is the self-built WeCom application API client.
type App struct {
	cfg        config.Config
	BaseURL    string
	HTTPClient *http.Client

	mu          sync.Mutex
	token       string
	tokenExpire time.Time

	usersMu     sync.Mutex
	usersCache  []store.User
	usersExpire time.Time
}

// NewApp creates a WeCom app client.
func NewApp(cfg config.Config) *App {
	return &App{
		cfg:        cfg,
		BaseURL:    DefaultBaseURL,
		HTTPClient: &http.Client{Timeout: 15 * time.Second},
	}
}

// Ready reports whether app credentials are configured.
func (a *App) Ready() bool { return a.cfg.AppReady() }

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

func anyStr(v any) string {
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
			return "true"
		}
		return "false"
	default:
		return fmt.Sprint(x)
	}
}

func (a *App) doJSON(ctx context.Context, method, fullURL string, body any) (map[string]any, error) {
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
	resp, err := a.HTTPClient.Do(req)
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

func (a *App) fetchToken(ctx context.Context) (string, error) {
	params := url.Values{}
	params.Set("corpid", a.cfg.CorpID)
	params.Set("corpsecret", a.cfg.AgentSecret)
	data, err := a.doJSON(ctx, http.MethodGet, a.BaseURL+"/gettoken?"+params.Encode(), nil)
	if err != nil {
		return "", err
	}
	errcode := toInt(data["errcode"])
	if errcode != 0 {
		return "", &APIError{Errcode: errcode, Errmsg: anyStr(data["errmsg"]), API: "gettoken"}
	}
	token := anyStr(data["access_token"])
	a.token = token
	expiresIn := 7200
	if v, ok := data["expires_in"]; ok {
		expiresIn = toInt(v)
	}
	ttl := expiresIn - 300
	if ttl < 60 {
		ttl = 60
	}
	a.tokenExpire = time.Now().Add(time.Duration(ttl) * time.Second)
	log.Printf("[wecom_app] 已获取自建应用 access_token（有效期 %ss）", anyStr(data["expires_in"]))
	return token, nil
}

// GetToken returns a cached access token, refreshing it when needed or when force is true.
func (a *App) GetToken(ctx context.Context, force bool) (string, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if force || a.token == "" || !time.Now().Before(a.tokenExpire) {
		return a.fetchToken(ctx)
	}
	return a.token, nil
}

func (a *App) post(ctx context.Context, path string, payload map[string]any) (map[string]any, error) {
	var last error
	for attempt := 0; attempt < 2; attempt++ {
		token, err := a.GetToken(ctx, attempt > 0)
		if err != nil {
			return nil, err
		}
		params := url.Values{}
		params.Set("access_token", token)
		data, err := a.doJSON(ctx, http.MethodPost, a.BaseURL+"/"+path+"?"+params.Encode(), payload)
		if err != nil {
			return nil, err
		}
		errcode := toInt(data["errcode"])
		if errcode == 0 {
			return data, nil
		}
		last = &APIError{Errcode: errcode, Errmsg: anyStr(data["errmsg"]), API: path}
		if !tokenErrCodes[errcode] {
			break
		}
	}
	if last == nil {
		last = &APIError{Errcode: -1, Errmsg: "未知错误", API: path}
	}
	return nil, last
}

func (a *App) sendAppMsg(ctx context.Context, touser, msgtype, field, content string) ([]string, error) {
	if !a.Ready() {
		return nil, &APIError{Errcode: -1, Errmsg: "未配置自建应用凭据（WECOM_CORP_ID / AGENT_ID / AGENT_SECRET）", API: "message/send"}
	}
	chunks := ChunkText(content, 1800)
	msgids := make([]string, 0, len(chunks))
	for i, chunk := range chunks {
		text := chunk
		if len(chunks) > 1 {
			text = fmt.Sprintf("（%d/%d）\n%s", i+1, len(chunks), chunk)
		}
		payload := map[string]any{
			"touser":                 touser,
			"msgtype":                msgtype,
			"agentid":                a.cfg.AgentID,
			field:                    map[string]any{"content": text},
			"enable_duplicate_check": 0,
		}
		data, err := a.post(ctx, "message/send", payload)
		if err != nil {
			return nil, err
		}
		msgids = append(msgids, anyStr(data["msgid"]))
	}
	return msgids, nil
}

// SendText sends a text app message (compatible with WeChat plugin).
func (a *App) SendText(ctx context.Context, touser, content string) ([]string, error) {
	return a.sendAppMsg(ctx, touser, "text", "text", content)
}

// ListUsers lists visible-address-book members with a 10 minute cache.
func (a *App) ListUsers(ctx context.Context, force bool) ([]store.User, error) {
	if !a.Ready() {
		return nil, nil
	}
	a.usersMu.Lock()
	if !force && len(a.usersCache) > 0 && time.Now().Before(a.usersExpire) {
		cached := append([]store.User(nil), a.usersCache...)
		a.usersMu.Unlock()
		return cached, nil
	}
	cached := append([]store.User(nil), a.usersCache...)
	a.usersMu.Unlock()

	token, err := a.GetToken(ctx, false)
	if err != nil {
		return nil, err
	}
	params := url.Values{}
	params.Set("access_token", token)
	params.Set("department_id", "1")
	params.Set("fetch_child", "1")
	data, err := a.doJSON(ctx, http.MethodGet, a.BaseURL+"/user/list?"+params.Encode(), nil)
	if err != nil {
		return nil, err
	}
	errcode := toInt(data["errcode"])
	if errcode != 0 {
		log.Printf("[wecom_app] 读取通讯录失败: errcode=%d errmsg=%s", errcode, anyStr(data["errmsg"]))
		return cached, nil
	}
	var users []store.User
	for _, item := range sliceOfMaps(data["userlist"]) {
		uid := anyStr(item["userid"])
		if uid == "" {
			continue
		}
		name := anyStr(item["name"])
		if name == "" {
			name = uid
		}
		users = append(users, store.User{UserID: uid, Name: name})
	}
	a.usersMu.Lock()
	a.usersCache = users
	a.usersExpire = time.Now().Add(10 * time.Minute)
	a.usersMu.Unlock()
	log.Printf("[wecom_app] 已加载可见范围成员 %d 人", len(users))
	return append([]store.User(nil), users...), nil
}

func sliceOfMaps(v any) []map[string]any {
	arr, ok := v.([]any)
	if !ok {
		if typed, ok := v.([]map[string]any); ok {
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

// ChunkText splits long text by UTF-8 byte length, preferring line boundaries.
func ChunkText(content string, limit int) []string {
	if limit <= 0 {
		limit = 1800
	}
	if len([]byte(content)) <= limit {
		return []string{content}
	}
	var chunks []string
	buf := ""
	for _, line := range splitLinesKeepEnds(content) {
		for len([]byte(buf+line)) > limit {
			if buf != "" {
				chunks = append(chunks, buf)
				buf = ""
				continue
			}
			part := ""
			used := 0
			consumed := 0
			for i, r := range line {
				n := utf8.RuneLen(r)
				if n < 0 {
					n = 1
				}
				if used+n > limit {
					break
				}
				part += string(r)
				used += n
				consumed = i + n
			}
			if part == "" {
				// Single rune larger than limit: emit it to guarantee progress.
				_, n := utf8.DecodeRuneInString(line)
				part = line[:n]
				consumed = n
			}
			chunks = append(chunks, part)
			line = line[consumed:]
		}
		buf += line
	}
	if buf != "" {
		chunks = append(chunks, buf)
	}
	return chunks
}

// splitLinesKeepEnds mirrors Python str.splitlines(keepends=True) for common line endings.
func splitLinesKeepEnds(s string) []string {
	var lines []string
	start := 0
	for i := 0; i < len(s); {
		c := s[i]
		if c == '\n' || c == '\v' || c == '\f' || c == 0x1c || c == 0x1d || c == 0x1e || c == 0x85 {
			i++
			lines = append(lines, s[start:i])
			start = i
			continue
		}
		if c == '\r' {
			i++
			if i < len(s) && s[i] == '\n' {
				i++
			}
			lines = append(lines, s[start:i])
			start = i
			continue
		}
		// Unicode line separators U+2028 / U+2029
		if c == 0xE2 && i+2 < len(s) && s[i+1] == 0x80 && (s[i+2] == 0xA8 || s[i+2] == 0xA9) {
			i += 3
			lines = append(lines, s[start:i])
			start = i
			continue
		}
		i++
	}
	if start < len(s) {
		lines = append(lines, s[start:])
	}
	return lines
}
