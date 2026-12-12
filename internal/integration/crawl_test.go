package integration_test

import (
	"bytes"
	"log"
	"net/http"
	"strings"
	"testing"
)

// crawlPanel answers the panel endpoints the screens reach that the base
// harness and the client fake do not.
func crawlPanel(f *fakeClients) func(http.ResponseWriter, *http.Request) bool {
	return func(w http.ResponseWriter, r *http.Request) bool {
		switch {
		case r.URL.Path == "/inbounds/list/slim":
			reply(w, []any{
				map[string]any{"id": 1, "remark": "main", "protocol": "vless", "port": 443, "enable": true},
				map[string]any{"id": 2, "remark": "<b>old</b>", "protocol": "trojan", "port": 8443, "enable": false},
			})
			return true
		case strings.HasPrefix(r.URL.Path, "/inbounds/setEnable/"):
			reply(w, nil)
			return true
		case r.URL.Path == "/xray/outbound-subs" && r.Method == "GET":
			reply(w, []any{map[string]any{"id": 7, "remark": "机场 & co", "url": "https://sub.test/x", "enabled": true, "outboundCount": 3, "lastUpdated": 1700000000}})
			return true
		case strings.HasPrefix(r.URL.Path, "/xray/outbound-subs/"):
			reply(w, []any{map[string]any{"tag": "n1"}})
			return true
		case r.URL.Path == "/xray/testOutbounds":
			reply(w, []any{map[string]any{"tag": "A", "success": true, "delay": 12}, map[string]any{"tag": "B", "success": false, "error": "timeout <5s>"}})
			return true
		case r.URL.Path == "/xray/balancer/override" || strings.HasPrefix(r.URL.Path, "/xray/balancer"):
			reply(w, nil)
			return true
		case r.URL.Path == "/setting/defaultSettings":
			reply(w, map[string]any{"subEnable": true, "subURI": "https://sub.example/sub/"})
			return true
		case strings.HasPrefix(r.URL.Path, "/clients/subLinks/"):
			reply(w, []string{"vless://uuid@host:443#alice"})
			return true
		}
		return f.serve(w, r)
	}
}

// Every screen reachable by tapping must keep the invariants checkScreen and
// the dead-end check enforce, and no tap may panic or call the panel in a way
// the bot was not written for.
func TestEveryReachableScreenIsWellFormed(t *testing.T) {
	var logs bytes.Buffer
	prev := log.Writer()
	log.SetOutput(&logs)
	t.Cleanup(func() { log.SetOutput(prev) })

	f := newFakeClients()
	h := newHarness(t, initial, crawlPanel(f))
	// A pending draft so the config screens have something to show.
	h.retarget(1, 1, "B")

	type tapKey struct{ title, label string }
	seen := map[tapKey]bool{}
	type pending struct {
		msg         int
		data, label string
	}
	var queue []pending
	enqueue := func(s screen) {
		title, _, _ := strings.Cut(s.Text, "\n")
		for _, row := range s.Markup.Rows {
			for _, b := range row {
				k := tapKey{title, b.Text}
				// Restarting sleeps for the core; once is enough.
				if seen[k] || (strings.Contains(b.CallbackData, "restart_go") && seen[tapKey{"", "restart"}]) {
					continue
				}
				if strings.Contains(b.CallbackData, "restart_go") {
					seen[tapKey{"", "restart"}] = true
				}
				seen[k] = true
				queue = append(queue, pending{s.MessageID, b.CallbackData, b.Text})
			}
		}
	}
	for _, title := range []string{"🔀 路由", "📡 出站", "🚪 入站", "🧪 路由测试", "⚙️ 配置", "👥 客户端", "📊 状态"} {
		h.send(1, title)
		enqueue(h.last(1))
	}
	h.send(1, "/start")
	h.send(1, "alice@x.test")
	enqueue(h.last(1))

	taps := 0
	for len(queue) > 0 && taps < 400 {
		p := queue[0]
		queue = queue[1:]
		before := len(h.screens)
		h.tap(1, p.msg, p.data)
		taps++
		h.mu.Lock()
		fresh := append([]screen(nil), h.screens[before:]...)
		h.mu.Unlock()
		for _, s := range fresh {
			if !s.Toast && s.ChatID == 1 {
				enqueue(s)
			}
		}
	}
	if taps < 60 {
		t.Fatalf("crawl reached only %d buttons", taps)
	}
	if strings.Contains(logs.String(), "panic") {
		t.Fatalf("a tap panicked:\n%s", logs.String())
	}
	t.Logf("tapped %d buttons", taps)
}
