package config

import (
	"os"
	"strconv"
	"strings"
)

func envMap() map[string]string {
	m := make(map[string]string, 40)
	for _, kv := range os.Environ() {
		if i := strings.IndexByte(kv, '='); i > 0 {
			m[kv[:i]] = kv[i+1:]
		}
	}
	return m
}

// Config mirrors app/config.py. All environment variables stay compatible.
type Config struct {
	CorpID        string
	AgentID       int64
	AgentSecret   string
	BotID         string
	BotSecret     string
	TZ            string
	DBPath        string
	FAQPath       string
	AdminUserIDs  []string
	AllowAllBroad bool
	NotifyCreator bool
	HTTPHost      string
	HTTPPort      int
	APIKey        string

	H5AdminPIN      string
	H5SessionSecret string
	H5BaseURL       string
	ConfirmNagMin   int
	ConfirmEscalMin int

	QWeatherAPIKey   string
	QWeatherCity     string
	QWeatherCityName string
	WeatherTime      string
	WeatherTimes     []string
	WeatherEnabled   bool
	LogLevel         string

	// WeChat Official Account interface test account.
	WXMPAppID     string
	WXMPAppSecret string
	WXMPToken     string
	WXMPMenuURL   string
	WXMPMenuName  string
	WXMPMenuForce bool
}

// Load reads configuration from the process environment.
func Load() Config { return LoadFrom(envMap()) }

// LoadFrom builds a Config from a key/value map. Unknown keys are ignored.
func LoadFrom(env map[string]string) Config {
	str := func(k, def string) string {
		if v, ok := env[k]; ok && strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
		return def
	}
	integer := func(k string, def int) int {
		v := str(k, "")
		if v == "" {
			return def
		}
		n, err := strconv.Atoi(v)
		if err != nil {
			return def
		}
		return n
	}
	integer64 := func(k string, def int64) int64 {
		v := str(k, "")
		if v == "" {
			return def
		}
		n, err := strconv.ParseInt(v, 10, 64)
		if err != nil {
			return def
		}
		return n
	}
	boolean := func(k string, def bool) bool {
		if v, ok := env[k]; ok {
			return parseBoolDefault(v, def)
		}
		return def
	}

	cfg := Config{
		CorpID:           str("WECOM_CORP_ID", ""),
		AgentID:          integer64("WECOM_AGENT_ID", 0),
		AgentSecret:      str("WECOM_AGENT_SECRET", ""),
		BotID:            str("WECOM_BOT_ID", ""),
		BotSecret:        str("WECOM_BOT_SECRET", ""),
		TZ:               str("TZ", "Asia/Shanghai"),
		DBPath:           str("DB_PATH", "/data/wecom-hub.db"),
		FAQPath:          str("FAQ_PATH", "/data/faq.json"),
		AdminUserIDs:     splitIDs(env["ADMIN_USERIDS"]),
		AllowAllBroad:    boolean("ALLOW_ALL_BROADCAST", true),
		NotifyCreator:    boolean("NOTIFY_CREATOR", true),
		HTTPHost:         str("HTTP_HOST", "0.0.0.0"),
		HTTPPort:         integer("HTTP_PORT", 8080),
		APIKey:           str("API_KEY", ""),
		H5AdminPIN:       str("H5_ADMIN_PIN", ""),
		H5SessionSecret:  str("H5_SESSION_SECRET", ""),
		H5BaseURL:        strings.TrimRight(str("H5_BASE_URL", ""), "/"),
		ConfirmNagMin:    integer("CONFIRM_NAG_MINUTES", 30),
		ConfirmEscalMin:  integer("CONFIRM_ESCALATE_MINUTES", 60),
		QWeatherAPIKey:   str("QWEATHER_API_KEY", ""),
		QWeatherCity:     str("QWEATHER_CITY", "101010100"),
		QWeatherCityName: str("QWEATHER_CITY_NAME", "北京"),
		WeatherTime:      str("WEATHER_TIME", "07:30"),
		WeatherEnabled:   boolean("WEATHER_ENABLED", true),
		LogLevel:         str("LOG_LEVEL", "INFO"),
		WXMPAppID:        str("WXMP_APPID", ""),
		WXMPAppSecret:    str("WXMP_APPSECRET", ""),
		WXMPToken:        str("WXMP_TOKEN", ""),
		WXMPMenuURL:      strings.TrimSpace(env["WXMP_MENU_URL"]),
		WXMPMenuName:     str("WXMP_MENU_NAME", "小云助手"),
		WXMPMenuForce:    boolean("WXMP_MENU_FORCE", false),
	}
	if cfg.WXMPMenuURL == "" && cfg.H5BaseURL != "" {
		// 默认菜单入口走网页授权，打开 H5 时自动登录
		cfg.WXMPMenuURL = cfg.H5BaseURL + "/wx/oauth"
	}

	if raw := strings.TrimSpace(env["WEATHER_TIMES"]); raw != "" {
		for _, part := range strings.Split(raw, ",") {
			if p := strings.TrimSpace(part); p != "" {
				cfg.WeatherTimes = append(cfg.WeatherTimes, p)
			}
		}
	}
	if len(cfg.WeatherTimes) == 0 {
		cfg.WeatherTimes = []string{cfg.WeatherTime}
	}
	return cfg
}

// AppReady reports whether the WeCom self-built app credentials are complete.
func (c Config) AppReady() bool {
	return c.CorpID != "" && c.AgentID != 0 && c.AgentSecret != ""
}

// BotReady reports whether the WeCom smart-bot credentials are complete.
func (c Config) BotReady() bool {
	return c.BotID != "" && c.BotSecret != ""
}

// WeatherReady reports whether QWeather calls can be made.
func (c Config) WeatherReady() bool {
	return c.QWeatherAPIKey != ""
}

// WXMPReady reports whether the WeChat test account menu sync is fully configured.
func (c Config) WXMPReady() bool {
	return c.WXMPAppID != "" && c.WXMPAppSecret != "" && c.WXMPMenuURL != ""
}

// WXMPOAuthReady reports whether WeChat webpage authorization auto-login can run.
func (c Config) WXMPOAuthReady() bool {
	return c.WXMPAppID != "" && c.WXMPAppSecret != "" && c.H5BaseURL != ""
}

// IsAdmin checks the comma-separated ADMIN_USERIDS list.
func (c Config) IsAdmin(userid string) bool {
	for _, id := range c.AdminUserIDs {
		if id == userid && id != "" {
			return true
		}
	}
	return false
}

func splitIDs(raw string) []string {
	raw = strings.ReplaceAll(raw, "，", ",")
	var out []string
	for _, part := range strings.Split(raw, ",") {
		if p := strings.TrimSpace(part); p != "" {
			out = append(out, p)
		}
	}
	return out
}

func parseBoolDefault(raw string, def bool) bool {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "1", "true", "yes", "on", "y":
		return true
	case "0", "false", "no", "off", "n":
		return false
	}
	return def
}
