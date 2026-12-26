package web

import (
	"fmt"
	"html"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/hongdou9022/wecom-hub/internal/store"
)

func receiptShell(css, body, script string) string {
	return fmt.Sprintf(`<!doctype html>
<html lang="zh-CN"><head><meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1, viewport-fit=cover">
<title>提醒回执 · 小云助手</title>
<style>
  *{box-sizing:border-box;-webkit-tap-highlight-color:transparent}
  body{margin:0;background:#f4f5f9;font-family:-apple-system,BlinkMacSystemFont,"PingFang SC","Microsoft YaHei",sans-serif;color:#1f2430;}
  .topbar{background:#fff;height:54px;display:flex;align-items:center;justify-content:center;font-size:17px;font-weight:600;border-bottom:1px solid #eef0f5;}
  .wrap{max-width:420px;margin:0 auto;padding:34px 20px 28px;}
  .card{background:#fff;border-radius:20px;padding:30px 22px 24px;box-shadow:0 6px 24px rgba(31,36,48,.06);text-align:center;}
  .icon{width:64px;height:64px;border-radius:50%%;margin:0 auto 16px;display:flex;align-items:center;justify-content:center;font-size:30px;background:#f1edff;}
  .icon.ok{background:#e8f8ee;}
  .label{font-size:13px;color:#8a90a3;margin-bottom:10px;letter-spacing:.5px;}
  .content{font-size:20px;font-weight:700;line-height:1.5;word-break:break-word;margin:0 0 10px;}
  .hint{font-size:13px;color:#8a90a3;line-height:1.6;margin:0 0 22px;}
  .btn{display:block;width:100%%;height:48px;border:0;border-radius:14px;font-size:16px;font-weight:600;cursor:pointer;font-family:inherit;}
  .btn:disabled{opacity:.55;cursor:default;}
  .btn-primary{background:#6c4cff;color:#fff;box-shadow:0 6px 14px rgba(108,76,255,.22);}
  .btn-row{display:grid;grid-template-columns:1fr 1fr;gap:10px;margin-top:10px;}
  .btn-soft{background:#f4f2ff;color:#5b3df5;}
  .note{font-size:12px;color:#9aa0b4;margin-top:16px;line-height:1.6;}
  .time{font-size:13px;color:#5f6678;background:#f7f8fc;border-radius:12px;padding:10px 12px;margin-top:14px;}
  .err{color:#e5484d;}
  .toast{position:fixed;left:50%%;bottom:34px;transform:translateX(-50%%);background:rgba(31,36,48,.9);color:#fff;font-size:13px;padding:10px 16px;border-radius:12px;max-width:86%%;text-align:center;display:none;z-index:20;}
  %s
</style></head><body>
<div class="topbar">提醒回执</div>
<div class="wrap">%s</div>
<div class="toast" id="toast"></div>
%s
</body></html>`, css, body, script)
}

func receiptErrorPage(status int, title, message, detail string) string {
	detailHTML := ""
	if detail != "" {
		detailHTML = `<div class="time">` + html.EscapeString(detail) + `</div>`
	}
	body := fmt.Sprintf(`<div class="card">
<div class="icon">⚠️</div>
<div class="content err">%s</div>
<p class="hint">%s</p>
%s
</div>`, html.EscapeString(title), html.EscapeString(message), detailHTML)
	return receiptShell(".err{color:#e5484d}", body, "")
}

func receiptConfirmedPage(row *store.Reminder, whenText string, fresh bool) string {
	hint := "已确认收到，已记录你的确认，感谢反馈！"
	if !fresh {
		hint = "已确认收到，这条提醒已经确认过啦。"
	}
	whenLine := ""
	if whenText != "" {
		whenLine = `<div class="time">确认时间：` + html.EscapeString(whenText) + `</div>`
	}
	body := fmt.Sprintf(`<div class="card">
<div class="icon ok">✅</div>
<div class="label">小云助手 · 提醒回执</div>
<div class="content">%s</div>
<p class="hint">%s</p>
%s
</div>`, html.EscapeString(row.Content), html.EscapeString(hint), whenLine)
	return receiptShell("", body, "")
}

func receiptActionPage(row *store.Reminder) string {
	body := fmt.Sprintf(`<div class="card" id="card">
<div class="icon">🔔</div>
<div class="label">小云助手 · 提醒你</div>
<div class="content">%s</div>
<p class="hint" id="hint">请确认是否收到，也可以让我稍后再提醒你。</p>
<button class="btn btn-primary" id="confirmBtn" type="button">确认收到</button>
<div class="btn-row">
  <button class="btn btn-soft snooze" data-min="10" type="button">稍后 10 分钟</button>
  <button class="btn btn-soft snooze" data-min="60" type="button">稍后 1 小时</button>
</div>
<p class="note">稍后会停止本次提醒的催办，并在指定时间再提醒一次。</p>
</div>`, html.EscapeString(row.Content))
	script := `<script>
(function(){
  var card = document.getElementById('card');
  var confirmBtn = document.getElementById('confirmBtn');
  var snoozeBtns = card.querySelectorAll('.snooze');
  var toastTimer = null;
  function showErr(msg){
    var t = document.getElementById('toast');
    if (!t) return;
    t.textContent = msg;
    t.style.display = 'block';
    clearTimeout(toastTimer);
    toastTimer = setTimeout(function(){ t.style.display = 'none'; }, 2600);
  }
  function setBusy(busy){
    confirmBtn.disabled = busy;
    for (var i=0;i<snoozeBtns.length;i++) snoozeBtns[i].disabled = busy;
  }
  function token(){
    return location.pathname.split('/').filter(Boolean).pop();
  }
  function post(path, body){
    return fetch('/c/' + encodeURIComponent(token()) + path, {
      method: 'POST',
      headers: {'Content-Type': 'application/json'},
      body: JSON.stringify(body || {})
    }).then(function(r){ return r.json().catch(function(){ return {ok:false, error:'请求失败'}; }); });
  }
  function showSuccess(icon, title, hint, timeLine, okIcon){
    card.innerHTML = '';
    var ic = document.createElement('div');
    ic.className = 'icon' + (okIcon ? ' ok' : '');
    ic.textContent = icon;
    card.appendChild(ic);
    var lb = document.createElement('div');
    lb.className = 'label';
    lb.textContent = '小云助手 · 提醒回执';
    card.appendChild(lb);
    var tl = document.createElement('div');
    tl.className = 'content';
    tl.textContent = title;
    card.appendChild(tl);
    var hp = document.createElement('p');
    hp.className = 'hint';
    hp.textContent = hint;
    card.appendChild(hp);
    if (timeLine) {
      var tm = document.createElement('div');
      tm.className = 'time';
      tm.textContent = timeLine;
      card.appendChild(tm);
    }
  }
  confirmBtn.addEventListener('click', function(){
    if (confirmBtn.disabled) return;
    setBusy(true);
    post('/confirm', {}).then(function(res){
      if (!res.ok) { setBusy(false); showErr(res.error || '操作失败，请稍后再试'); return; }
      var content = res.content || '';
      showSuccess('✅', content, res.already ? '已确认收到，这条提醒已经确认过啦。' : '已确认收到，已记录你的确认，感谢反馈！',
        res.confirmed_text ? ('确认时间：' + res.confirmed_text) : '', true);
    }).catch(function(){ setBusy(false); showErr('网络异常，请稍后再试'); });
  });
  for (var i=0;i<snoozeBtns.length;i++) {
    snoozeBtns[i].addEventListener('click', function(){
      var min = parseInt(this.getAttribute('data-min'), 10) || 10;
      setBusy(true);
      post('/snooze', {minutes: min}).then(function(res){
        if (!res.ok) {
          if (res.confirmed) {
            showSuccess('✅', res.content || '', '已确认收到，这条提醒已经确认，无需稍后。',
              res.confirmed_text ? ('确认时间：' + res.confirmed_text) : '', true);
            return;
          }
          setBusy(false); showErr(res.error || '操作失败，请稍后再试'); return;
        }
        var label = res.minutes >= 60 ? (res.minutes / 60) + ' 小时' : res.minutes + ' 分钟';
        showSuccess('⏰', res.content || '', '好的，将在 ' + label + '后再次提醒你。本次提醒已停止催办。',
          res.due_text ? ('下次提醒：' + res.due_text) : '', false);
      }).catch(function(){ setBusy(false); showErr('网络异常，请稍后再试'); });
    });
  }
})();
</script>`
	return receiptShell("", body, script)
}

func (s *Server) writeHTML(w http.ResponseWriter, status int, page string) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_, _ = io.WriteString(w, page)
}

// confirmPage renders the receipt page. It no longer auto-confirms on GET:
// the member explicitly taps "确认收到" or a snooze button, which POST to the endpoints below.
func (s *Server) confirmPage(w http.ResponseWriter, r *http.Request) {
	token := strings.TrimSpace(r.PathValue("token"))
	var row *store.Reminder
	if token != "" {
		row, _ = s.Store.GetByConfirmToken(token)
	}
	if row == nil {
		s.writeHTML(w, http.StatusNotFound, receiptErrorPage(http.StatusNotFound, "链接无效", "没找到对应的提醒，可能链接不完整。", ""))
		return
	}
	if row.Status != "sent" {
		s.writeHTML(w, http.StatusBadRequest, receiptErrorPage(http.StatusBadRequest, "提醒还未发送", "这条提醒尚未发出，暂时不用确认。", row.Content))
		return
	}
	if row.ConfirmedAt != 0 {
		s.writeHTML(w, http.StatusOK, receiptConfirmedPage(row, s.Hub.FmtLocal(row.ConfirmedAt), false))
		return
	}
	s.writeHTML(w, http.StatusOK, receiptActionPage(row))
}

func (s *Server) confirmReceipt(w http.ResponseWriter, r *http.Request) {
	token := strings.TrimSpace(r.PathValue("token"))
	var row *store.Reminder
	if token != "" {
		row, _ = s.Store.GetByConfirmToken(token)
	}
	if row == nil {
		writeErr(w, "链接无效", http.StatusNotFound)
		return
	}
	if row.Status != "sent" {
		writeErr(w, "提醒还未发送", http.StatusBadRequest)
		return
	}
	if row.ConfirmedAt != 0 {
		writeJSON(w, http.StatusOK, map[string]any{
			"ok":             true,
			"already":        true,
			"content":        row.Content,
			"confirmed_at":   row.ConfirmedAt,
			"confirmed_text": s.Hub.FmtLocal(row.ConfirmedAt),
		})
		return
	}
	now := time.Now().Unix()
	s.Store.MarkConfirmed(row.ID, now)
	actor := row.TargetUserID
	if actor == "" {
		actor = "system"
	}
	s.Store.AddLog(actor, "reminder_confirm", fmt.Sprintf("#%d %s", row.ID, row.Content))
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":             true,
		"already":        false,
		"content":        row.Content,
		"confirmed_at":   now,
		"confirmed_text": s.Hub.FmtLocal(now),
	})
}

func (s *Server) snoozeReceipt(w http.ResponseWriter, r *http.Request) {
	token := strings.TrimSpace(r.PathValue("token"))
	var row *store.Reminder
	if token != "" {
		row, _ = s.Store.GetByConfirmToken(token)
	}
	if row == nil {
		writeErr(w, "链接无效", http.StatusNotFound)
		return
	}
	if row.Status != "sent" {
		writeErr(w, "提醒还未发送", http.StatusBadRequest)
		return
	}
	if row.ConfirmedAt != 0 {
		writeJSON(w, http.StatusConflict, map[string]any{
			"ok":             false,
			"confirmed":      true,
			"error":          "这条提醒已经确认过，无法再稍后",
			"content":        row.Content,
			"confirmed_text": s.Hub.FmtLocal(row.ConfirmedAt),
		})
		return
	}
	data, _ := readJSONMap(r)
	minutes := 10
	if raw, ok := data["minutes"]; ok {
		switch v := raw.(type) {
		case float64:
			minutes = int(v)
		case string:
			if n, err := strconv.Atoi(strings.TrimSpace(v)); err == nil {
				minutes = n
			}
		}
	}
	if minutes < 1 {
		minutes = 1
	}
	if minutes > 24*60 {
		writeErr(w, "稍后时间最长 24 小时", http.StatusBadRequest)
		return
	}
	now := s.Hub.Now().Unix()
	dueAt := now + int64(minutes)*60
	newID, err := s.Store.AddReminder(store.AddReminderParams{
		Creator:      row.Creator,
		TargetUserID: row.TargetUserID,
		TargetName:   row.TargetName,
		Content:      row.Content,
		DueAt:        dueAt,
		Repeat:       "",
		ChatType:     row.ChatType,
		ChatID:       row.ChatID,
	})
	if err != nil {
		writeErr(w, "稍后提醒失败："+err.Error(), http.StatusInternalServerError)
		return
	}
	s.Store.MarkConfirmed(row.ID, now)
	actor := row.TargetUserID
	if actor == "" {
		actor = "system"
	}
	s.Store.AddLog(actor, "reminder_snooze", fmt.Sprintf("#%d 稍后 %d 分钟（回执页，原 #%d）", newID, minutes, row.ID))
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":              true,
		"content":         row.Content,
		"minutes":         minutes,
		"new_reminder_id": newID,
		"due_at":          dueAt,
		"due_text":        s.Hub.FmtLocal(dueAt),
		"confirmed":       true,
	})
}
