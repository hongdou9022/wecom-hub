// Command wecom-hub runs the WeCom smart-bot long connection, reminder scheduler and H5 panel.
package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
	_ "time/tzdata"

	"github.com/go-sphere/wecom-aibot-go-sdk/aibot"
	"github.com/hongdou9022/wecom-hub/internal/config"
	"github.com/hongdou9022/wecom-hub/internal/hub"
	"github.com/hongdou9022/wecom-hub/internal/portal"
	"github.com/hongdou9022/wecom-hub/internal/store"
	"github.com/hongdou9022/wecom-hub/internal/weather"
	"github.com/hongdou9022/wecom-hub/internal/web"
	"github.com/hongdou9022/wecom-hub/internal/wecom"
)

func mask(value string) string {
	if value == "" {
		return "(未配置)"
	}
	r := []rune(value)
	if len(r) <= 8 {
		return strings.Repeat("*", len(r))
	}
	return string(r[:4]) + "…" + string(r[len(r)-4:])
}

func setupLogging(level string) {
	log.SetFlags(log.LstdFlags)
	// 使用标准 log 输出；级别仅用于过滤 SDK 调试日志。
}

func logf(level string, format string, args ...any) {
	ts := time.Now().Format("2006-01-02 15:04:05")
	log.Printf("%s %s wecom_hub: %s", ts, level, fmt.Sprintf(format, args...))
}

type sdkLogger struct {
	debug bool
}

func (l *sdkLogger) output(level, format string, v ...any) {
	ts := time.Now().Format("2006-01-02 15:04:05")
	log.Printf("%s %s wecom_hub.sdk: %s", ts, level, fmt.Sprintf(format, v...))
}
func (l *sdkLogger) Debug(format string, v ...any) {
	if l.debug {
		l.output("DEBUG", format, v...)
	}
}
func (l *sdkLogger) Info(format string, v ...any)  { l.output("INFO", format, v...) }
func (l *sdkLogger) Warn(format string, v ...any)  { l.output("WARNING", format, v...) }
func (l *sdkLogger) Error(format string, v ...any) { l.output("ERROR", format, v...) }

// healthcheck verifies the scheduler heartbeat file is fresh (<45s).
func healthcheck() int {
	st, err := os.Stat(hub.HeartbeatFile)
	if err != nil {
		fmt.Fprintf(os.Stderr, "heartbeat missing: %v\n", err)
		return 1
	}
	age := time.Since(st.ModTime())
	if age > 45*time.Second {
		fmt.Fprintf(os.Stderr, "heartbeat stale: %s\n", age.Round(time.Second))
		return 1
	}
	return 0
}

func main() {
	if len(os.Args) > 1 && os.Args[1] == "healthcheck" {
		os.Exit(healthcheck())
	}
	cfg := config.Load()
	setupLogging(cfg.LogLevel)
	debug := strings.EqualFold(cfg.LogLevel, "DEBUG")

	logf("INFO", "启动 wecom-hub：corp=%s agent=%d bot=%s app_ready=%v bot_ready=%v tz=%s",
		mask(cfg.CorpID), cfg.AgentID, mask(cfg.BotID), cfg.AppReady(), cfg.BotReady(), cfg.TZ)
	if !cfg.BotReady() {
		logf("ERROR", "缺少 WECOM_BOT_ID / WECOM_BOT_SECRET，无法连接智能机器人长连接")
		os.Exit(2)
	}
	if !cfg.AppReady() {
		logf("WARNING", "自建应用凭据未配置：提醒与通报将无法发送（请补全 WECOM_AGENT_SECRET 等）")
	}

	st, err := store.Open(cfg.DBPath)
	if err != nil {
		logf("ERROR", "打开数据库失败：%v", err)
		os.Exit(1)
	}
	defer st.Close()

	appClient := wecom.NewApp(cfg)
	ws := aibot.NewWSClient(aibot.WSClientOptions{
		BotID:                cfg.BotID,
		Secret:               cfg.BotSecret,
		MaxReconnectAttempts: -1,
		ReconnectInterval:    1000,
		HeartbeatInterval:    30000,
		Logger:               &sdkLogger{debug: debug},
	})
	weatherSvc := weather.NewService(&http.Client{Timeout: 12 * time.Second})
	h, err := hub.NewHub(cfg, st, appClient, ws, weatherSvc)
	if err != nil {
		logf("ERROR", "初始化 Hub 失败：%v", err)
		os.Exit(1)
	}

	ws.OnAuthenticated(func() { h.OnAuthenticated(context.Background()) })
	ws.OnDisconnected(func(reason string) { h.OnDisconnected(reason) })
	ws.OnReconnecting(func(attempt int) { h.OnReconnecting(attempt) })
	ws.OnMessageText(func(frame *aibot.WsFrame) { h.OnText(context.Background(), frame) })
	ws.OnMessageImage(func(frame *aibot.WsFrame) { h.OnUnsupported(context.Background(), frame) })
	ws.OnMessageMixed(func(frame *aibot.WsFrame) { h.OnUnsupported(context.Background(), frame) })
	ws.OnMessageVoice(func(frame *aibot.WsFrame) { h.OnUnsupported(context.Background(), frame) })
	ws.OnMessageFile(func(frame *aibot.WsFrame) { h.OnUnsupported(context.Background(), frame) })
	ws.OnMessageVideo(func(frame *aibot.WsFrame) { h.OnUnsupported(context.Background(), frame) })
	ws.OnEventEnterChat(func(frame *aibot.WsFrame) { h.OnEnterChat(context.Background(), frame) })
	ws.OnError(func(err error) { logf("WARNING", "长连接错误：%v", err) })

	// 微信测试公众号自定义菜单（仅作为 H5 入口）：配置齐全时异步同步，失败不阻塞主服务。
	if cfg.WXMPReady() {
		svc := portal.NewService(cfg.WXMPAppID, cfg.WXMPAppSecret, cfg.WXMPMenuURL, cfg.WXMPMenuName)
		svc.H5BaseURL = cfg.H5BaseURL
		svc.Token = cfg.WXMPToken
		go func() {
			ctx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
			defer cancel()
			if err := svc.SyncMenu(ctx, st, cfg.WXMPMenuForce); err != nil {
				logf("WARNING", "微信测试公众号菜单同步失败：%v", err)
				return
			}
			logf("INFO", "微信测试公众号菜单已就绪：%s → %s", cfg.WXMPMenuName, cfg.WXMPMenuURL)
		}()
	} else if cfg.WXMPAppID != "" || cfg.WXMPAppSecret != "" {
		logf("WARNING", "微信测试公众号配置不完整（需要 WXMP_APPID/WXMP_APPSECRET 及 WXMP_MENU_URL 或 H5_BASE_URL），已跳过菜单同步")
	}

	server := web.New(cfg, h)
	addr := net.JoinHostPort(cfg.HTTPHost, strconv.Itoa(cfg.HTTPPort))
	httpSrv := &http.Server{
		Addr:              addr,
		Handler:           server.Handler(),
		ReadHeaderTimeout: 10 * time.Second,
	}
	httpErr := make(chan error, 1)
	go func() {
		logf("INFO", "HTTP 管理接口已监听 %s（/healthz）", addr)
		if err := httpSrv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			httpErr <- err
		}
	}()

	ctx, cancel := context.WithCancel(context.Background())
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		h.SchedulerLoop(ctx)
	}()
	h.TouchHeartbeat()

	ws.Connect()

	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, os.Interrupt, syscall.SIGTERM)
	exitCode := 0
	select {
	case <-sigCh:
	case err := <-httpErr:
		logf("ERROR", "HTTP 服务异常退出：%v", err)
		exitCode = 1
	}

	logf("INFO", "正在停止服务…")
	cancel()
	wg.Wait()
	shutdownCtx, shutdownCancel := context.WithTimeout(context.Background(), 5*time.Second)
	_ = httpSrv.Shutdown(shutdownCtx)
	shutdownCancel()
	func() {
		defer func() { _ = recover() }()
		ws.Disconnect()
	}()
	_ = st.Close()
	logf("INFO", "服务已停止")
	os.Exit(exitCode)
}
