package integration_test

import (
	"encoding/json"
	"net/http"
	"strings"
	"sync"
	"testing"
)

func TestDomainEditingKeepsScopeAndHandlesZeroChanges(t *testing.T) {
	const before = `"domain":["domain:a.test"]`
	tpl := strings.Replace(initial, before, before+`,"port":"443","user":["alice"],"enabled":false,"comment":"private-note","ruleTag":"route-a"`, 1)
	h := newHarness(t, tpl, nil)
	h.openRule(1, 1)
	h.press(1, "管理域名")
	for _, s := range []string{"a.test", "已停用", "443", "alice", "先添加再移除"} {
		h.contains(1, s)
	}
	if strings.Contains(h.last(1).Text, "所有流量") || button(h.last(1), "移除 1") != "" {
		t.Fatal("last item is protected")
	}
	h.press(1, "添加域名")
	h.press(1, "更多写法")
	h.contains(1, "regexp:")
	h.press(1, "收起说明")
	h.send(1, "，、")
	h.contains(1, "未读到")
	h.send(1, "a.test")
	h.contains(1, "已存在")
	h.send(1, "a.test good.test good.test")
	h.contains(1, "跳过 2")
	h.press(1, "继续编辑")
	old := h.last(1)
	h.press(1, "移除 2")
	h.contains(1, "无需提交")
	if button(h.last(1), "查看改动") != "" || h.manager.PendingCount() != 0 {
		t.Fatal("zero change offers commit")
	}
	h.tap(1, old.MessageID, button(old, "移除 1"))
	h.contains(1, "刷新")
	r := h.draftRules()[0]
	if r["enabled"] != false || r["port"] != "443" || r["user"].([]any)[0] != "alice" || r["domain"].([]any)[0] != "domain:a.test" || h.writes != 0 {
		t.Fatalf("wrong rule or live write: %+v", r)
	}
}

func TestFindAndRemoveLongDomainOnLaterPage(t *testing.T) {
	const prefix = "domain:long-prefix-shared-by-many-sites-"
	values := []string{}
	for _, s := range []string{"a", "b", "c", "d", "e", "f", "g", "h"} {
		values = append(values, prefix+s+".test")
	}
	raw := mustJSONValues(t, values)
	tpl := strings.Replace(initial, `["domain:a.test"]`, string(raw), 1)
	h := newHarness(t, tpl, nil)
	h.send(1, "/rules")
	h.press(1, "🔍 筛选")
	h.send(1, "sites-H.test")
	h.contains(1, "sites-h.test")
	h.pressPrefix(1, "1. ")
	h.press(1, "管理域名")
	if button(h.last(1), "移除 7") != "" {
		t.Fatal("item outside page")
	}
	h.press(1, "下一页 →")
	h.contains(1, "sites-h.test")
	if first, second := button(h.last(1), "移除 7"), button(h.last(1), "移除 8"); first == "" || second == "" || first == second {
		t.Fatal("ambiguous removal controls")
	}
	h.press(1, "移除 8")
	h.contains(1, "sites-h.test")
	if got, _ := json.Marshal(h.draftRules()[0]["domain"]); string(got) != string(mustJSONValues(t, values[:7])) {
		t.Fatalf("wrong removal: %s", got)
	}
	h.press(1, "继续编辑")
	h.press(1, "← 返回详情")
	h.press(1, "← 返回列表")
	h.contains(1, "没有匹配的规则")
}

func mustJSONValues(t *testing.T, v []string) []byte {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestRuleContextAndDeletionScope(t *testing.T) {
	for _, tc := range []struct{ field, button, want, absent string }{
		{`"source":["192.0.2.1"]`, "删除整条", "192.0.2.1", "无匹配条件"},
		{`"network":"udp"`, "", "不影响 TCP", "所有流量"},
		{`"ip":["192.0.2.2"]`, "管理 IP", "192.0.2.2", "管理域名"},
		{`"domain":["full:a.test"],"ip":["192.0.2.2"]`, "管理域名", "本页只改域名", "匹配所有"},
	} {
		t.Run(tc.want, func(t *testing.T) {
			h := newHarness(t, strings.Replace(initial, `"domain":["domain:a.test"]`, tc.field, 1), nil)
			h.openRule(1, 1)
			if tc.button != "" {
				h.press(1, tc.button)
			}
			h.contains(1, tc.want)
			if strings.Contains(h.last(1).Text, tc.absent) {
				t.Fatal(h.last(1).Text)
			}
		})
	}
}

func TestExactProbeHostPortAndRetry(t *testing.T) {
	var mu sync.Mutex
	var requests []string
	h := newHarness(t, initial, func(w http.ResponseWriter, r *http.Request) bool {
		if r.URL.Path != "/xray/routeTest" {
			return false
		}
		_ = r.ParseForm()
		mu.Lock()
		requests = append(requests, r.Form.Get("domain")+"|"+r.Form.Get("ip")+"|"+r.Form.Get("port"))
		mu.Unlock()
		reply(w, map[string]any{"matched": true, "outboundTag": "A"})
		return true
	})
	h.send(1, "/test www.Example.com")
	h.send(1, "https://www.example.com:8443/private?token=fake")
	h.press(1, "🧪 测试走哪个出站")
	h.contains(1, "端口 8443")
	h.press(1, "🔄 再测一次")
	h.send(1, "/test https://[2001:db8::2]:9443/path")
	h.send(1, "/test https://host.test:65536")
	h.contains(1, "65535")
	mu.Lock()
	defer mu.Unlock()
	if got := strings.Join(requests, ","); got != "www.example.com||443,www.example.com||8443,www.example.com||8443,|2001:db8::2|9443" {
		t.Fatal(got)
	}
}
