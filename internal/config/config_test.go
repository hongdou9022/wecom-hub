package config

import "testing"

func TestLoadDefaultsAndWXMPFallback(t *testing.T) {
	cfg := LoadFrom(map[string]string{})
	if cfg.HTTPPort != 8080 || cfg.DBPath != "/data/wecom-hub.db" || !cfg.WeatherEnabled || cfg.WXMPMenuName != "小云助手" {
		t.Fatalf("unexpected defaults: %+v", cfg)
	}
	if cfg.WXMPReady() {
		t.Fatal("wxmp should not be ready without credentials")
	}
	cfg = LoadFrom(map[string]string{
		"H5_BASE_URL":    "https://example.test/",
		"WXMP_APPID":     "wxid",
		"WXMP_APPSECRET": "secret",
		"WXMP_MENU_NAME": "助手",
	})
	if cfg.WXMPMenuURL != "https://example.test/wx/oauth" {
		t.Fatalf("menu url fallback=%q", cfg.WXMPMenuURL)
	}
	if !cfg.WXMPReady() || !cfg.WXMPOAuthReady() || cfg.WXMPMenuName != "助手" {
		t.Fatalf("wxmp cfg=%+v", cfg)
	}
	cfg = LoadFrom(map[string]string{"WXMP_APPID": "wxid", "WXMP_APPSECRET": "secret"})
	if cfg.WXMPReady() || cfg.WXMPOAuthReady() || cfg.WXMPMenuURL != "" {
		t.Fatal("wxmp should require a public H5 base URL")
	}
}
