package web

import (
	"context"
	"encoding/xml"
	"fmt"
	"io"
	"log"
	"net/http"
	"strings"
	"time"

	"github.com/hongdou9022/wecom-hub/internal/hub"
)

type wxMPInbound struct {
	ToUserName   string `xml:"ToUserName"`
	FromUserName string `xml:"FromUserName"`
	CreateTime   int64  `xml:"CreateTime"`
	MsgType      string `xml:"MsgType"`
	Content      string `xml:"Content"`
	Event        string `xml:"Event"`
	EventKey     string `xml:"EventKey"`
}

func wxMPCDATA(v string) string {
	return "<![CDATA[" + strings.ReplaceAll(v, "]]>", "]]]]><![CDATA[>") + "]]>"
}

func wxMPTextXML(to, from, content string) string {
	return fmt.Sprintf("<xml><ToUserName>%s</ToUserName><FromUserName>%s</FromUserName><CreateTime>%d</CreateTime><MsgType><![CDATA[text]]></MsgType><Content>%s</Content></xml>",
		wxMPCDATA(to), wxMPCDATA(from), time.Now().Unix(), wxMPCDATA(content))
}

func (s *Server) wxMPVerify(w http.ResponseWriter, r *http.Request) {
	if s.WXMP == nil || !s.WXMP.CallbackReady() {
		http.Error(w, "callback not configured", http.StatusServiceUnavailable)
		return
	}
	q := r.URL.Query()
	signature := q.Get("signature")
	timestamp := q.Get("timestamp")
	nonce := q.Get("nonce")
	echostr := q.Get("echostr")
	if !s.WXMP.VerifySignature(signature, timestamp, nonce) {
		log.Printf("[wxmp] 回调 GET 签名校验失败 timestamp=%s nonce=%s", timestamp, nonce)
		http.Error(w, "invalid signature", http.StatusForbidden)
		return
	}
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	_, _ = io.WriteString(w, echostr)
}

func (s *Server) wxMPBoundUser(openid string) string {
	uid, ok := s.Store.LookupWXUser(strings.TrimSpace(openid))
	if !ok || uid == "" {
		return ""
	}
	if s.Store.GetH5User(uid) == nil {
		return ""
	}
	return uid
}

func (s *Server) wxMPMessage(w http.ResponseWriter, r *http.Request) {
	if s.WXMP == nil || !s.WXMP.CallbackReady() {
		http.Error(w, "callback not configured", http.StatusServiceUnavailable)
		return
	}
	q := r.URL.Query()
	if !s.WXMP.VerifySignature(q.Get("signature"), q.Get("timestamp"), q.Get("nonce")) {
		log.Printf("[wxmp] 回调 POST 签名校验失败 timestamp=%s", q.Get("timestamp"))
		http.Error(w, "invalid signature", http.StatusForbidden)
		return
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	if err != nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	var in wxMPInbound
	if err := xml.Unmarshal(body, &in); err != nil {
		log.Printf("[wxmp] 解析回调 XML 失败：%v", err)
		http.Error(w, "bad xml", http.StatusBadRequest)
		return
	}
	fromOpenID := strings.TrimSpace(in.FromUserName)
	toOpenID := strings.TrimSpace(in.ToUserName)
	if fromOpenID == "" || toOpenID == "" {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}

	reply := ""
	switch strings.ToLower(strings.TrimSpace(in.MsgType)) {
	case "event":
		switch strings.ToLower(strings.TrimSpace(in.Event)) {
		case "subscribe":
			reply = hub.WXMPWelcome
		case "click":
			if strings.EqualFold(strings.TrimSpace(in.EventKey), "TODAY_BRIEF") {
				uid := s.wxMPBoundUser(fromOpenID)
				if uid == "" {
					reply = hub.WXMPBindGuide
				} else {
					reply = s.Hub.FormatTodayBrief(uid)
				}
			}
		}
	case "text":
		uid := s.wxMPBoundUser(fromOpenID)
		text := strings.TrimSpace(in.Content)
		if uid == "" {
			reply = hub.WXMPBindGuide
			break
		}
		if hub.IsWXMPWeatherCommand(text) {
			// Passive reply acknowledges immediately; the weather result is completed via
			// customer-service message inside the 48h interaction window (a reply, not a push).
			go s.wxMPWeatherFollowup(fromOpenID)
			reply = "☀️ 正在为你查询天气，请稍候…"
			break
		}
		reply = s.Hub.HandleWXMPText(r.Context(), uid, text)
	}

	w.Header().Set("Content-Type", "application/xml; charset=utf-8")
	if reply == "" {
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, "success")
		return
	}
	_, _ = io.WriteString(w, wxMPTextXML(fromOpenID, toOpenID, reply))
}

func (s *Server) wxMPWeatherFollowup(openid string) {
	defer func() {
		if rec := recover(); rec != nil {
			log.Printf("[wxmp] 天气查询异常：%v", rec)
		}
	}()
	ctx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
	defer cancel()
	text, err := s.Hub.BuildWeatherDigest(ctx, "☀️ 天气速报")
	if err != nil {
		text = "❌ 查询天气失败：" + err.Error()
	}
	if text == "" {
		text = "暂时没有可查询的天气城市，请先在小云助手面板配置天气。"
	}
	if err := s.WXMP.SendCustomText(ctx, openid, text); err != nil {
		log.Printf("[wxmp] 发送天气客服消息失败：%v", err)
	}
}
