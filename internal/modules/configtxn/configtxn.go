// Package configtxn owns the staging area shared by every module that edits the
// Xray config template: review, apply, discard, and rollback.
package configtxn

import (
	"context"
	"errors"
	"fmt"
	"log"
	"reflect"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/mymmrac/telego"

	"github.com/sleepingF0x/xui-remote/internal/bot"
	"github.com/sleepingF0x/xui-remote/internal/txn"
	"github.com/sleepingF0x/xui-remote/internal/verify"
	"github.com/sleepingF0x/xui-remote/internal/xraycfg"
)

type Module struct {
	txn      *txn.Manager
	verifier *verify.Verifier
}

func New(t *txn.Manager, v *verify.Verifier) *Module { return &Module{txn: t, verifier: v} }

func (m *Module) Name() string  { return "config" }
func (m *Module) Title() string { return "⚙️ 配置" }

func (m *Module) Commands() []bot.Command {
	return []bot.Command{
		{Name: "diff", Description: "查看暂存的配置改动", Handler: func(c *bot.Context, _ string) error { return m.diff(c, false) }},
		{Name: "apply", Description: "确认提交暂存改动", Handler: func(c *bot.Context, _ string) error { return m.confirmApply(c, false) }},
		{Name: "rollback", Description: "回滚到某个配置快照", Handler: func(c *bot.Context, _ string) error { return m.snapshots(c, false) }},
	}
}

func (m *Module) Menu(c *bot.Context) error { return m.diff(c, true) }

func (m *Module) Callback(c *bot.Context, action string, args []string) error {
	if action == "rbpreview" {
		// Verification still owns this message. Open the confirmation
		// separately so finishing the probes cannot overwrite it.
		c.MessageID = 0
		action = "rb"
	}
	switch action {
	case "apply", "applygo", "applyforce", "discard", "discardgo", "rb", "rbgo":
		if err := m.txn.CheckVersion(c.Revision); errors.Is(err, txn.ErrStale) {
			return c.Expired()
		} else if err != nil {
			return err
		}
	}
	switch action {
	case "diff":
		return m.diff(c, true)
	case "apply":
		return m.confirmApply(c, true)
	case "applygo":
		return m.apply(c, false)
	case "applyforce":
		return m.apply(c, true)
	case "discard":
		return m.confirmDiscard(c)
	case "discardgo":
		if err := m.txn.DiscardAt(c.Revision); err != nil {
			return err
		}
		_ = c.Toast("🗑 已丢弃全部暂存改动")
		return m.diff(c, true)
	case "snaps":
		return m.snapshots(c, true)
	case "rb":
		return m.confirmRollback(c, args)
	case "rbgo":
		return m.rollback(c, args)
	case "keep":
		return m.keep(c, args)
	}
	return nil
}

func (m *Module) keep(c *bot.Context, args []string) error {
	if len(args) == 0 {
		return c.Expired()
	}
	nav := bot.Keyboard(bot.InlineRow(bot.Button("🕓 配置快照", bot.CallbackData(m.Name(), "snaps")), bot.Home()))
	if err := m.txn.Keep(args[0]); errors.Is(err, txn.ErrNotAwaiting) {
		c.DropButtons(nav)
		return c.Toast("这次改动已经保留过，或已过了确认期")
	} else if err != nil {
		return err
	}
	// Leave the report readable with its original version-bound actions.
	c.RemoveTappedButton(nav)
	return c.Send(fmt.Sprintf("✅ <b>已保留改动</b>，不会自动回滚。\n\n以后需要时，仍可在「配置快照」里回滚到提交前的配置（<code>%s</code>）。", bot.Escape(args[0])),
		nav)
}

// pollInterval is how often the probation deadline is checked. Precision of a
// few seconds is plenty against a window measured in minutes.
const pollInterval = 5 * time.Second

// Run rolls back a change nobody kept. Polling the persisted deadline, rather
// than holding a timer, also covers a window that ran out while the bot was down.
func (m *Module) Run(ctx context.Context, open func(chatID int64) *bot.Context) {
	t := time.NewTicker(pollInterval)
	defer t.Stop()
	for {
		m.ExpireDue(open, time.Now())
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// ExpireDue handles one poll; exported so tests can move the clock.
func (m *Module) ExpireDue(open func(chatID int64) *bot.Context, now time.Time) {
	out, err := m.txn.ExpireDue(now)
	if err != nil {
		log.Printf("检查确认期限失败: %v", err)
		return
	}
	if out == nil {
		return
	}
	log.Printf("确认期限已到（快照 %s）：rolledBack=%v skipped=%q err=%v", out.SnapshotID, out.RolledBack, out.Skipped, out.Err)
	c := open(out.ChatID)
	if c == nil {
		return
	}
	if view, err := m.txn.View(); err == nil {
		c.Revision = view.Version
	}
	var sb strings.Builder
	var rows [][]telego.InlineKeyboardButton
	switch {
	case out.Skipped != "":
		sb.WriteString("⏳ <b>确认期限已到</b>\n\n" + bot.Escape(out.Skipped) + "。")
	case !out.RolledBack:
		sb.WriteString("⚠️ <b>确认期限已到，但自动回滚失败</b>\n\n")
		if out.Err != nil {
			sb.WriteString(bot.Escape(out.Err.Error()) + "\n")
		}
		sb.WriteString(fmt.Sprintf("可以手动回滚到快照 <code>%s</code>。", bot.Escape(out.SnapshotID)))
		rows = append(rows, bot.InlineRow(bot.Button("配置快照", bot.CallbackData(m.Name(), "snaps"))))
	default:
		sb.WriteString(fmt.Sprintf("⏪ <b>已自动回滚</b>\n\n提交后没有在期限内点「保留改动」，已恢复到快照 <code>%s</code>（提交前的配置）%s",
			bot.Escape(out.SnapshotID), healthLine(out.Health)))
		if _, staged := m.txn.Pending(); staged == nil {
			sb.WriteString("\n\n<i>暂存区里的改动是在被回滚的配置上做的，提交时会提示冲突，建议丢弃后重做。</i>")
		}
		sb.WriteString("\n\n如果只是错过了确认，可以把改动恢复回来。")
		rows = append(rows, bot.InlineRow(bot.Button("恢复这次改动", c.CallbackData("rb", out.BeforeID))))
	}
	rows = append(rows, bot.InlineRow(bot.Home()))
	_ = c.Send(sb.String(), bot.Keyboard(rows...))
}

func (m *Module) diff(c *bot.Context, replace bool) error {
	view, viewErr := m.txn.View()
	if viewErr != nil {
		return viewErr
	}
	c.Revision = view.Version

	st := view.Staging
	if st == nil {
		kb := bot.Keyboard(bot.InlineRow(
			bot.Button("🕓 配置快照", c.CallbackData("snaps")),
			bot.Home(),
		))
		return send(c, replace, "<b>⚙️ 配置</b>\n\n暂无改动。路由和模板出站在这里提交。", kb)
	}
	changes, err := xraycfg.Changes(st.Base, st.Draft, st.RuleOrigins)
	if err != nil {
		return err
	}
	var sb strings.Builder
	sb.WriteString(fmt.Sprintf("<b>⚙️ 待提交的改动（%d 项）</b>\n\n", len(changes)))
	if len(changes) == 0 {
		sb.WriteString("没有实际变化，无需提交。可丢弃暂存记录。")
	} else {
		sb.WriteString(describeChanges(changes))
		sb.WriteString("<i>尚未生效。提交会重启运行中的 Xray。</i>")
	}

	kb := bot.Keyboard(
		bot.InlineRow(bot.Button("提交…", c.CallbackData("apply"))),
		bot.InlineRow(
			bot.Button("丢弃全部", c.CallbackData("discard")),
			bot.Button("🕓 配置快照", c.CallbackData("snaps")),
		),
		bot.InlineRow(bot.Home()),
	)
	if len(changes) == 0 {
		kb.InlineKeyboard = kb.InlineKeyboard[1:]
	}
	return send(c, replace, sb.String(), kb)
}

func (m *Module) confirmApply(c *bot.Context, replace bool) error {
	view, viewErr := m.txn.View()
	if viewErr != nil {
		return viewErr
	}
	c.Revision = view.Version

	st := view.Staging
	if st == nil {
		return send(c, replace, "暂存区是空的，没有要提交的改动。",
			bot.Keyboard(bot.InlineRow(bot.Home())))
	}
	changes, err := xraycfg.Changes(st.Base, st.Draft, st.RuleOrigins)
	if err != nil {
		return err
	}
	if len(changes) == 0 {
		return send(c, replace, txn.ErrNoChanges.Error(), bot.Keyboard(bot.InlineRow(bot.Button("返回暂存区", "config:diff"))))
	}
	body := fmt.Sprintf("提交全部改动（<b>%d 项</b>）？\n<b>运行中的 Xray 会重启，连接会断开。</b>", len(changes))
	if m.txn.ConfirmWindow() > 0 {
		body += fmt.Sprintf("\n\n重启后请在 %d 分钟内点「保留改动」。到期未确认且配置未再变更时，将尝试自动回滚。",
			int(m.txn.ConfirmWindow().Minutes()))
	}
	body += "\n\n<i>已停止时只保存，下次启动生效。不验证，不进入确认期。</i>"
	return send(c, replace, body, bot.Keyboard(
		bot.InlineRow(bot.Button("✅ 确认提交", c.CallbackData("applygo"))),
		bot.InlineRow(bot.Button("返回预览", "config:diff")),
	))
}

func (m *Module) apply(c *bot.Context, force bool) error {
	// Watching the core settle takes a few seconds; say so instead of leaving
	// the confirmation screen sitting there looking untapped.
	_ = c.Progress("正在提交配置，检查 Xray 状态…")
	baseline := m.baseline(c.Revision)
	res, err := m.txn.ApplyAt(c.Revision, force, c.ChatID)
	if errors.Is(err, txn.ErrConflict) {
		// The web panel changed the same part of the config as the draft, so
		// the two cannot both be kept. Overwriting would silently drop theirs.
		where := "同一部分配置"
		var conflict *txn.ConflictError
		if errors.As(err, &conflict) {
			where = bot.Escape(regionNames(conflict.Regions))
		}
		return c.Replace(
			"⚠️ <b>面板侧配置已变更</b>\n\n有人在网页面板改了 <b>"+where+"</b>，和暂存区的改动是同一部分，无法自动合并。"+
				"现在提交会覆盖掉网页面板的改动。\n\n建议丢弃暂存区、在新配置上重新做一遍改动。",
			bot.Keyboard(
				bot.InlineRow(bot.Button("仍然覆盖提交", c.CallbackData("applyforce"))),
				bot.InlineRow(bot.Button("丢弃暂存区", c.CallbackData("discard"))),
				bot.InlineRow(bot.BackTo(c, "返回暂存区", "diff")),
			))
	}
	var failed *txn.ApplyError
	if errors.As(err, &failed) {
		return m.reportFailedApply(c, failed)
	}
	if err != nil {
		return fmt.Errorf("提交失败: %w", err)
	}

	c.Revision = res.Version
	var sb strings.Builder
	switch {
	case !res.Health.Checked:
		sb.WriteString("✅ <b>已提交</b>\n<i>Xray 当前处于停止状态，新配置会在下次启动时生效。</i>\n\n")
	case res.Health.Running:
		sb.WriteString("✅ <b>已提交，Xray 运行正常</b>\n\n")
	case res.Health.Err != nil:
		sb.WriteString("✅ <b>已提交</b>\n⚠️ 读取 Xray 状态失败：" + bot.Escape(res.Health.Err.Error()) + "\n\n")
	default:
		sb.WriteString("⚠️ <b>已提交，但 Xray 没有在运行</b>\n" + coreDetail(res.Health) + "\n")
	}
	if len(res.Merged) > 0 {
		sb.WriteString("<i>暂存之后网页面板改过 " + bot.Escape(regionNames(res.Merged)) +
			"，和你的改动不冲突，已一并保留。</i>\n\n")
	}
	if res.AlreadyLive {
		sb.WriteString("<i>上次提交其实已写入面板（当时没收到面板的回复），这次只做了记录，没有再次写入。</i>\n\n")
	}
	changes, _ := xraycfg.Changes(res.Base, res.Draft, res.RuleOrigins)
	sb.WriteString(describeChanges(changes))
	sb.WriteString(fmt.Sprintf("\n快照 <code>%s</code> 已保存，可回滚。", res.Snapshot.ID))
	if !res.ConfirmBy.IsZero() {
		sb.WriteString(confirmNote(res.ConfirmBy))
	}

	snapshotID := res.Snapshot.ID
	if !res.Health.Checked {
		// routeTest asks the running core, and nothing is running.
		return c.Replace(sb.String(), m.reportKeyboard(c, snapshotID))
	}
	checks, planErr := verify.Plan(res.Base, res.Draft, res.RuleOrigins)
	if planErr != nil {
		return c.Replace(sb.String()+"\n验证计划无法生成："+bot.Escape(planErr.Error()), m.reportKeyboard(c, snapshotID))
	}
	if len(checks) == 0 && baseline.Size() == 0 {
		return c.Replace(sb.String(), m.reportKeyboard(c, snapshotID, bot.InlineRow(bot.Button("🧪 去测试路由", "rtest:menu"))))
	}
	// The summary can span many messages. Post it once, then turn only
	// the short progress message into the report.
	if err := c.Replace(sb.String(), bot.Keyboard(bot.InlineRow(
		bot.Button("🕓 配置快照", bot.CallbackData(m.Name(), "snaps")), bot.Home()))); err != nil {
		return err
	}
	c.MessageID = 0
	_ = c.Progress(fmt.Sprintf("正在抽查 %d 项路由…", len(checks)+baseline.Size()),
		bot.Keyboard(m.confirmRows(c, snapshotID, "rbpreview")...))
	results := m.verifier.Run(checks)
	side := collateral{baselined: baseline.Size()}
	side.drifts, side.checked = m.verifier.Recheck(baseline)
	if err := m.txn.CheckVersion(res.Version); err != nil {
		// Keep is guarded by the pending snapshot ID, even when the panel
		// cannot verify the version. Never offer index-based actions here.
		reason := "暂时无法核对面板上的配置版本"
		if errors.Is(err, txn.ErrStale) {
			reason = "配置已再次变化"
		}
		rows := m.confirmRows(c, snapshotID, "")
		return c.Replace("⚠️ "+reason+"，无法确认抽查结果是否对应本次提交。请重新测试。",
			bot.Keyboard(append(rows, bot.InlineRow(bot.Button("🧪 重新测试", "rtest:menu"), bot.Home()))...))
	}
	return m.report(c, results, side, snapshotID)
}

// baseline records, against the core still running the old config, where the
// untouched rules' traffic goes. It is best effort: without it the apply only
// loses the collateral check, so any failure yields nil.
func (m *Module) baseline(revision string) *verify.Baseline {
	view, err := m.txn.View()
	if err != nil || view.Version != revision || view.Staging == nil {
		return nil
	}
	b, err := m.verifier.Baseline(view.Staging.Base, view.Staging.Draft, view.Staging.RuleOrigins)
	if err != nil {
		log.Printf("记录路由基线失败: %v", err)
		return nil
	}
	return b
}

// collateral is the re-probe of untouched rules after an apply.
type collateral struct {
	baselined int
	checked   int
	drifts    []verify.Drift
}

func (side collateral) render() string {
	var sb strings.Builder
	switch {
	case len(side.drifts) > 0:
		sb.WriteString(fmt.Sprintf("\n<b>其他规则</b>（抽查 %d 条未改动的规则，%d 条的流量去向变了）\n", side.checked, len(side.drifts)))
		for _, d := range side.drifts {
			sb.WriteString(fmt.Sprintf("⚠️ %s\n    取样 %s：%s → <b>%s</b>\n",
				bot.Escape(d.Label), bot.Escape(d.Target), bot.Escape(d.Before), bot.Escape(d.After)))
		}
	case side.checked > 0:
		sb.WriteString(fmt.Sprintf("\n<b>其他规则</b>\n✅ 抽查 %d 条未改动的规则，流量去向都没变\n", side.checked))
	case side.baselined > 0:
		sb.WriteString("\n<b>其他规则</b>\n➖ <i>提交后的复查调用失败，无法对比</i>\n")
	}
	return sb.String()
}

// Keep is tied to a snapshot, rollback to the exact applied version.
func (m *Module) confirmRows(c *bot.Context, snapshotID, rollback string) [][]telego.InlineKeyboardButton {
	var rows [][]telego.InlineKeyboardButton
	if pending, ok := m.txn.Awaiting(); ok && pending.SnapshotID == snapshotID {
		rows = append(rows, bot.InlineRow(bot.Button("✅ 保留改动", bot.CallbackData(m.Name(), "keep", snapshotID))))
	}
	if rollback != "" {
		rows = append(rows, bot.InlineRow(bot.Button("回滚这次改动", c.CallbackData(rollback, snapshotID))))
	}
	return rows
}

func (m *Module) reportKeyboard(c *bot.Context, snapshotID string, extra ...[]telego.InlineKeyboardButton) *telego.InlineKeyboardMarkup {
	rows := append(m.confirmRows(c, snapshotID, "rb"), extra...)
	return bot.Keyboard(append(rows, bot.InlineRow(bot.Home()))...)
}

func confirmNote(deadline time.Time) string {
	return fmt.Sprintf("\n\n⏳ <b>请在 %s 前点「保留改动」</b>。到期未确认且配置未再变更时，将尝试自动回滚。",
		deadline.Format("15:04:05 UTC-07:00"))
}

func (m *Module) reportFailedApply(c *bot.Context, e *txn.ApplyError) error {
	var sb strings.Builder
	sb.WriteString("❌ <b>提交未生效</b>\n\n" + bot.Escape(e.Cause.Error()) + "\n")
	if strings.TrimSpace(e.Detail) != "" && !strings.Contains(e.Cause.Error(), strings.TrimSpace(e.Detail)) {
		sb.WriteString(bot.Code(truncate(e.Detail, 1500)) + "\n")
	}
	if !e.Restored {
		sb.WriteString("\n⚠️ <b>恢复原配置失败</b>：" + bot.Escape(e.RestoreErr.Error()) +
			"\n面板里现在可能是这份有问题的配置，请到配置快照回滚。")
		return c.Replace(sb.String(), bot.Keyboard(
			bot.InlineRow(bot.Button("配置快照", bot.CallbackData(m.Name(), "snaps"))),
			bot.InlineRow(bot.Home()),
		))
	}
	sb.WriteString("\n已把面板恢复为提交前的配置")
	switch {
	case !e.Health.Checked:
		sb.WriteString("。")
	case e.Health.Running:
		sb.WriteString("，Xray 运行正常。")
	case e.Health.Err != nil:
		sb.WriteString("，但读取 Xray 状态失败：" + bot.Escape(e.Health.Err.Error()))
	default:
		sb.WriteString("，但 <b>Xray 仍未运行</b>：\n" + coreDetail(e.Health))
	}
	sb.WriteString("\n改动还在暂存区，修正后可以再次提交。")
	return c.Replace(sb.String(), bot.Keyboard(
		bot.InlineRow(bot.Button("查看暂存区", bot.CallbackData(m.Name(), "diff"))),
		bot.InlineRow(bot.Home()),
	))
}

// regionNames renders template regions the way the panel's editor labels
// them, falling back to the JSON path for anything else.
func regionNames(regions []string) string {
	known := map[string]string{
		"routing.rules": "路由规则", "routing.balancers": "负载均衡器", "outbounds": "出站",
		"inbounds": "入站模板", "dns": "DNS", "log": "日志设置", "policy": "策略",
		"routing.domainStrategy": "域名策略",
	}
	names := make([]string, 0, len(regions))
	for _, r := range regions {
		if n, ok := known[r]; ok {
			names = append(names, n)
		} else {
			names = append(names, r)
		}
	}
	return strings.Join(names, "、")
}

func coreDetail(h txn.Health) string {
	text := "状态：" + bot.Escape(h.State)
	if strings.TrimSpace(h.Detail) != "" {
		text += "\n" + bot.Code(truncate(h.Detail, 1500))
	}
	return text
}

// report renders verification results and, for a rule that did not take
// effect, names the earlier rule that most likely swallowed it.
func (m *Module) report(c *bot.Context, results []verify.Result, side collateral, snapshotID string) error {
	var sb strings.Builder
	passed, failed := 0, 0

	for _, r := range results {
		switch {
		case !r.Verified():
			sb.WriteString(fmt.Sprintf("➖ %s\n    <i>%s</i>\n", bot.Escape(r.Source), bot.Escape(r.Skipped)))
		case r.OK:
			passed++
			sb.WriteString(fmt.Sprintf("✅ %s\n    取样 %s%s → %s\n",
				bot.Escape(r.Source), bot.Escape(r.Target), asUser(r), bot.Escape(r.Actual)))
		default:
			failed++
			sb.WriteString(fmt.Sprintf("❌ %s\n    取样 %s%s → <b>%s</b>，期望 <b>%s</b>\n",
				bot.Escape(r.Source), bot.Escape(r.Target), asUser(r),
				bot.Escape(r.Actual), bot.Escape(r.Expect)))

		}
	}

	head := "<b>验证结果</b>\n<i>取样结果仅代表本次提交，不能代表所有流量。</i>\n\n"
	if passed+failed > 0 {
		head = fmt.Sprintf("<b>验证 %d/%d 通过 · %d 项跳过</b>\n<i>取样结果仅代表本次提交，不能代表所有流量。</i>\n\n", passed, passed+failed, len(results)-passed-failed)
	} else if len(results) > 0 {
		head = fmt.Sprintf("<b>未能验证改动 · %d 项跳过</b>\n\n", len(results))
	}
	sb.WriteString(side.render())
	if failed == 0 && len(side.drifts) == 0 {
		return c.Replace(head+sb.String(), m.reportKeyboard(c, snapshotID))
	}

	var rows [][]telego.InlineKeyboardButton
	routeContext := *c
	routeContext.Module = "route"
	routeContext.ReturnTo = ""
	if idx, ok := failingRuleIndex(results); ok {
		rows = append(rows, bot.InlineRow(
			bot.Button(fmt.Sprintf("调整第 %d 条的位置", idx+1), routeContext.CallbackData("moveto", strconv.Itoa(idx)))))
	}
	var notes []string
	if failed > 0 {
		notes = append(notes, failureNote(false))
	}
	if len(side.drifts) > 0 {
		notes = append(notes, "未改动的规则流量去向变了：通常是这次改的规则位置太靠前或范围太宽，接走了它们的流量。确认不是有意为之的话，回滚或调整位置。")
	}
	return c.Replace("⚠️ "+head+sb.String()+"\n<i>"+strings.Join(notes, "\n")+"</i>", m.reportKeyboard(c, snapshotID, rows...))
}

func failingRuleIndex(results []verify.Result) (int, bool) {
	for _, r := range results {
		if r.Verified() && !r.OK {
			return r.Index, true
		}
	}
	return 0, false
}

func (m *Module) confirmDiscard(c *bot.Context) error {
	return c.Replace("确认丢弃全部暂存改动？\n\n<i>线上配置不受影响，只是放弃还没提交的修改。</i>", bot.Keyboard(
		bot.InlineRow(bot.Button("🗑 确认丢弃", c.CallbackData("discardgo"))),
		bot.InlineRow(bot.Button("取消", c.CallbackData("diff"))),
	))
}

func (m *Module) snapshots(c *bot.Context, replace bool) error {
	view, viewErr := m.txn.View()
	if viewErr != nil {
		return viewErr
	}
	c.Revision = view.Version

	snaps, err := m.txn.Snapshots()
	if err != nil {
		return err
	}
	if len(snaps) == 0 {
		return send(c, replace, "<b>🕓 配置快照</b>\n\n还没有快照。每次提交或回滚前会自动存一份。",
			bot.Keyboard(bot.InlineRow(bot.BackTo(c, "返回配置", "diff"))))
	}

	var sb strings.Builder
	sb.WriteString("<b>🕓 配置快照</b>\n<i>快照记录的是提交前的线上配置。</i>\n\n")
	var rows [][]telego.InlineKeyboardButton
	for i, s := range snaps {
		if i >= 10 {
			break
		}
		sb.WriteString(fmt.Sprintf("<code>%s</code>  %s\n   %s\n",
			s.ID, humanAge(s.At), bot.Escape(truncate(s.Summary, 80))))
		rows = append(rows, bot.InlineRow(bot.Button("回滚到 "+s.ID, c.CallbackData("rb", s.ID))))
	}
	rows = append(rows, bot.InlineRow(bot.BackTo(c, "返回配置", "diff")))
	sb.WriteString("\n<i>回滚会覆盖当前配置模板。\n入站、客户端、出站订阅不在快照范围内。</i>")
	return send(c, replace, sb.String(), bot.Keyboard(rows...))
}

func (m *Module) confirmRollback(c *bot.Context, args []string) error {
	if len(args) == 0 {
		return c.Expired()
	}
	return c.Replace(
		fmt.Sprintf("确认回滚到快照 <code>%s</code>？\n\n<b>将覆盖当前配置模板</b>，并重启运行中的 Xray。回滚前会保存快照。", bot.Escape(args[0])),
		bot.Keyboard(
			bot.InlineRow(bot.Button("⏪ 确认回滚", c.CallbackData("rbgo", args[0]))),
			bot.InlineRow(bot.Button("取消", c.CallbackData("snaps"))),
		))
}

func (m *Module) rollback(c *bot.Context, args []string) error {
	if len(args) == 0 {
		return c.Expired()
	}
	_ = c.Progress("正在回滚…")
	health, err := m.txn.RollbackAt(c.Revision, args[0])
	if err != nil {
		return fmt.Errorf("回滚失败: %w", err)
	}
	if view, err := m.txn.View(); err == nil {
		c.Revision = view.Version
	}
	return c.Replace(
		fmt.Sprintf("✅ 已回滚到 <code>%s</code>%s\n\n回滚前的配置已保存快照。", bot.Escape(args[0]), healthLine(health)),
		bot.Keyboard(bot.InlineRow(bot.BackTo(c, "配置快照", "snaps"), bot.Home())))
}

// healthLine is the core's state after a write, as a sentence tail.
func healthLine(h txn.Health) string {
	switch {
	case !h.Checked:
		return "。Xray 处于停止状态，配置会在下次启动时生效。"
	case h.Running:
		return "，Xray 运行正常。"
	case h.Err != nil:
		return "。读取 Xray 状态失败：" + bot.Escape(h.Err.Error())
	default:
		return "，但 <b>Xray 没有在运行</b>：\n" + coreDetail(h)
	}
}

func asUser(r verify.Result) string {
	if r.User == "" {
		return ""
	}
	return "（以 " + bot.Escape(r.User) + " 身份）"
}

// failureNote only blames shadowing when an earlier rule was actually found
// pointing at the outbound the traffic took; otherwise it states the fact and
// leaves the cause open rather than asserting one.
func failureNote(shadowed bool) string {
	if shadowed {
		return "规则已写入但没生效，被更靠前的规则接走了。分类之间的重叠算不出来，所以这只能在提交后发现。"
	}
	return "规则已写入，但取样流量没走到期望的出站。可能是规则还有其他未满足的约束，" +
		"或取样到的域名并不真正属于该分类。"
}

func send(c *bot.Context, replace bool, text string, kb *telego.InlineKeyboardMarkup) error {
	if replace {
		if kb == nil {
			return c.Replace(text)
		}
		return c.Replace(text, kb)
	}
	if kb == nil {
		return c.Send(text)
	}
	return c.Send(text, kb)
}

func humanAge(t time.Time) string {
	d := time.Since(t)
	switch {
	case d < time.Minute:
		return "刚刚"
	case d < time.Hour:
		return fmt.Sprintf("%d 分钟前", int(d.Minutes()))
	case d < 24*time.Hour:
		return fmt.Sprintf("%d 小时前", int(d.Hours()))
	default:
		return fmt.Sprintf("%d 天前", int(d.Hours())/24)
	}
}

func truncate(s string, max int) string {
	runes := []rune(s)
	if len(runes) <= max {
		return s
	}
	return string(runes[:max]) + "…"
}

// Show actual additions and removals in list order. Retain the full diff
// for non-string entries and edits that only reorder existing values.
func matcherDiff(field string, before, after any) string {
	a, ok := before.([]any)
	if !ok {
		return ""
	}
	b, ok := after.([]any)
	if !ok {
		return ""
	}
	counts := make(map[string]int)
	for _, v := range a {
		s, ok := v.(string)
		if !ok {
			return ""
		}
		counts[s]++
	}
	var sb strings.Builder
	write := func(action, value string) {
		if field == "ip" {
			action += " IP"
		}
		fmt.Fprintf(&sb, "%s %s\n", action, bot.Code(xraycfg.MatcherLabel(value)))
	}
	for _, v := range b {
		s, ok := v.(string)
		if !ok {
			return ""
		}
		if counts[s] > 0 {
			counts[s]--
		} else {
			write("新增", s)
		}
	}
	for _, v := range a {
		s := v.(string)
		if counts[s] > 0 {
			counts[s]--
			write("移除", s)
		}
	}
	return sb.String()
}

func describeChanges(changes []xraycfg.Change) string {
	var sb strings.Builder
	for _, ch := range changes {
		switch {
		case ch.Before == nil:
			sb.WriteString(fmt.Sprintf("<b>新增%s · 第 %d 位</b>\n%s\n", ch.Kind, ch.AfterIndex+1, bot.Code(xraycfg.RawJSON(ch.After))))
		case ch.After == nil:
			sb.WriteString(fmt.Sprintf("<b>删除%s · 原第 %d 位</b>\n%s\n", ch.Kind, ch.BeforeIndex+1, bot.Code(xraycfg.RawJSON(ch.Before))))
		default:
			if ch.Moved && ch.BeforeIndex != ch.AfterIndex {
				fmt.Fprintf(&sb, "<b>移动%s · 第 %d → %d 位</b>\n", ch.Kind, ch.BeforeIndex+1, ch.AfterIndex+1)
			} else {
				fmt.Fprintf(&sb, "<b>修改%s · 第 %d 条</b>\n", ch.Kind, ch.AfterIndex+1)
			}
			if ch.Kind == "规则" {
				r := xraycfg.Rule{Raw: ch.After}
				if ch.Moved {
					sb.WriteString(bot.Escape(r.Summary()+" → "+r.Target()) + "\n")
				} else if (xraycfg.Rule{Raw: ch.Before}).Target() == r.Target() {
					sb.WriteString("出站 " + bot.Escape(r.Target()) + "\n")
				}
			}
			keys := map[string]bool{}
			for k := range ch.Before {
				keys[k] = true
			}
			for k := range ch.After {
				keys[k] = true
			}
			names := make([]string, 0, len(keys))
			for k := range keys {
				names = append(names, k)
			}
			sort.Strings(names)
			for _, k := range names {
				if reflect.DeepEqual(ch.Before[k], ch.After[k]) {
					continue
				}
				if ch.Kind == "规则" && (k == "domain" || k == "ip") {
					if delta := matcherDiff(k, ch.Before[k], ch.After[k]); delta != "" {
						sb.WriteString(delta)
						continue
					}
				}
				if ch.Kind == "规则" && (k == "outboundTag" || k == "balancerTag") && ch.Before[k] != nil && ch.After[k] != nil {
					name := "出站"
					if k == "balancerTag" {
						name = "均衡器"
					}
					fmt.Fprintf(&sb, "%s %s → %s\n", name, bot.Escape(fmt.Sprint(ch.Before[k])), bot.Escape(fmt.Sprint(ch.After[k])))
					continue
				}
				before, after := xraycfg.RawJSON(ch.Before[k]), xraycfg.RawJSON(ch.After[k])
				sb.WriteString(bot.Escape(k) + ": " + bot.Code(before) + " → " + bot.Code(after) + "\n")
			}
			sb.WriteString("\n")
		}
	}
	return sb.String()
}
