package integration_test

import (
	"encoding/json"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
)

func (h *harness) draftRules() []map[string]any {
	h.t.Helper()
	st, err := h.manager.Pending()
	if err != nil {
		h.t.Fatal(err)
	}
	var tpl map[string]any
	_ = json.Unmarshal(st.Draft, &tpl)
	var out []map[string]any
	for _, r := range tpl["routing"].(map[string]any)["rules"].([]any) {
		out = append(out, r.(map[string]any))
	}
	return out
}

func (h *harness) pressPrefix(chat int64, prefix string) {
	h.t.Helper()
	s := h.last(chat)
	for _, row := range s.Markup.Rows {
		for _, b := range row {
			if strings.HasPrefix(b.Text, prefix) {
				h.tap(chat, s.MessageID, b.CallbackData)
				return
			}
		}
	}
	h.t.Fatalf("no button starting with %q on %q", prefix, s.Text)
}

// A domain sent as plain text can go straight into the rule that already
// sends traffic to the chosen outbound, instead of growing a new rule.
func TestDomainSentAsTextJoinsTheRuleForItsOutbound(t *testing.T) {
	h := newHarness(t, initial, nil)
	h.send(1, "https://www.New.test/path")
	h.press(1, "➕ 加入路由规则")
	h.contains(1, "流量走哪个出站")
	h.press(1, "B")
	h.contains(1, "domain:new.test")
	h.pressPrefix(1, "并入第 2 条")
	h.contains(1, "已暂存")
	rules := h.draftRules()
	if len(rules) != 3 {
		t.Fatalf("merge added a rule: %v", rules)
	}
	got, _ := json.Marshal(rules[1]["domain"])
	if string(got) != `["domain:b.test","domain:new.test"]` {
		t.Fatalf("rule 2 domains = %s", got)
	}
	// Sending it again finds it already there.
	h.send(1, "new.test")
	h.press(1, "➕ 加入路由规则")
	h.press(1, "B")
	h.contains(1, "第 2 条已经包含")
}

func TestIPSentAsTextBecomesANewIPRule(t *testing.T) {
	h := newHarness(t, initial, nil)
	h.send(1, "1.2.3.4")
	h.press(1, "➕ 加入路由规则")
	h.press(1, "A")
	h.pressPrefix(1, "新建在第 4 位")
	h.contains(1, "已暂存")
	rules := h.draftRules()
	if len(rules) != 4 || rules[3]["outboundTag"] != "A" {
		t.Fatalf("rules = %v", rules)
	}
	if got, _ := json.Marshal(rules[3]["ip"]); string(got) != `["1.2.3.4"]` {
		t.Fatalf("ip = %s", got)
	}
}

// A typo used to be staged as-is and only surface when Xray refused to start.
func TestInvalidMatchValuesAreRefusedBeforeStaging(t *testing.T) {
	h := newHarness(t, initial, nil)
	h.send(1, "/rules")
	h.press(1, "+ 新增规则")
	h.press(1, "A")
	h.press(1, "IP / 网段")
	h.send(1, "10.0.0.0/8 not-an-ip")
	h.contains(1, "not-an-ip")
	if _, err := h.manager.Pending(); err == nil {
		t.Fatal("an invalid value was staged")
	}
	// The question stays open: the corrected answer goes straight through.
	h.send(1, "10.0.0.0/8，192.168.1.1")
	h.contains(1, "放在哪里")
	h.press(1, "末尾")
	rules := h.draftRules()
	if got, _ := json.Marshal(rules[3]["ip"]); string(got) != `["10.0.0.0/8","192.168.1.1"]` {
		t.Fatalf("ip = %s", got)
	}

	h.openRule(1, 1)
	h.press(1, "改匹配值")
	h.press(1, "+ 添加值")
	h.send(1, "1.1.1.1")
	h.contains(1, "IP 请用 IP 规则")
}

// Pressing ↑ repeatedly walks a rule up, one step per press, without having
// to find it in the list again; the top is reported, not an error screen.
func TestMovingARuleStaysOnIt(t *testing.T) {
	h := newHarness(t, initial, nil)
	h.openRule(1, 3)
	h.press(1, "↑ 上移")
	h.contains(1, "已移到第 2 位")
	h.contains(1, "c.test")
	h.press(1, "↑ 上移")
	h.contains(1, "已移到第 1 位")
	screen := h.last(1)
	h.press(1, "↑ 上移")
	h.contains(1, "已经是第一条了")
	if h.last(1).Text != screen.Text {
		t.Fatal("a refused move changed the screen")
	}
	if rules := h.draftRules(); rules[0]["outboundTag"] != "C" {
		t.Fatalf("rules = %v", rules)
	}
}

// "Next" with nothing selected used to offer a button that selected the
// nonexistent inbound 0, and creating the client then failed.
func TestNewClientNeedsAnInboundWithoutInventingOne(t *testing.T) {
	f := newFakeClients()
	h := newHarness(t, initial, f.serve)
	h.send(1, "👥 客户端")
	h.press(1, "+ 新增客户端")
	h.send(1, "carol")
	h.press(1, "✅ main · vless:443")
	h.press(1, "✅ backup · trojan:8443")
	h.press(1, "下一步 →")
	h.contains(1, "至少要选一个入站")
	h.press(1, "▫️ backup · trojan:8443")
	h.press(1, "下一步 →")
	h.press(1, "不限")
	h.press(1, "30 天")
	h.press(1, "✅ 创建")
	h.contains(1, "已创建")
	if got := f.inbound["carol"]; len(got) != 1 || got[0] != 2 {
		t.Fatalf("attached to %v", got)
	}
}

// A second tap on a button whose work is still running must not run it again.
func TestDoubleTapRunsTheActionOnce(t *testing.T) {
	f := newFakeClients()
	entered, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	var deletes int
	var mu sync.Mutex
	h := newHarness(t, initial, func(w http.ResponseWriter, r *http.Request) bool {
		if strings.HasPrefix(r.URL.Path, "/clients/del/") {
			mu.Lock()
			deletes++
			mu.Unlock()
			once.Do(func() { close(entered) })
			<-release
		}
		return f.serve(w, r)
	})
	h.openClient(1, "alice")
	h.press(1, "🗑 删除")
	confirm := h.last(1)
	data := button(confirm, "🗑 确认删除")
	done := make(chan struct{})
	go func() { defer close(done); h.tap(1, confirm.MessageID, data) }()
	waitFor(t, entered)
	h.tap(1, confirm.MessageID, data)
	h.contains(1, "正在处理")
	close(release)
	waitFor(t, done)
	if deletes != 1 {
		t.Fatalf("deleted %d times", deletes)
	}
	if _, ok := h.store.DeletedClient("alice"); !ok {
		t.Fatal("the undo record was lost")
	}
}

// A failure on a button press shows over the screen, which stays usable.
func TestButtonErrorIsAPopupOverAnIntactScreen(t *testing.T) {
	h := newHarness(t, initial, func(w http.ResponseWriter, r *http.Request) bool {
		switch r.URL.Path {
		case "/inbounds/list/slim":
			reply(w, []any{map[string]any{"id": 1, "remark": "入口", "enable": true}})
			return true
		case "/inbounds/setEnable/1":
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{"success": false, "msg": "database is locked"})
			return true
		}
		return false
	})
	h.send(1, "🚪 入站")
	h.press(1, "⏸ 停用 入口")
	before := len(h.screens)
	h.press(1, "确认停用")
	h.mu.Lock()
	after := h.screens[before:]
	h.mu.Unlock()
	if len(after) != 1 || !after[0].Alert || !strings.Contains(after[0].Text, "database is locked") {
		t.Fatalf("want one alert, got %+v", after)
	}
	// Telegram refuses a late answer; the error must then arrive as a message.
	h.refuseAnswers.Store(true)
	h.press(1, "确认停用")
	h.contains(1, "database is locked")
	if s := h.last(1); button(s, "↩️ 返回入站") == "" {
		t.Fatalf("error message offers no way back: %+v", s.Markup.Rows)
	}
}

// The main menu is buttons, and opening a module from it edits that message
// rather than piling up a new one.
func TestMainMenuOpensModulesInPlace(t *testing.T) {
	h := newHarness(t, initial, nil)
	h.send(1, "/start")
	if len(h.last(1).Markup.Reply) == 0 {
		t.Fatal("/start did not install the keyboard")
	}
	h.send(1, "/status")
	h.press(1, "← 主菜单")
	menu := h.last(1)
	h.press(1, "🔀 路由")
	if got := h.last(1); got.MessageID != menu.MessageID || !strings.Contains(got.Text, "路由规则") {
		t.Fatalf("module opened as %+v, want an edit of message %d", got, menu.MessageID)
	}
}

func TestCancellingAnOfferRemovesIt(t *testing.T) {
	h := newHarness(t, initial, nil)
	h.send(1, "example.com")
	offer := h.last(1)
	h.press(1, "✕ 取消")
	if len(h.deleted) != 1 || h.deleted[0] != offer.MessageID {
		t.Fatalf("deleted %v, want the offer %d", h.deleted, offer.MessageID)
	}
}

// Text the bot cannot place gets the menu, not a dead end.
func TestUnrecognisedTextOffersTheMenu(t *testing.T) {
	h := newHarness(t, initial, nil)
	h.send(1, "hello there")
	h.contains(1, "没认出")
	if button(h.last(1), "🔀 路由") == "" {
		t.Fatal("no menu offered")
	}
}

// A slow step started by typed text shows a placeholder; if it then fails, the
// error takes the placeholder's place instead of leaving it behind.
func TestFailedTypedStepReplacesItsPlaceholder(t *testing.T) {
	h := newHarness(t, initial, func(w http.ResponseWriter, r *http.Request) bool {
		if r.URL.Path == "/xray/outbound-subs/parse" {
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{"success": false, "msg": "unsupported format"})
			return true
		}
		return false
	})
	h.send(1, "📡 出站")
	h.press(1, "📥 订阅管理")
	h.press(1, "+ 添加订阅")
	h.send(1, "https://sub.test/list")
	got := h.last(1)
	if !strings.Contains(got.Text, "unsupported format") || got.Method != "editMessageText" {
		t.Fatalf("error arrived as %s %q, want an edit of the placeholder", got.Method, got.Text)
	}
}

func TestQuickMergeReadsOncePerTapAndProbesTheAddedDomain(t *testing.T) {
	tpl := strings.Replace(initial, `["domain:b.test"]`, `["domain:b.test","domain:b2.test","domain:b3.test"]`, 1)
	var h *harness
	route := routeFirstMatch(&h)
	var reads atomic.Int32
	h = newHarness(t, tpl, func(w http.ResponseWriter, r *http.Request) bool {
		if r.URL.Path == "/xray/" {
			reads.Add(1)
		}
		return route(w, r)
	})
	h.send(1, "x.a.test")
	for _, prefix := range []string{"➕ 加入路由规则", "B", "并入第 2 条"} {
		h.pressPrefix(1, prefix)
		if n := reads.Swap(0); n != 1 {
			t.Fatalf("%s read the template %d times", prefix, n)
		}
	}
	h.contains(1, "已暂存")
	h.apply(1)
	h.contains(1, "2/3 通过")
	h.contains(1, "取样 x.a.test → <b>A</b>，期望 <b>B</b>")
}

func TestMovedIPRuleCanMoveBackAndAcceptAMerge(t *testing.T) {
	tpl := strings.Replace(initial, `"domain":["domain:b.test"]`, `"ip":["192.0.2.100"]`, 1)
	h := newHarness(t, tpl, nil)
	h.openRule(1, 2)
	h.press(1, "↑ 上移")
	h.contains(1, "192.0.2.100")
	h.press(1, "↓ 下移")
	h.contains(1, "已移到第 2 位")
	h.press(1, "↑ 上移")
	h.send(1, "192.0.2.0/24")
	if button(h.last(1), "🧪 测试走哪个出站") != "" {
		t.Fatal("cannot route-test an entire network")
	}
	h.press(1, "➕ 加入路由规则")
	h.press(1, "B")
	h.pressPrefix(1, "并入第 1 条")
	if got, _ := json.Marshal(h.draftRules()[0]["ip"]); string(got) != `["192.0.2.100","192.0.2.0/24"]` {
		t.Fatalf("unexpected IP merge: %s", got)
	}
	h.send(1, "/test")
	h.send(1, "192.0.2.0/24")
	h.contains(1, "具体 IP")
	h.send(1, "192.0.2.100")
	h.contains(1, "→ 走")
}

func TestInvalidMatchersNeverReachTheDraft(t *testing.T) {
	h := newHarness(t, initial, nil)
	h.openRule(1, 1)
	h.press(1, "改匹配值")
	h.press(1, "+ 添加值")
	for _, bad := range []string{"regexp:(", "ext::", "ext:list.dat:", "ext::group"} {
		h.send(1, "new.test "+bad)
		h.contains(1, "这些值用不了")
		if _, err := h.manager.Pending(); err == nil {
			t.Fatalf("invalid batch staged for %s", bad)
		}
	}
	h.send(1, "a.test new.test new.test regexp:^a{2,4}")
	h.contains(1, "已暂存")
	if got, _ := json.Marshal(h.draftRules()[0]["domain"]); string(got) != `["domain:a.test","domain:new.test","regexp:^a{2,4}"]` {
		t.Fatalf("duplicate or damaged matchers: %s", got)
	}
}
