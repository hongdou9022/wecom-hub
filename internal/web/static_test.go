package web

import (
	"regexp"
	"strings"
	"testing"

	"github.com/hongdou9022/wecom-hub/app/static"
)

func TestIndexHTMLUsesCustomModalAndAnniversaryFields(t *testing.T) {
	html := string(static.IndexHTML)
	if html == "" {
		t.Fatal("embedded index.html is empty")
	}
	native := regexp.MustCompile(`(?m)(^|[^A-Za-z0-9_$.])(confirm|prompt|alert)\s*\(`)
	if loc := native.FindStringIndex(html); loc != nil {
		start := loc[0] - 30
		if start < 0 {
			start = 0
		}
		end := loc[1] + 30
		if end > len(html) {
			end = len(html)
		}
		t.Fatalf("found native dialog call near: %q", html[start:end])
	}
	mustContain := []string{
		`id="modalMask"`,
		`id="pickerMask"`,
		`function uiConfirm`,
		`function uiPrompt`,
		`data-picker="datetime"`,
		`data-picker="date"`,
		`data-picker="time"`,
		`id="annivYear" type="text" inputmode="numeric"`,
		`id="annivLunar"`,
		`id="annivMonth"`,
		`id="annivDay"`,
		`id="annivLeapHint"`,
		`id="annivTime"`,
		`id="annivRemind"`,
		`id="todoTime"`,
		`向我推送`,
		`只填日期不填时间不推送`,
	}
	for _, s := range mustContain {
		if !strings.Contains(html, s) {
			t.Errorf("index.html missing %q", s)
		}
	}
	for _, s := range []string{`向全员推送`, `annivLunarYear`, `annivCalType`, `annivLeapWrap`, `id="annivLeap"`, `type="date"`, `type="time"`, `type="datetime-local"`} {
		if strings.Contains(html, s) {
			t.Errorf("index.html should not contain %q", s)
		}
	}
}
