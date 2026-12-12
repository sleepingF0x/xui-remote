package integration_test

import (
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sleepingF0x/xui-remote/internal/txn"
)

func TestKeepNeverReissuesRollbackForAnOldVersion(t *testing.T) {
	h := newHarness(t, initial, nil, txn.WithConfirmWindow(5*time.Minute))
	h.retarget(1, 1, "B")
	h.apply(1)
	first := h.last(1)
	h.retarget(1, 2, "C")
	h.apply(1)
	second := h.last(1)
	before := h.liveJSON()
	pending, ok := h.manager.Awaiting()
	if !ok || button(first, "✅ 保留改动") == "" || button(second, "回滚这次改动") == "" {
		t.Fatal("expected two reports with a confirmation window")
	}
	h.tap(1, first.MessageID, button(first, "✅ 保留改动"))
	old := h.message(1, first.MessageID)
	if button(old, "回滚这次改动") != "" || button(old, "🕓 配置快照") == "" || old.Text != first.Text {
		t.Fatal("stale report should only offer navigation and preserve its text")
	}
	h.tap(1, first.MessageID, button(first, "回滚这次改动"))
	h.contains(1, "失效")
	if now, ok := h.manager.Awaiting(); !ok || now.SnapshotID != pending.SnapshotID || !sameJSON(t, before, h.liveJSON()) {
		t.Fatal("old report affected the newer change")
	}
	h.tap(1, second.MessageID, button(second, "✅ 保留改动"))
	kept := h.message(1, second.MessageID)
	if button(kept, "✅ 保留改动") != "" || button(kept, "回滚这次改动") != button(second, "回滚这次改动") {
		t.Fatal("keep must remove only its own button without regenerating the others")
	}
}

func TestStoppedApplyExplainsTheConfirmationException(t *testing.T) {
	h := newHarness(t, initial, nil, txn.WithConfirmWindow(5*time.Minute))
	h.xray = "stop"
	h.retarget(1, 1, "C")
	h.send(1, "/apply")
	h.contains(1, "不进入确认期")
	h.press(1, "✅ 确认提交")
	if _, ok := h.manager.Awaiting(); ok || h.restarts != 0 || button(h.last(1), "✅ 保留改动") != "" {
		t.Fatal("stopped core was restarted or put on probation")
	}
}

func TestVerificationLeavesRollbackConfirmationInPlace(t *testing.T) {
	entered, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	releaseProbe := sync.OnceFunc(func() { close(release) })
	defer releaseProbe()
	h := newHarness(t, initial, func(w http.ResponseWriter, r *http.Request) bool {
		if r.URL.Path == "/xray/routeTest" {
			once.Do(func() {
				close(entered)
				<-release
			})
		}
		return false
	}, txn.WithConfirmWindow(5*time.Minute))
	// The last rule has no unchanged rules below it to probe before apply.
	h.retarget(1, 3, "B")
	h.send(1, "/apply")
	apply := h.last(1)
	done := make(chan struct{})
	go func() {
		defer close(done)
		h.tap(1, apply.MessageID, button(apply, "✅ 确认提交"))
	}()
	waitFor(t, entered)
	progress := h.last(1)
	h.contains(1, "正在抽查")
	h.press(1, "回滚这次改动")
	confirm := h.last(1)
	releaseProbe()
	waitFor(t, done)
	if button(h.message(1, confirm.MessageID), "⏪ 确认回滚") == "" {
		t.Fatal("probe result overwrote rollback confirmation")
	}
	if !strings.Contains(h.message(1, progress.MessageID).Text, "验证") {
		t.Fatal("probe did not replace its own progress message")
	}
}

func TestLongApplyLeavesOneSummaryAndNoProgress(t *testing.T) {
	h := newHarness(t, initial, nil, txn.WithConfirmWindow(5*time.Minute))
	h.send(1, "/rules")
	h.press(1, "+ 新增规则")
	h.press(1, "C")
	h.press(1, "域名 / 分类")
	var domains []string
	for i := range 180 {
		domains = append(domains, fmt.Sprintf("n%03d.example.test", i))
	}
	h.send(1, strings.Join(domains, " "))
	h.press(1, "末尾")
	h.send(1, "/apply")
	start := len(h.screens)
	h.press(1, "✅ 确认提交")
	seen := map[int]bool{}
	var text strings.Builder
	for _, s := range h.screens[start:] {
		if !s.Toast && !seen[s.MessageID] {
			seen[s.MessageID] = true
			text.WriteString(h.message(1, s.MessageID).Text)
		}
	}
	if strings.Count(text.String(), "已提交，Xray 运行正常") != 1 || strings.Count(text.String(), domains[179]) != 1 ||
		strings.Contains(text.String(), "正在抽查") || strings.Contains(text.String(), "正在提交") {
		t.Fatal("summary split lost or repeated data, or left a progress message")
	}
}

func TestRenewalReadFailureOffersOnlyAReadRetry(t *testing.T) {
	f := newFakeClients()
	var fail atomic.Bool
	var writes atomic.Int32
	h := newHarness(t, initial, func(w http.ResponseWriter, r *http.Request) bool {
		if strings.HasPrefix(r.URL.Path, "/clients/update/") {
			writes.Add(1)
		}
		if strings.HasPrefix(r.URL.Path, "/clients/traffic/") && fail.Swap(false) {
			http.Error(w, "unavailable", http.StatusBadGateway)
			return true
		}
		return f.serve(w, r)
	})
	h.openClient(1, "alice")
	h.press(1, "⏳ 有效期")
	menu := h.last(1)
	fail.Store(true)
	h.press(1, "+30 天")
	h.contains(1, "有效期已改为")
	h.contains(1, "详情暂时无法刷新")
	if button(h.message(1, menu.MessageID), "+30 天") != "" {
		t.Fatal("renewal still offered after successful write")
	}
	h.press(1, "🔄 刷新")
	h.contains(1, "alice")
	h.tap(1, menu.MessageID, button(menu, "+30 天"))
	h.contains(1, "已经完成")
	if writes.Load() != 1 || f.get("alice")["expiryTime"].(float64) == 0 {
		t.Fatal("refresh or delayed tap repeated the renewal")
	}
}

func TestLateResetToastDoesNotRedirectTheDetailEdit(t *testing.T) {
	f := newFakeClients()
	h := newHarness(t, initial, f.serve)
	h.openClient(1, "alice")
	h.press(1, "🔄 清零流量")
	confirm := h.last(1)
	h.refuseAnswers.Store(true)
	h.press(1, "确认清零")
	updated := h.message(1, confirm.MessageID)
	if !strings.Contains(updated.Text, "已清零") || button(updated, "确认清零") != "" {
		t.Fatal("late toast left the original confirmation in place")
	}
	h.tap(1, confirm.MessageID, button(confirm, "确认清零"))
	if f.resets != 1 {
		t.Fatalf("resets = %d, want 1", f.resets)
	}
}

func TestSuccessfulRenewalSurvivesARejectedTelegramEdit(t *testing.T) {
	f := newFakeClients()
	h := newHarness(t, initial, f.serve)
	h.openClient(1, "alice")
	h.press(1, "⏳ 有效期")
	menu := h.last(1)
	h.failNextEdit.Store(true)
	h.press(1, "+30 天")
	h.contains(1, "有效期已改为")
	if s := h.last(1); s.MessageID == menu.MessageID || button(s, "🔄 刷新") == "" {
		t.Fatal("missing separate receipt with a read-only retry")
	}
	first := f.get("alice")["expiryTime"]
	h.tap(1, menu.MessageID, button(menu, "+30 天"))
	if f.get("alice")["expiryTime"] != first {
		t.Fatal("rejected edit left a working renewal button")
	}
}

func TestFailedFinalVersionReadKeepsOnlyTheSnapshotDecision(t *testing.T) {
	var checked atomic.Bool
	h := newHarness(t, initial, func(w http.ResponseWriter, r *http.Request) bool {
		if r.URL.Path == "/xray/routeTest" {
			checked.Store(true)
		}
		if r.URL.Path == "/xray/" && checked.Load() {
			http.Error(w, "unavailable", http.StatusBadGateway)
			return true
		}
		return false
	}, txn.WithConfirmWindow(5*time.Minute))
	h.retarget(1, 3, "B")
	h.apply(1)
	h.contains(1, "暂时无法核对")
	if button(h.last(1), "回滚这次改动") != "" {
		t.Fatal("unverified version offered a rollback")
	}
	h.press(1, "✅ 保留改动")
	if _, ok := h.manager.Awaiting(); ok {
		t.Fatal("lost the ability to confirm while the panel was unreachable")
	}
}

func TestWrongUnitsKeepTheQuestionAndNeverWrite(t *testing.T) {
	f := newFakeClients()
	var writes atomic.Int32
	h := newHarness(t, initial, func(w http.ResponseWriter, r *http.Request) bool {
		if strings.HasPrefix(r.URL.Path, "/clients/update/") {
			writes.Add(1)
		}
		return f.serve(w, r)
	})
	h.openClient(1, "alice")
	h.press(1, "📦 流量额度")
	h.press(1, "自定义…")
	for _, bad := range []string{"30天", "0天", "30d", "30天GB", "30GGB"} {
		h.send(1, bad)
		h.contains(1, "请重新发送")
	}
	h.send(1, "12 gb")
	h.contains(1, "流量额度已改为")
	h.press(1, "⏳ 有效期")
	h.press(1, "从今天起…天")
	h.send(1, "300G")
	h.contains(1, "天数")
	h.send(1, "31 天")
	h.contains(1, "有效期已改为")
	if writes.Load() != 2 || f.get("alice")["totalGB"] != float64(12<<30) {
		t.Fatal("expected only the two corrected answers to be written")
	}
}

func TestShareMessagesSurviveReturnAndExpiry(t *testing.T) {
	h := newHarness(t, initial, crawlPanel(newFakeClients()))
	h.send(1, "/client ali")
	h.press(1, "alice")
	h.press(1, "🔗 订阅链接")
	link := h.last(1)
	h.press(1, "📱 二维码")
	qr := h.last(1)
	h.press(1, "← 返回客户端")
	h.press(1, "单条链接")
	single := h.last(1)
	h.press(1, "← 返回客户端")
	h.press(1, "← 返回列表")
	h.contains(1, "搜索 “ali”")
	for range 550 {
		h.open(1).Stash("evict")
	}
	h.tap(1, link.MessageID, button(link, "📱 二维码"))
	h.contains(1, "失效")
	for _, s := range []screen{link, qr, single} {
		if button(s, "← 返回客户端") == "" || h.message(1, s.MessageID).Text != s.Text {
			t.Fatal("share lost its return path or original contents")
		}
	}
}

func TestSubscriptionRetryCannotRecreateAnAddedSubscription(t *testing.T) {
	raw := "https://list.test/" + strings.Repeat("s", 120) + "?a=b:c"
	parsed, created, refreshed := 0, 0, 0
	h := newHarness(t, initial, func(w http.ResponseWriter, r *http.Request) bool {
		switch r.URL.Path {
		case "/xray/outbound-subs/parse":
			_ = r.ParseForm()
			if r.Form.Get("url") != raw {
				t.Error("retry changed URL")
			}
			parsed++
			if parsed == 1 {
				http.Error(w, "temporarily unavailable", http.StatusServiceUnavailable)
			} else {
				reply(w, []any{map[string]any{"tag": "node"}})
			}
		case "/xray/outbound-subs":
			created++
			reply(w, map[string]any{"id": 7, "remark": "example"})
		case "/xray/outbound-subs/7/refresh":
			refreshed++
			if refreshed < 3 {
				http.Error(w, "temporarily unavailable", http.StatusServiceUnavailable)
			} else {
				reply(w, []any{map[string]any{"tag": "node"}})
			}
		default:
			return false
		}
		return true
	})
	h.send(1, raw)
	h.press(1, "添加为出站订阅")
	h.press(1, "🔄 重试解析")
	preview := h.last(1)
	h.pressPrefix(1, "确认添加")
	h.contains(1, "订阅已添加")
	h.press(1, "🔄 重试刷新")
	h.press(1, "🔄 重试刷新")
	h.contains(1, "已刷新")
	h.tap(1, preview.MessageID, button(preview, "确认添加 (1 个节点)"))
	if parsed != 2 || created != 1 || refreshed != 3 {
		t.Fatalf("parse/create/refresh = %d/%d/%d", parsed, created, refreshed)
	}
}

func TestQuickMergeChecksVersionAtTheWrite(t *testing.T) {
	h := newHarness(t, initial, nil)
	h.send(1, "new.test")
	h.press(1, "➕ 加入路由规则")
	h.press(1, "B")
	h.mu.Lock()
	h.live = []byte(strings.Replace(initial, "domain:b.test", "domain:changed.test", 1))
	h.mu.Unlock()
	h.pressPrefix(1, "并入第 2 条")
	h.contains(1, "失效")
	if _, err := h.manager.Pending(); !errors.Is(err, txn.ErrNothingStaged) {
		t.Fatalf("stale click opened a draft: %v", err)
	}
}
