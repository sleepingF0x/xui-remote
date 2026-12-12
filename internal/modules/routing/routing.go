// Package routing edits routing.rules. Every edit is staged; nothing reaches
// the panel until the config module applies it.
package routing

import (
	"errors"
	"fmt"
	"reflect"
	"sort"
	"strconv"
	"strings"

	"github.com/mymmrac/telego"

	"github.com/sleepingF0x/xui-remote/internal/bot"
	"github.com/sleepingF0x/xui-remote/internal/detect"
	"github.com/sleepingF0x/xui-remote/internal/txn"
	"github.com/sleepingF0x/xui-remote/internal/xraycfg"
)

type Module struct {
	txn *txn.Manager
}

func New(t *txn.Manager) *Module { return &Module{txn: t} }

func (m *Module) Name() string  { return "route" }
func (m *Module) Title() string { return "🔀 路由" }

func (m *Module) Commands() []bot.Command {
	return []bot.Command{{
		Name:        "rules",
		Description: "列出路由规则",
		Handler:     func(c *bot.Context, _ string) error { return m.list(c, false) },
	}}
}

func (m *Module) Menu(c *bot.Context) error { return m.list(c, true) }

// MatchText offers to route a destination sent as plain text.
func (m *Module) MatchText(input string) []bot.TextOffer {
	r := detect.Classify(input)
	if !r.IsHostLike() && r.Kind != detect.KindCIDR {
		return nil
	}
	return []bot.TextOffer{{
		Label:    "➕ 加入路由规则",
		Callback: bot.CallbackData("route", "quick", r.Value),
	}}
}

func (m *Module) Callback(c *bot.Context, action string, args []string) error {
	// Navigation opens a fresh view. A complete draft goes straight to
	// the version check inside the edit transaction.
	switch action {
	case "list":
		return m.listPage(c, args, true)
	case "clearfilter":
		return m.render(c, 0, "", true)
	case "quick":
		return m.quick(c, strings.Join(args, ":"))
	case "nmerge":
		return m.merge(c, args)
	case "np":
		return m.stageNew(c, args)
	}

	view, err := m.txn.ViewAt(c.Revision)
	if err != nil {
		return routeError(c, err)
	}
	rules, err := xraycfg.Rules(view.Template)
	if err != nil {
		return err
	}
	switch action {
	case "json":
		return m.raw(c, rules, atoi(args, 0))
	case "filter":
		c.Await("filter")
		return c.Replace("<b>🔍 筛选规则</b>\n\n发送出站名、域名或 IP 片段。",
			bot.Keyboard(bot.InlineRow(c.ReturnButton("取消", "route:list"))))
	case "view":
		return m.viewWithNote(c, rules, atoi(args, 0), "")
	case "del":
		return m.confirmDelete(c, rules, atoi(args, 0))
	case "delgo":
		return m.deleteRule(c, rules, atoi(args, 0))
	case "vals":
		return m.values(c, rules, atoi(args, 0), max(0, atoi(args, 1)))
	case "valadd":
		return m.askValueAdd(c, rules, args)
	case "valdel":
		return m.deleteValue(c, rules, args)
	case "chg":
		return m.pickNewTarget(c, view.Template, rules, atoi(args, 0))
	case "chgset":
		return m.retarget(c, rules, args)
	case "moveto":
		return m.askMoveTo(c, rules, atoi(args, 0))
	case "up":
		return m.move(c, rules, atoi(args, 0), atoi(args, 0)-1)
	case "down":
		return m.move(c, rules, atoi(args, 0), atoi(args, 0)+1)
	case "new":
		return m.pickTarget(c, view.Template, draft{})
	case "nt":
		return m.pickKind(c, rules, args)
	case "nk":
		return m.askValue(c, args)
	case "npick":
		return m.askPosition(c, rules, args)
	}
	return nil
}

// Eight descriptive buttons fit a phone screen without a numeric input step.
const pageSize = 8

func (m *Module) list(c *bot.Context, replace bool) error {
	return m.render(c, 0, "", replace)
}

func (m *Module) listPage(c *bot.Context, args []string, replace bool) error {
	page := 0
	if len(args) > 0 {
		page = atoi(args, 0)
	}
	filter := ""
	if len(args) > 1 {
		if v, ok := c.Unstash(args[1]); ok {
			filter = v
		}
	}
	return m.render(c, page, filter, replace)
}

func (m *Module) render(c *bot.Context, page int, filter string, replace bool) error {
	view, err := m.txn.View()
	if err != nil {
		return err
	}
	c.Revision = view.Version
	rules, err := xraycfg.Rules(view.Template)
	if err != nil {
		return err
	}
	shown := matching(rules, filter)

	if page < 0 {
		page = 0
	}
	pages := max(1, (len(shown)+pageSize-1)/pageSize)
	if page >= pages {
		page = pages - 1
	}
	start := page * pageSize
	end := min(start+pageSize, len(shown))

	pending := m.pendingRules(rules)

	var sb strings.Builder
	sb.WriteString(fmt.Sprintf("<b>🔀 路由规则</b> (%d)", len(rules)))
	if filter != "" {
		sb.WriteString(fmt.Sprintf("  <i>筛选 “%s” — %d 条</i>", bot.Escape(filter), len(shown)))
	}
	sb.WriteString("\n\n")
	switch {
	case len(rules) == 0:
		sb.WriteString("<i>还没有任何规则。</i>\n")
	case len(shown) == 0:
		sb.WriteString("<i>没有匹配的规则。</i>\n")
	}
	floor := xraycfg.SafeFloor(rules)
	for _, r := range shown[start:end] {
		sb.WriteString(ruleLine(r, floor, pending[r.Index], filter))
	}
	if n := m.txn.PendingCount(); n > 0 {
		sb.WriteString(fmt.Sprintf(
			"\n✏️ <b>%d 项改动未提交</b>\n", n))
	}
	if pages > 1 {
		sb.WriteString(fmt.Sprintf("\n第 %d / %d 页\n", page+1, pages))
	}
	if floor > 0 && len(shown) > 0 {
		sb.WriteString("\n<i>🔒 顺序已锁定。</i>")
	}

	token := c.Stash(filter)
	c.ReturnTo = bot.CallbackData("route", "list", strconv.Itoa(page), token)
	kb := m.listKeyboard(c, page, pages, filter)
	var items [][]telego.InlineKeyboardButton
	for _, r := range shown[start:end] {
		preview, _, _ := strings.Cut(listSummary(r, filter), ", ")
		preview = strings.TrimPrefix(strings.TrimPrefix(preview, "域名 "), "domain:")
		label := fmt.Sprintf("%d. %s → %s", r.Index+1, truncateText(preview, 10), truncateText(r.Target(), 5))
		items = append(items, bot.InlineRow(bot.Button(label, c.CallbackData("view", strconv.Itoa(r.Index)))))
	}
	kb.InlineKeyboard = append(items, kb.InlineKeyboard...)
	return send(c, replace, sb.String(), kb)
}

func listSummary(r xraycfg.Rule, filter string) string {
	if filter != "" {
		if match := r.MatchingValue(strings.ToLower(filter)); match != "" {
			if r.Disabled() {
				return "（已停用）" + match
			}
			return match
		}
	}
	return r.Summary()
}

func scopeNote(r xraycfg.Rule) string {
	switch r.CatchAllScope() {
	case "UDP":
		return "匹配剩余 UDP 流量，不影响 TCP。"
	case "TCP":
		return "匹配剩余 TCP 流量，不影响 UDP。"
	case "全部":
		return "匹配全部剩余流量，后续规则不会生效。"
	}
	return ""
}

func ruleLine(r xraycfg.Rule, floor int, draft bool, filter string) string {
	marker := "  "
	switch {
	case draft:
		marker = "✏️"
	case r.Index < floor:
		marker = "🔒"
	case r.CatchAllScope() != "":
		marker = "⚠️"
	}
	line := fmt.Sprintf("%s <b>%d.</b> %s → <b>%s</b>\n",
		marker, r.Index+1, bot.Escape(truncateText(listSummary(r, filter), 60)), bot.Escape(r.Target()))
	if note := scopeNote(r); note != "" {
		line += "      <i>" + note + "</i>\n"
	}
	return line
}

// pendingRules marks the rules whose staged form differs from what is live, so
// the list cannot be read as the running config when it is not.
func (m *Module) pendingRules(draft []xraycfg.Rule) map[int]bool {
	base, ok := m.txn.BaseTemplate()
	if !ok {
		return nil
	}
	liveRules, err := xraycfg.Rules(base)
	if err != nil {
		return nil
	}
	out := map[int]bool{}
	for _, r := range draft {
		if r.Index >= len(liveRules) || !sameRule(liveRules[r.Index], r) {
			out[r.Index] = true
		}
	}
	return out
}

func sameRule(a, b xraycfg.Rule) bool {
	return reflect.DeepEqual(a.Raw, b.Raw)
}

// Match every domain and address, including those omitted from the preview.
func matching(rules []xraycfg.Rule, filter string) []xraycfg.Rule {
	if filter == "" {
		return rules
	}
	needle := strings.ToLower(filter)
	var out []xraycfg.Rule
	for _, r := range rules {
		if strings.Contains(strings.ToLower(r.Summary()+" "+r.Target()), needle) || r.MatchingValue(needle) != "" {
			out = append(out, r)
		}
	}
	return out
}

func (m *Module) listKeyboard(c *bot.Context, page, pages int, filter string) *telego.InlineKeyboardMarkup {
	token := c.Stash(filter)
	var rows [][]telego.InlineKeyboardButton
	if pages > 1 {
		var nav []telego.InlineKeyboardButton
		if page > 0 {
			nav = append(nav, bot.Button("← 上一页", c.CallbackData("list", strconv.Itoa(page-1), token)))
		}
		if page < pages-1 {
			nav = append(nav, bot.Button("下一页 →", c.CallbackData("list", strconv.Itoa(page+1), token)))
		}
		rows = append(rows, nav)
	}
	filterAction := "filter"
	filterLabel := "🔍 筛选"
	if filter != "" {
		filterLabel = "🔍 清除筛选"
		filterAction = "clearfilter"
	}
	rows = append(rows, []telego.InlineKeyboardButton{
		bot.Button("+ 新增规则", c.CallbackData("new")),
		bot.Button(filterLabel, c.CallbackData(filterAction)),
	})
	if n := m.txn.PendingCount(); n > 0 {
		rows = append(rows, bot.InlineRow(bot.Button(fmt.Sprintf("查看改动（%d 项）", n), "config:diff")))
	}
	return bot.Keyboard(append(rows, bot.InlineRow(bot.Home()))...)
}

func send(c *bot.Context, replace bool, text string, kb *telego.InlineKeyboardMarkup) error {
	if replace {
		return c.Replace(text, kb)
	}
	return c.Send(text, kb)
}

// viewWithNote shows one rule, with the outcome of the last edit on top.
func (m *Module) viewWithNote(c *bot.Context, rules []xraycfg.Rule, idx int, note string) error {
	if idx < 0 || idx >= len(rules) {
		return c.Expired()
	}
	r := rules[idx]
	floor := xraycfg.SafeFloor(rules)
	var sb strings.Builder
	if note != "" {
		sb.WriteString(note + "\n\n")
	}
	sb.WriteString(fmt.Sprintf("<b>规则 %d / %d</b>", idx+1, len(rules)))
	if m.pendingRules(rules)[idx] {
		sb.WriteString("  ✏️ <i>草稿，未提交</i>")
	} else if m.txn.PendingCount() == 0 {
		sb.WriteString("  <i>线上配置</i>")
	}
	if r.Disabled() {
		sb.WriteString(" · 已停用")
	}
	sb.WriteString(fmt.Sprintf("\n<b>出站</b>：%s\n", bot.Escape(r.Target())))
	for _, meta := range []struct{ key, label string }{{"ruleTag", "标识"}, {"comment", "备注"}} {
		if v, _ := r.Raw[meta.key].(string); v != "" {
			sb.WriteString(meta.label + "：" + bot.Escape(truncateText(v, 70)) + "\n")
		}
	}
	sb.WriteString("<b>匹配条件</b>\n" + ruleConditions(r, ""))
	if note := scopeNote(r); note != "" {
		sb.WriteString("\n⚠️ " + note)
	}
	infra := idx < floor
	if infra {
		sb.WriteString("\n🔒 <i>顺序已锁定，仍可编辑。</i>")
	}

	i := strconv.Itoa(idx)
	var rows [][]telego.InlineKeyboardButton
	if !infra {
		rows = append(rows, bot.InlineRow(
			bot.Button("↑ 上移", c.CallbackData("up", i)),
			bot.Button("↓ 下移", c.CallbackData("down", i)),
			bot.Button("移到…", c.CallbackData("moveto", i)),
		))
	}
	edit := []telego.InlineKeyboardButton{bot.Button("更换出站", c.CallbackData("chg", i))}
	if field, _ := r.MatchValues(); field != "" {
		label := "管理域名"
		if field == "ip" {
			label = "管理 IP"
		}
		edit = append(edit, bot.Button(label, c.CallbackData("vals", i)))
	}
	rows = append(rows, edit,
		bot.InlineRow(bot.Button("原始 JSON", c.CallbackData("json", i)), bot.Button("删除整条", c.CallbackData("del", i))))
	if m.txn.PendingCount() > 0 {
		rows = append(rows, bot.InlineRow(bot.Button("查看改动", "config:diff")))
	}
	rows = append(rows, bot.InlineRow(c.ReturnButton("← 返回列表", "route:list")))
	return c.Replace(sb.String(), bot.Keyboard(rows...))
}

func (m *Module) confirmDelete(c *bot.Context, rules []xraycfg.Rule, idx int) error {
	if idx < 0 || idx >= len(rules) {
		return fmt.Errorf("规则 %d 不存在", idx+1)
	}
	r := rules[idx]
	return c.Replace(
		fmt.Sprintf("删除第 %d 条规则？\n\n%s → <b>%s</b>\n\n<i>先暂存，提交后生效。</i>", idx+1, bot.Escape(r.Summary()), bot.Escape(r.Target())),
		bot.Keyboard(
			bot.InlineRow(bot.Button("🗑 确认删除", c.CallbackData("delgo", strconv.Itoa(idx)))),
			bot.InlineRow(bot.Button("取消", c.CallbackData("view", strconv.Itoa(idx)))),
		))
}

func (m *Module) deleteRule(c *bot.Context, current []xraycfg.Rule, idx int) error {
	if idx < 0 || idx >= len(current) {
		return fmt.Errorf("规则 %d 不存在", idx+1)
	}
	summary := fmt.Sprintf("删除规则 %d (%s → %s)", idx+1, current[idx].Summary(), current[idx].Target())

	edit, err := m.txn.EditAt(c.Revision, "routing", summary, func(tpl map[string]any) error {
		rules, err := xraycfg.Rules(tpl)
		if err != nil {
			return err
		}
		next, err := xraycfg.Remove(rules, idx)
		if err != nil {
			return err
		}
		xraycfg.SetRules(tpl, next)
		return nil
	})
	if err != nil {
		return err
	}
	return m.staged(c, edit, -1)
}

// move stages a reorder and stays on the moved rule, so pressing ↑ a few times
// in a row walks it up step by step.
func (m *Module) move(c *bot.Context, current []xraycfg.Rule, from, to int) error {
	if from < 0 || from >= len(current) {
		return c.Expired()
	}
	// Moving a business rule above the infrastructure prefix can swallow the
	// api inbound's own traffic, which takes the panel's gRPC API down.
	floor := xraycfg.SafeFloor(current)
	switch {
	case from < floor:
		return c.Toast("🔒 顺序已锁定")
	case to < floor && floor > 0:
		return c.Toast(fmt.Sprintf("前 %d 条的顺序已锁定", floor))
	case to < 0:
		return c.Toast("已经是第一条了")
	case to >= len(current):
		return c.Toast("已经是最后一条了")
	}
	summary := fmt.Sprintf("规则 %d 移到第 %d 位", from+1, to+1)
	edit, err := m.txn.EditAt(c.Revision, "routing", summary, func(tpl map[string]any) error {
		rules, err := xraycfg.Rules(tpl)
		if err != nil {
			return err
		}
		next, err := xraycfg.Move(rules, from, to)
		if err != nil {
			return err
		}
		xraycfg.SetRules(tpl, next)
		return nil
	})
	if err != nil {
		return err
	}
	view, err := m.txn.ViewAt(edit.Version)
	if err != nil {
		return routeError(c, err)
	}
	c.Revision = edit.Version
	rules, err := xraycfg.Rules(view.Template)
	if err != nil {
		return err
	}
	if edit.Pending == 0 {
		return m.viewWithNote(c, rules, to, fmt.Sprintf("已移到第 %d 位，恢复原样，无需提交。", to+1))
	}
	return m.viewWithNote(c, rules, to, fmt.Sprintf("✅ 已移到第 %d 位（已暂存）", to+1))
}

func routeError(c *bot.Context, err error) error {
	if errors.Is(err, txn.ErrStale) {
		return c.Expired()
	}
	return err
}

func (m *Module) staged(c *bot.Context, edit *txn.EditResult, valuesIdx int) error {
	c.Revision = edit.Version
	var actions []telego.InlineKeyboardButton
	if valuesIdx >= 0 {
		actions = append(actions, bot.Button("继续编辑", c.CallbackData("vals", strconv.Itoa(valuesIdx))))
	}
	text := "已恢复原样，无需提交。"
	label := "暂存记录"
	if edit.Pending > 0 {
		text = "✅ <b>已暂存</b> · 尚未生效\n" + bot.Escape(edit.Summary)
		label = "查看改动"
	}
	actions = append(actions, bot.Button(label, "config:diff"))
	return c.Replace(text, bot.Keyboard(actions, bot.InlineRow(c.ReturnButton("← 返回列表", "route:list"))))
}

func ruleConditions(r xraycfg.Rule, except string) string {
	names := map[string]string{"domain": "域名", "ip": "IP", "user": "用户", "inboundTag": "入站", "network": "网络", "port": "目标端口", "sourcePort": "来源端口", "source": "来源 IP", "protocol": "协议"}
	keys := make([]string, 0, len(r.Raw))
	for k := range r.Raw {
		if k != except && k != "type" && k != "ruleTag" && !xraycfg.PanelOnlyKeys[k] && k != "outboundTag" && k != "balancerTag" {
			keys = append(keys, k)
		}
	}
	sort.Strings(keys)
	var sb strings.Builder
	for _, k := range keys {
		label := names[k]
		if label == "" {
			label = k
		}
		v := r.Raw[k]
		if k == "domain" {
			if items, ok := v.([]any); ok {
				nice := append([]any(nil), items...)
				for i, item := range nice {
					if val, ok := item.(string); ok {
						nice[i] = xraycfg.MatcherLabel(val)
					}
				}
				v = nice
			}
		}
		sb.WriteString(bot.Escape(label) + "：" + conditionValue(v) + "\n")
	}
	if len(keys) == 0 && except == "" {
		return "全部流量"
	}
	return sb.String()
}

// conditionValue renders a matcher for reading: a list as its items, anything
// else as compact JSON.
func conditionValue(v any) string {
	if text, ok := v.(string); ok {
		return bot.Code(truncateText(text, 240))
	}
	if list, ok := v.([]any); ok {
		items := make([]string, 0, len(list))
		for _, item := range list {
			s, isString := item.(string)
			if !isString {
				items = nil
				break
			}
			items = append(items, s)
		}
		if items != nil {
			const shown = 12
			text := truncateText(strings.Join(items[:min(len(items), shown)], ", "), 240)
			if len(items) > shown {
				return bot.Code(text) + fmt.Sprintf(" 等 %d 个", len(items))
			}
			return bot.Code(text)
		}
	}
	value := strings.Join(strings.Fields(xraycfg.RawJSON(v)), " ")
	return bot.Code(truncateText(value, 240))
}

func (m *Module) raw(c *bot.Context, rules []xraycfg.Rule, idx int) error {
	if idx < 0 || idx >= len(rules) {
		return c.Expired()
	}
	return c.Replace(bot.Code(xraycfg.RawJSON(rules[idx].Raw)), bot.Keyboard(bot.InlineRow(bot.Back(c, "view", strconv.Itoa(idx)))))
}
