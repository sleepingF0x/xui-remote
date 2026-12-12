// Package routing edits routing.rules. Every edit is staged; nothing reaches
// the panel until the config module applies it.
package routing

import (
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
	// These start from fresh state; everything else acts on what a screen
	// showed and must still match it.
	if action != "list" && action != "clearfilter" && action != "quick" {
		if err := m.txn.CheckVersion(c.Revision); err != nil {
			return c.Expired()
		}
	}
	switch action {
	case "list":
		return m.listPage(c, args, true)
	case "clearfilter":
		return m.render(c, 0, "", true)
	case "json":
		return m.raw(c, atoi(args, 0))
	case "filter":
		c.Await("filter")
		return c.Replace("<b>🔍 筛选规则</b>\n\n发送出站名或域名片段，例如 <code>proxy</code> 或 <code>google</code>。",
			bot.Keyboard(bot.InlineRow(c.ReturnButton("取消", "route:list"))))
	case "view":
		return m.view(c, atoi(args, 0))
	case "del":
		return m.confirmDelete(c, atoi(args, 0))
	case "delgo":
		return m.deleteRule(c, atoi(args, 0))
	case "vals":
		return m.values(c, atoi(args, 0))
	case "valadd":
		return m.askValueAdd(c, atoi(args, 0))
	case "valdel":
		return m.deleteValue(c, args)
	case "chg":
		return m.pickNewTarget(c, atoi(args, 0))
	case "chgset":
		return m.retarget(c, args)
	case "moveto":
		return m.askMoveTo(c, atoi(args, 0))
	case "up":
		return m.move(c, atoi(args, 0), atoi(args, 0)-1)
	case "down":
		return m.move(c, atoi(args, 0), atoi(args, 0)+1)
	case "new":
		return m.pickTarget(c, draft{})
	case "quick":
		return m.quick(c, strings.Join(args, ":"))
	case "nt":
		return m.pickKind(c, args)
	case "nmerge":
		return m.merge(c, args)
	case "nk":
		return m.askValue(c, args)
	case "npick":
		return m.askPosition(c, args)
	case "np":
		return m.stageNew(c, args)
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
		sb.WriteString(ruleLine(r, floor, pending[r.Index]))
	}
	if n := m.txn.PendingCount(); n > 0 {
		sb.WriteString(fmt.Sprintf(
			"\n✏️ <b>%d 项改动未提交</b>：标 ✏️ 的是草稿，到「⚙️ 配置」提交后才生效。\n", n))
	}
	if pages > 1 {
		sb.WriteString(fmt.Sprintf("\n第 %d / %d 页\n", page+1, pages))
	}
	if len(shown) > 0 {
		sb.WriteString("\n<i>点规则查看和修改。🔒 是基础设施规则。</i>")
	}

	token := c.Stash(filter)
	c.ReturnTo = bot.CallbackData("route", "list", strconv.Itoa(page), token)
	kb := m.listKeyboard(c, page, pages, filter)
	var items [][]telego.InlineKeyboardButton
	for _, r := range shown[start:end] {
		label := fmt.Sprintf("%d. %s → %s", r.Index+1, truncateText(r.Summary(), 34), truncateText(r.Target(), 20))
		items = append(items, bot.InlineRow(bot.Button(label, c.CallbackData("view", strconv.Itoa(r.Index)))))
	}
	kb.InlineKeyboard = append(items, kb.InlineKeyboard...)
	return send(c, replace, sb.String(), kb)
}

func ruleLine(r xraycfg.Rule, floor int, draft bool) string {
	marker := "  "
	switch {
	case draft:
		marker = "✏️"
	case r.Index < floor:
		marker = "🔒"
	case r.IsCatchAll():
		marker = "⚠️"
	}
	line := fmt.Sprintf("%s <b>%d.</b> %s → <b>%s</b>\n",
		marker, r.Index+1, bot.Escape(truncateText(r.Summary(), 44)), bot.Escape(r.Target()))
	if r.IsCatchAll() {
		line += "      <i>catch-all，之后的规则不会生效</i>\n"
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

// matching filters on the rendered summary and target, which is what the user
// is looking at — searching the raw JSON would match fields they cannot see.
func matching(rules []xraycfg.Rule, filter string) []xraycfg.Rule {
	if filter == "" {
		return rules
	}
	needle := strings.ToLower(filter)
	var out []xraycfg.Rule
	for _, r := range rules {
		if strings.Contains(strings.ToLower(r.Summary()+" "+r.Target()), needle) {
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
		rows = append(rows, bot.InlineRow(bot.Button(fmt.Sprintf("⚙️ 提交改动（%d 项）", n), "config:diff")))
	}
	return bot.Keyboard(append(rows, bot.InlineRow(bot.Home()))...)
}

func send(c *bot.Context, replace bool, text string, kb *telego.InlineKeyboardMarkup) error {
	if replace {
		return c.Replace(text, kb)
	}
	return c.Send(text, kb)
}

func (m *Module) view(c *bot.Context, idx int) error {
	return m.viewWithNote(c, idx, "")
}

// viewWithNote shows one rule, with the outcome of the last edit on top.
func (m *Module) viewWithNote(c *bot.Context, idx int, note string) error {
	rules, err := m.rules()
	if err != nil {
		return err
	}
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
	sb.WriteString(fmt.Sprintf("\n\n<b>出站</b>：%s\n<b>匹配条件</b>\n%s", bot.Escape(r.Target()), ruleConditions(r)))
	if r.IsCatchAll() {
		sb.WriteString("\n⚠️ 匹配所有流量，排在它后面的规则不会生效。")
	}
	infra := idx < floor
	if infra {
		sb.WriteString("\n🔒 <i>基础设施规则（api 路由、私有地址封锁等），位置不能动。</i>")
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
	edit := []telego.InlineKeyboardButton{bot.Button("改出站", c.CallbackData("chg", i))}
	if field, _ := r.MatchValues(); field != "" {
		edit = append(edit, bot.Button("改匹配值", c.CallbackData("vals", i)))
	}
	rows = append(rows, edit,
		bot.InlineRow(bot.Button("原始 JSON", c.CallbackData("json", i)), bot.Button("🗑 删除", c.CallbackData("del", i))))
	if m.txn.PendingCount() > 0 {
		rows = append(rows, bot.InlineRow(bot.Button("⚙️ 去提交", "config:diff")))
	}
	rows = append(rows, bot.InlineRow(c.ReturnButton("← 返回列表", "route:list")))
	return c.Replace(sb.String(), bot.Keyboard(rows...))
}

func (m *Module) confirmDelete(c *bot.Context, idx int) error {
	rules, err := m.rules()
	if err != nil {
		return err
	}
	if idx < 0 || idx >= len(rules) {
		return fmt.Errorf("规则 %d 不存在", idx+1)
	}
	r := rules[idx]
	return c.Replace(
		fmt.Sprintf("删除规则 %d？\n\n%s → <b>%s</b>\n\n<i>删除先进暂存区，提交前都可以丢弃。</i>", idx+1, bot.Escape(r.Summary()), bot.Escape(r.Target())),
		bot.Keyboard(
			bot.InlineRow(bot.Button("🗑 确认删除", c.CallbackData("delgo", strconv.Itoa(idx)))),
			bot.InlineRow(bot.Button("取消", c.CallbackData("view", strconv.Itoa(idx)))),
		))
}

func (m *Module) deleteRule(c *bot.Context, idx int) error {
	current, err := m.rules()
	if err != nil {
		return err
	}
	if idx < 0 || idx >= len(current) {
		return fmt.Errorf("规则 %d 不存在", idx+1)
	}
	summary := fmt.Sprintf("删除规则 %d (%s → %s)", idx+1, current[idx].Summary(), current[idx].Target())

	err = m.txn.EditAt(c.Revision, "routing", summary, func(tpl map[string]any) error {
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
	return m.staged(c, summary)
}

// move stages a reorder and stays on the moved rule, so pressing ↑ a few times
// in a row walks it up step by step.
func (m *Module) move(c *bot.Context, from, to int) error {
	current, err := m.rules()
	if err != nil {
		return err
	}
	if from < 0 || from >= len(current) {
		return c.Expired()
	}
	// Moving a business rule above the infrastructure prefix can swallow the
	// api inbound's own traffic, which takes the panel's gRPC API down.
	floor := xraycfg.SafeFloor(current)
	switch {
	case from < floor:
		return c.Toast("🔒 基础设施规则的位置不能动")
	case to < floor && floor > 0:
		return c.Toast(fmt.Sprintf("已经到顶了：前 %d 条是基础设施规则，不能排到它们前面", floor))
	case to < 0:
		return c.Toast("已经是第一条了")
	case to >= len(current):
		return c.Toast("已经是最后一条了")
	}
	summary := fmt.Sprintf("规则 %d 移到第 %d 位", from+1, to+1)
	err = m.txn.EditAt(c.Revision, "routing", summary, func(tpl map[string]any) error {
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
	view, err := m.txn.View()
	if err != nil {
		return err
	}
	// The draft moved on; the buttons below must carry its new version.
	c.Revision = view.Version
	return m.viewWithNote(c, to, fmt.Sprintf("✅ 已移到第 %d 位（已暂存）", to+1))
}

func (m *Module) rules() ([]xraycfg.Rule, error) {
	tpl, err := m.txn.Inspect()
	if err != nil {
		return nil, err
	}
	return xraycfg.Rules(tpl)
}

func (m *Module) staged(c *bot.Context, summary string) error {
	n := m.txn.PendingCount()
	return c.Replace(fmt.Sprintf("✅ <b>已暂存</b>：%s\n\n<i>暂存区共 %d 项改动，提交后才生效。可以继续改，最后一起提交，只重启一次 Xray。</i>", bot.Escape(summary), n),
		bot.Keyboard(
			bot.InlineRow(bot.Button("⚙️ 去提交", "config:diff")),
			bot.InlineRow(c.ReturnButton("← 继续改规则", "route:list")),
		))
}

func ruleConditions(r xraycfg.Rule) string {
	names := map[string]string{"domain": "域名", "ip": "IP", "user": "用户", "inboundTag": "入站", "network": "网络", "port": "目标端口", "sourcePort": "来源端口", "source": "来源 IP", "protocol": "协议"}
	keys := make([]string, 0, len(r.Raw))
	for k := range r.Raw {
		if k != "type" && k != "outboundTag" && k != "balancerTag" {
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
		sb.WriteString(bot.Escape(label) + "：" + conditionValue(r.Raw[k]) + "\n")
	}
	if len(keys) == 0 {
		return "全部流量"
	}
	return sb.String()
}

// conditionValue renders a matcher for reading: a list as its items, anything
// else as compact JSON.
func conditionValue(v any) string {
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

func (m *Module) raw(c *bot.Context, idx int) error {
	rules, err := m.rules()
	if err != nil {
		return err
	}
	if idx < 0 || idx >= len(rules) {
		return c.Expired()
	}
	return c.Replace(bot.Code(xraycfg.RawJSON(rules[idx].Raw)), bot.Keyboard(bot.InlineRow(bot.Back(c, "view", strconv.Itoa(idx)))))
}
