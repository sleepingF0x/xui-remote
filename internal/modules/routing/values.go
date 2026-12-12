package routing

import (
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/mymmrac/telego"

	"github.com/sleepingF0x/xui-remote/internal/bot"
	"github.com/sleepingF0x/xui-remote/internal/txn"
	"github.com/sleepingF0x/xui-remote/internal/xraycfg"
)

const valuesPerPage = 6

// Keep the full item in the message. The index on each single-line button
// refers to the same revision and does not change when a page is opened.
func (m *Module) values(c *bot.Context, rules []xraycfg.Rule, idx, page int) error {
	if idx < 0 || idx >= len(rules) {
		return c.Expired()
	}
	r := rules[idx]
	field, vals := r.MatchValues()
	if len(vals) == 0 {
		return c.Expired()
	}
	name, add := "域名", "添加域名"
	if field == "ip" {
		name, add = "IP 和网段", "添加 IP"
	}
	var sb strings.Builder
	fmt.Fprintf(&sb, "<b>第 %d 条 · %s → %s</b>", idx+1, name, bot.Escape(r.Target()))
	if r.Disabled() {
		sb.WriteString(" · 已停用")
	}
	sb.WriteByte('\n')
	if idx < xraycfg.SafeFloor(rules) {
		sb.WriteString("🔒 顺序已锁定，仍可编辑。\n")
	}
	if other := ruleConditions(r, field); other != "" {
		sb.WriteString(other)
		fmt.Fprintf(&sb, "<i>本页只改%s。</i>\n", name)
	}
	pages := (len(vals) + valuesPerPage - 1) / valuesPerPage
	page = min(page, pages-1)
	start := page * valuesPerPage
	end := min(start+valuesPerPage, len(vals))
	i := strconv.Itoa(idx)
	rows := [][]telego.InlineKeyboardButton{bot.InlineRow(bot.Button(add, c.CallbackData("valadd", i, strconv.Itoa(page))))}
	columns := 3
	if end >= 100 {
		columns = 2
	}
	var row []telego.InlineKeyboardButton
	for vi := start; vi < end; vi++ {
		// Keep explanatory text outside tap-to-copy spans.
		v := vals[vi]
		label := bot.Code(v)
		if host, ok := strings.CutPrefix(v, "domain:"); ok && !strings.HasPrefix(host, "www.") {
			label = bot.Code(host) + "（含子域名）"
		} else if strings.HasPrefix(v, "full:") {
			label += "（仅此域名）"
		}
		fmt.Fprintf(&sb, "%d. %s\n", vi+1, label)
		if len(vals) > 1 {
			row = append(row, bot.Button(fmt.Sprintf("移除 %d", vi+1), c.CallbackData("valdel", i, strconv.Itoa(vi))))
			if len(row) == columns || vi == end-1 {
				rows = append(rows, row)
				row = nil
			}
		}
	}
	if len(vals) == 1 {
		sb.WriteString("更换时，先添加再移除。")
		rows[0] = append(rows[0], bot.BackTo(c, "返回详情", "view", i))
	} else {
		sb.WriteString("移除只改草稿。")
		if pages > 1 {
			fmt.Fprintf(&sb, " 第 %d/%d 页", page+1, pages)
			var nav []telego.InlineKeyboardButton
			if page > 0 {
				nav = append(nav, bot.Button("← 上一页", c.CallbackData("vals", i, strconv.Itoa(page-1))))
			}
			if page+1 < pages {
				nav = append(nav, bot.Button("下一页 →", c.CallbackData("vals", i, strconv.Itoa(page+1))))
			}
			rows = append(rows, nav)
		}
		rows = append(rows, bot.InlineRow(bot.BackTo(c, "返回详情", "view", i)))
	}
	return c.Replace(sb.String(), bot.Keyboard(rows...))
}

// Both the new-rule wizard and append flow keep their current prompt active
// while a user reads the examples.
func inputHint(kind string, more bool) string {
	if kind == "ip" {
		return "IP 或网段 · 每行一项\n<code>192.0.2.9</code>\n<code>192.0.2.0/24</code>\n<code>geoip:cn</code>（分类）"
	}
	if more {
		return "域名写法 · 每行一项\n<code>example.com</code> 含子域名\n<code>full:www.example.com</code> 仅此域名\n<code>domain:www.example.com</code> 保留 www. 并含子域名\n<code>geosite:netflix</code> 分类\n<code>keyword:ads</code> 关键词\n<code>regexp:^ads</code> 正则\n<code>ext:文件名:分类名</code> 外部分类"
	}
	return "域名 · 每行一项\n默认去掉 www.，包含子域名。\n仅匹配指定域名请用\n<code>full:www.example.com</code>"
}

func inputButtons(kind string, more bool, toggle string, back telego.InlineKeyboardButton) *telego.InlineKeyboardMarkup {
	if kind == "ip" {
		return bot.Keyboard(bot.InlineRow(back))
	}
	label := "更多写法"
	if more {
		label = "收起说明"
	}
	return bot.Keyboard(bot.InlineRow(bot.Button(label, toggle), back))
}

func (m *Module) askValueAdd(c *bot.Context, rules []xraycfg.Rule, args []string) error {
	idx := atoi(args, 0)
	if idx < 0 || idx >= len(rules) {
		return c.Expired()
	}
	field, _ := rules[idx].MatchValues()
	if field == "" {
		return c.Expired()
	}
	page := strconv.Itoa(max(0, atoi(args, 1)))
	more := atoi(args, 2) == 1
	c.AwaitWith("valadd", args[0])
	next := "1"
	if more {
		next = "0"
	}
	toggle := c.CallbackData("valadd", args[0], page, next)
	return c.Replace(fmt.Sprintf("<b>第 %d 条 · 添加</b>\n%s\n发送后先暂存。", idx+1, inputHint(field, more)),
		inputButtons(field, more, toggle, bot.BackTo(c, "返回列表", "vals", args[0], page)))
}

func (m *Module) valueAddReply(c *bot.Context, rules []xraycfg.Rule, payload, text string) error {
	idx, err := strconv.Atoi(payload)
	if err != nil || idx < 0 || idx >= len(rules) {
		return c.Expired()
	}
	field, _ := rules[idx].MatchValues()
	if field == "" {
		return c.Expired()
	}
	values, feedback := parseValues(field, text)
	if feedback != "" {
		c.AwaitWith("valadd", payload)
		return c.Send(feedback, bot.Keyboard(bot.InlineRow(bot.BackTo(c, "返回列表", "vals", payload))))
	}
	return m.appendValues(c, idx, draft{Kind: field, Values: values})
}

// A typed addition explicitly names a rule. A quick merge also promises
// that it is enabled, unconstrained and points at the chosen target.
func (m *Module) appendValues(c *bot.Context, idx int, d draft) error {
	edit, err := m.txn.EditAndDescribeAt(c.Revision, "routing", func(tpl map[string]any) (string, error) {
		rules, err := xraycfg.Rules(tpl)
		if err != nil {
			return "", err
		}
		if idx < 0 || idx >= len(rules) {
			return "", txn.ErrStale
		}
		r := rules[idx]
		field, existing := r.MatchValues()
		if field == "" || field != d.Kind || (d.Target != "" && !canMerge(r, d, xraycfg.SafeFloor(rules))) {
			return "", txn.ErrStale
		}
		added := dedupe(existing, d.Values)
		if len(added) == 0 {
			return "", txn.ErrNoChanges
		}
		r.Raw[field] = toAny(append(existing, added...))
		summary := fmt.Sprintf("第 %d 条 · 新增 %s", idx+1, xraycfg.MatcherLabel(added[0]))
		if len(added) > 1 {
			summary += fmt.Sprintf(" 等 %d 项", len(added))
		}
		if skipped := len(d.Values) - len(added); skipped > 0 {
			summary += fmt.Sprintf("\n跳过 %d 个重复项。", skipped)
		}
		if r.Disabled() {
			summary += "\n规则仍停用。"
		}
		return summary, nil
	})
	if errors.Is(err, txn.ErrNoChanges) {
		if d.Target != "" {
			return c.Toast("已在该规则中，未添加。")
		}
		c.AwaitWith("valadd", strconv.Itoa(idx))
		return c.Send("内容已存在，未添加。可继续发送其他项。", bot.Keyboard(bot.InlineRow(bot.BackTo(c, "返回列表", "vals", strconv.Itoa(idx)))))
	}
	if err != nil {
		return routeError(c, err)
	}
	return m.staged(c, edit, idx)
}

func (m *Module) deleteValue(c *bot.Context, rules []xraycfg.Rule, args []string) error {
	idx, vi := atoi(args, 0), atoi(args, 1)
	if idx < 0 || idx >= len(rules) {
		return fmt.Errorf("规则 %d 不存在", idx+1)
	}
	field, vals := rules[idx].MatchValues()
	if field == "" || vi < 0 || vi >= len(vals) {
		return c.Expired()
	}
	if len(vals) == 1 {
		return c.Toast("至少保留 1 项。请先添加新项。")
	}

	removed := vals[vi]
	summary := fmt.Sprintf("第 %d 条 · 移除 %s", idx+1, xraycfg.MatcherLabel(removed))
	edit, err := m.txn.EditAt(c.Revision, "routing", summary, func(tpl map[string]any) error {
		staged, err := xraycfg.Rules(tpl)
		if err != nil {
			return err
		}
		if idx >= len(staged) {
			return fmt.Errorf("规则 %d 不存在", idx+1)
		}
		kept := append(append([]string{}, vals[:vi]...), vals[vi+1:]...)
		staged[idx].Raw[field] = toAny(kept)
		xraycfg.SetRules(tpl, staged)
		return nil
	})
	if err != nil {
		return routeError(c, err)
	}
	return m.staged(c, edit, idx)
}

// dedupe keeps only values the rule does not already carry, so re-adding one
// does not grow the list with duplicates.
func dedupe(existing, candidates []string) []string {
	have := make(map[string]bool, len(existing))
	for _, v := range existing {
		have[strings.ToLower(v)] = true
	}
	var out []string
	for _, v := range candidates {
		key := strings.ToLower(v)
		if have[key] {
			continue
		}
		have[key] = true
		out = append(out, v)
	}
	return out
}

func toAny(values []string) []any {
	out := make([]any, len(values))
	for i, v := range values {
		out[i] = v
	}
	return out
}
