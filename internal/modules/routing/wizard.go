package routing

import (
	"encoding/json"
	"fmt"
	"net"
	"net/url"
	"regexp"
	"strconv"
	"strings"

	"github.com/mymmrac/telego"

	"github.com/sleepingF0x/xui-remote/internal/bot"
	"github.com/sleepingF0x/xui-remote/internal/detect"
	"github.com/sleepingF0x/xui-remote/internal/xraycfg"
)

// draft is the wizard's partial rule, carried between steps as a stashed token
// so no per-chat state has to be tracked separately.
type draft struct {
	Target   string   `json:"t"`
	Balancer bool     `json:"b,omitempty"`
	Kind     string   `json:"k"`
	Values   []string `json:"v"`
}

func (d draft) encode() string {
	raw, _ := json.Marshal(d)
	return string(raw)
}

func decodeDraft(s string) (draft, error) {
	var d draft
	err := json.Unmarshal([]byte(s), &d)
	return d, err
}

func (d draft) target() xraycfg.Target { return xraycfg.Target{Tag: d.Target, Balancer: d.Balancer} }

// header names the wizard step and what the rule holds so far.
func (d draft) header(step string) string {
	var sb strings.Builder
	sb.WriteString("<b>新增路由规则</b>")
	if step != "" {
		sb.WriteString(" · " + step)
	}
	sb.WriteString("\n")
	if len(d.Values) > 0 {
		sb.WriteString("\n匹配：" + bot.Escape(previewValues(d.Values)))
	}
	if d.Target != "" {
		sb.WriteString("\n出站：<b>" + bot.Escape(d.target().Label()) + "</b>")
	}
	return sb.String()
}

func previewValues(values []string) string {
	if len(values) <= 4 {
		return strings.Join(values, ", ")
	}
	return strings.Join(values[:4], ", ") + fmt.Sprintf(" 等 %d 个", len(values))
}

// pickTarget asks where the traffic goes. A draft that already carries its
// values, from a domain sent as plain text, goes straight to placement next.
func (m *Module) pickTarget(c *bot.Context, tpl map[string]any, d draft) error {
	targets := xraycfg.TargetChoices(tpl)
	if len(targets) == 0 {
		return fmt.Errorf("配置里没有任何出站，先到网页面板添加一个")
	}
	var choices []telego.InlineKeyboardButton
	for _, tag := range targets {
		next := d
		next.Target, next.Balancer = tag.Tag, tag.Balancer
		choices = append(choices, bot.Button(tag.Label(), c.CallbackData("nt", c.Stash(next.encode()))))
	}
	rows := bot.ChoiceRows(choices)
	rows = append(rows, bot.InlineRow(bot.BackTo(c, "取消", "list")))
	step := "选择出站"
	if len(d.Values) > 0 {
		step = ""
	}
	header := d.header(step)
	if len(d.Values) == 1 && strings.HasPrefix(d.Values[0], "domain:") {
		header += "（含子域名）"
	}
	return c.Replace(header+"\n流量走哪个出站？", bot.Keyboard(rows...))
}

// quick starts a rule from a destination sent as plain text.
func (m *Module) quick(c *bot.Context, value string) error {
	view, err := m.txn.View()
	if err != nil {
		return err
	}
	c.Revision = view.Version
	kind := "domain"
	switch detect.Classify(value).Kind {
	case detect.KindIP, detect.KindCIDR:
		kind = "ip"
	}
	values := normalizeValues(kind, value)
	if len(values) == 0 || len(invalidValues(kind, values)) > 0 {
		return fmt.Errorf("“%s” 不能用作路由匹配值", value)
	}
	return m.pickTarget(c, view.Template, draft{Kind: kind, Values: values})
}

func (m *Module) loadDraft(c *bot.Context, args []string) (draft, bool) {
	if len(args) == 0 {
		return draft{}, false
	}
	raw, ok := c.Unstash(args[0])
	if !ok {
		return draft{}, false
	}
	d, err := decodeDraft(raw)
	return d, err == nil
}

func (m *Module) pickKind(c *bot.Context, rules []xraycfg.Rule, args []string) error {
	d, ok := m.loadDraft(c, args)
	if !ok {
		return c.Expired()
	}
	if len(d.Values) > 0 {
		return m.preview(c, rules, d)
	}
	return c.Replace(d.header("选择条件"),
		bot.Keyboard(
			bot.InlineRow(
				bot.Button("域名 / 分类", c.CallbackData("nk", args[0], "domain")),
				bot.Button("IP / 网段", c.CallbackData("nk", args[0], "ip")),
			),
			bot.InlineRow(bot.BackTo(c, "取消", "list")),
		))
}

func (m *Module) askValue(c *bot.Context, args []string) error {
	if len(args) < 2 {
		return c.Expired()
	}
	d, ok := m.loadDraft(c, args)
	if !ok {
		return c.Expired()
	}
	d.Kind = args[1]
	c.AwaitWith("value", d.encode())

	more := atoi(args, 2) == 1
	next := "1"
	if more {
		next = "0"
	}
	kb := inputButtons(d.Kind, more, c.CallbackData("nk", args[0], d.Kind, next), bot.BackTo(c, "取消", "list"))
	return c.Replace(d.header("")+"\n"+inputHint(d.Kind, more)+"\n下一步选择添加方式。", kb)
}

func (m *Module) askPosition(c *bot.Context, rules []xraycfg.Rule, args []string) error {
	d, ok := m.loadDraft(c, args)
	if !ok {
		return c.Expired()
	}
	c.AwaitWith("position", d.encode())
	return c.Replace(positionPrompt(rules, d),
		bot.Keyboard(bot.InlineRow(bot.BackTo(c, "取消", "list"))))
}

// mergeCandidates are rules the new values could simply join: same target,
// same kind of matcher, and no other condition that would narrow them.
func mergeCandidates(rules []xraycfg.Rule, d draft) []xraycfg.Rule {
	floor := xraycfg.SafeFloor(rules)
	var out []xraycfg.Rule
	for _, r := range rules {
		if canMerge(r, d, floor) {
			out = append(out, r)
		}
	}
	return out
}

func canMerge(r xraycfg.Rule, d draft, floor int) bool {
	field, _ := r.MatchValues()
	return r.Index >= floor && !r.Disabled() && d.target().Matches(r) && field == d.Kind && plainRule(r, field)
}

// plainRule reports a rule that matches on field alone.
func plainRule(r xraycfg.Rule, field string) bool {
	for k := range r.Raw {
		switch k {
		case field, "type", "outboundTag", "balancerTag", "ruleTag", "enabled", "comment":
		default:
			return false
		}
	}
	return true
}

// preview is the last step: where the new values go. Joining an existing rule
// that already sends traffic to the same place is offered first, because it
// is what keeps a rule list short.
func (m *Module) preview(c *bot.Context, rules []xraycfg.Rule, d draft) error {
	suggested := xraycfg.SuggestPosition(rules)
	floor := xraycfg.SafeFloor(rules)
	token := c.Stash(d.encode())

	var body strings.Builder
	body.WriteString(d.header(""))
	var rows [][]telego.InlineKeyboardButton
	var already []string
	for _, r := range mergeCandidates(rules, d) {
		_, existing := r.MatchValues()
		if len(dedupe(existing, d.Values)) == 0 {
			already = append(already, strconv.Itoa(r.Index+1))
			continue
		}
		if len(rows) < 3 {
			fmt.Fprintf(&body, "\n第 %d 条 · %s", r.Index+1, bot.Escape(truncateText(r.Summary(), 45)))
			rows = append(rows, bot.InlineRow(bot.Button(
				fmt.Sprintf("并入第 %d 条", r.Index+1),
				c.CallbackData("nmerge", token, strconv.Itoa(r.Index)))))
		}
	}
	if len(already) > 0 {
		body.WriteString(fmt.Sprintf("\n\nℹ️ 第 %s 条已经包含这些内容。", strings.Join(already, "、")))
	}
	body.WriteString("\n\n放在哪里？")
	if len(rows) > 0 {
		body.WriteString("并入会保留原有内容。")
	}
	if floor > 0 {
		body.WriteString(fmt.Sprintf("\n<i>前 %d 条顺序固定。</i>", floor))
	}

	suggestLabel := fmt.Sprintf("第 %d 位新建（推荐）", suggested+1)
	if suggested == len(rules) {
		suggestLabel = "末尾新建（推荐）"
	}
	rows = append(rows, bot.InlineRow(bot.Button(suggestLabel, c.CallbackData("np", token, strconv.Itoa(suggested)))))
	var positions []telego.InlineKeyboardButton
	if suggested != floor {
		positions = append(positions, bot.Button(fmt.Sprintf("第 %d 位新建", floor+1), c.CallbackData("np", token, strconv.Itoa(floor))))
	}
	if suggested != len(rules) {
		positions = append(positions, bot.Button("末尾新建", c.CallbackData("np", token, strconv.Itoa(len(rules)))))
	}
	if len(positions) > 0 {
		rows = append(rows, positions)
	}
	if len(rules) > floor {
		rows = append(rows, bot.InlineRow(bot.Button("指定位置…", c.CallbackData("npick", token))))
	}
	rows = append(rows, bot.InlineRow(bot.BackTo(c, "取消", "list")))
	return c.Replace(body.String(), bot.Keyboard(rows...))
}

// merge adds the draft's values to an existing rule instead of a new one.
func (m *Module) merge(c *bot.Context, args []string) error {
	d, ok := m.loadDraft(c, args)
	if !ok || len(args) < 2 {
		return c.Expired()
	}
	idx, err := strconv.Atoi(args[1])
	if err != nil {
		return c.Expired()
	}
	if d.Target == "" || len(d.Values) == 0 || len(invalidValues(d.Kind, d.Values)) > 0 {
		return c.Expired()
	}
	return m.appendValues(c, idx, d)
}

// positionPrompt renders the current ordering with the infrastructure prefix
// marked, then states the range the new rule may take.
func positionPrompt(rules []xraycfg.Rule, d draft) string {
	floor := xraycfg.SafeFloor(rules)
	var sb strings.Builder
	sb.WriteString(fmt.Sprintf("<b>插到第几位？</b>\n\n新规则：%s → <b>%s</b>\n\n<b>当前规则</b>\n",
		bot.Escape(previewValues(d.Values)), bot.Escape(d.target().Label())))
	for _, r := range rules {
		mark := " "
		if r.Index < floor {
			mark = "🔒"
		} else if r.CatchAllScope() != "" {
			mark = "⚠️"
		}
		sb.WriteString(fmt.Sprintf("%s %d. %s → <b>%s</b>\n",
			mark, r.Index+1, bot.Escape(truncateText(r.Summary(), 46)), bot.Escape(r.Target())))
	}
	if floor > 0 {
		sb.WriteString(fmt.Sprintf("\n🔒 前 %d 条顺序已锁定。\n", floor))
	}
	sb.WriteString(fmt.Sprintf("\n发送一个序号 <b>%d</b> – <b>%d</b>（新规则占据该位置，原有规则顺延）：",
		floor+1, len(rules)+1))
	return sb.String()
}

func (m *Module) PromptWith(c *bot.Context, key, payload, text string) error {
	if key == "filter" {
		if strings.TrimSpace(text) == "-" {
			return m.render(c, 0, "", false)
		}
		return m.render(c, 0, strings.TrimSpace(text), false)
	}
	view, err := m.txn.ViewAt(c.Revision)
	if err != nil {
		return routeError(c, err)
	}
	rules, err := xraycfg.Rules(view.Template)
	if err != nil {
		return err
	}
	switch key {
	case "position":
		return m.positionReply(c, rules, payload, text)
	case "moveto":
		return m.moveToReply(c, rules, payload, text)
	case "valadd":
		return m.valueAddReply(c, rules, payload, text)
	}
	if key != "value" {
		return nil
	}
	d, err := decodeDraft(payload)
	if err != nil {
		return c.Expired()
	}
	values, feedback := parseValues(d.Kind, text)
	if feedback != "" {
		c.AwaitWith("value", payload)
		return c.Send(feedback, bot.Keyboard(bot.InlineRow(bot.BackTo(c, "取消", "list"))))
	}
	d.Values = values
	return m.preview(c, rules, d)
}

// positionReply validates a typed position and stages the rule, re-asking
// rather than silently clamping so the operator sees why a choice was refused.
func (m *Module) positionReply(c *bot.Context, rules []xraycfg.Rule, payload, text string) error {
	d, err := decodeDraft(payload)
	if err != nil {
		return err
	}
	idx, err := validatePosition(rules, text)
	if err != nil {
		// Keep the prompt open so a typo does not drop the half-built rule.
		c.AwaitWith("position", payload)
		return err
	}
	return m.stage(c, d, idx)
}

// validatePosition turns a typed 1-based position into an index, refusing
// anything inside the infrastructure prefix instead of quietly clamping it.
// An insert may take the slot past the last rule; a move may not.
func validatePosition(rules []xraycfg.Rule, text string) (int, error) {
	return validatePositionIn(rules, text, true)
}

func validatePositionIn(rules []xraycfg.Rule, text string, insert bool) (int, error) {
	floor := xraycfg.SafeFloor(rules)
	hi := len(rules)
	if insert {
		hi++
	}
	lo := floor + 1

	n, err := strconv.Atoi(strings.TrimSpace(text))
	if err != nil {
		return 0, fmt.Errorf("%q 不是数字。发送 %d – %d 之间的序号", strings.TrimSpace(text), lo, hi)
	}
	if n < lo {
		if floor > 0 && n >= 1 {
			return 0, fmt.Errorf("第 %d 位已锁定，请输入 %d – %d", n, lo, hi)
		}
		return 0, fmt.Errorf("序号从 %d 开始", lo)
	}
	if n > hi {
		return 0, fmt.Errorf("只有 %d 条规则，最大可填 %d", len(rules), hi)
	}
	return n - 1, nil
}

func (m *Module) askMoveTo(c *bot.Context, rules []xraycfg.Rule, idx int) error {
	if idx < 0 || idx >= len(rules) {
		return fmt.Errorf("规则 %d 不存在", idx+1)
	}
	if floor := xraycfg.SafeFloor(rules); idx < floor {
		return c.Toast("🔒 顺序已锁定")
	}
	c.AwaitWith("moveto", strconv.Itoa(idx))
	return c.Replace(movePrompt(rules, idx),
		bot.Keyboard(bot.InlineRow(bot.Back(c, "view", strconv.Itoa(idx)))))
}

func movePrompt(rules []xraycfg.Rule, from int) string {
	floor := xraycfg.SafeFloor(rules)
	var sb strings.Builder
	sb.WriteString(fmt.Sprintf("<b>把第 %d 条移到哪里？</b>\n\n<b>当前规则</b>\n", from+1))
	for _, r := range rules {
		mark := " "
		switch {
		case r.Index == from:
			mark = "👉"
		case r.Index < floor:
			mark = "🔒"
		case r.CatchAllScope() != "":
			mark = "⚠️"
		}
		sb.WriteString(fmt.Sprintf("%s %d. %s → <b>%s</b>\n",
			mark, r.Index+1, bot.Escape(truncateText(r.Summary(), 46)), bot.Escape(r.Target())))
	}
	if floor > 0 {
		sb.WriteString(fmt.Sprintf("\n🔒 前 %d 条顺序已锁定。\n", floor))
	}
	sb.WriteString(fmt.Sprintf("\n发送目标序号 <b>%d</b> – <b>%d</b>：", floor+1, len(rules)))
	return sb.String()
}

func (m *Module) moveToReply(c *bot.Context, rules []xraycfg.Rule, payload, text string) error {
	from, err := strconv.Atoi(payload)
	if err != nil {
		return fmt.Errorf("规则序号丢失，请重新选择")
	}
	to, err := validatePositionIn(rules, text, false)
	if err != nil {
		c.AwaitWith("moveto", payload)
		return err
	}
	if to == from {
		c.AwaitWith("moveto", payload)
		return fmt.Errorf("它已经在第 %d 位了，发送别的序号", to+1)
	}
	return m.move(c, rules, from, to)
}

func (m *Module) stageNew(c *bot.Context, args []string) error {
	d, ok := m.loadDraft(c, args)
	if !ok || len(args) < 2 {
		return c.Expired()
	}
	pos, err := strconv.Atoi(args[1])
	if err != nil {
		return c.Expired()
	}
	return m.stage(c, d, pos)
}

func (m *Module) stage(c *bot.Context, d draft, pos int) error {
	if (d.Kind != "ip" && d.Kind != "domain") || d.Target == "" || len(d.Values) == 0 || len(invalidValues(d.Kind, d.Values)) != 0 {
		return c.Expired()
	}
	rule := xraycfg.Rule{Raw: map[string]any{"type": "field", d.Kind: toAny(d.Values)}}
	d.target().Apply(rule)
	edit, err := m.txn.EditAndDescribeAt(c.Revision, "routing", func(tpl map[string]any) (string, error) {
		rules, err := xraycfg.Rules(tpl)
		if err != nil {
			return "", err
		}
		at := xraycfg.ClampPosition(rules, pos)
		xraycfg.SetRules(tpl, xraycfg.Insert(rules, at, rule))
		return fmt.Sprintf("新增第 %d 条 · %s → %s", at+1, previewValues(d.Values), d.target().Label()), nil
	})
	if err != nil {
		return routeError(c, err)
	}
	return m.staged(c, edit, -1)
}

// normalizeValues splits user input and makes every domain entry explicit. A
// bare string in an Xray routing rule is a substring match, far broader than
// the suffix match the same text means in a geosite source file.
func normalizeValues(kind, text string) []string {
	var out []string
	for _, f := range splitValues(text) {
		if kind == "domain" && !hasRoutingPrefix(f) {
			// A pasted link means its host.
			if u, err := url.Parse(f); err == nil && strings.Contains(f, "://") && u.Hostname() != "" {
				f = u.Hostname()
			}
			f = "domain:" + strings.TrimPrefix(strings.ToLower(strings.TrimSuffix(f, ".")), "www.")
		}
		out = append(out, f)
	}
	return out
}

// splitValues breaks input on whitespace and on commas, including the
// full-width ones a Chinese keyboard types; a regexp keeps its commas.
func splitValues(text string) []string {
	var out []string
	for _, field := range strings.Fields(text) {
		if strings.HasPrefix(strings.ToLower(field), "regexp:") {
			out = append(out, field)
			continue
		}
		for _, part := range strings.FieldsFunc(field, func(r rune) bool { return r == ',' || r == '，' || r == '、' }) {
			if part = strings.TrimSpace(part); part != "" {
				out = append(out, part)
			}
		}
	}
	return out
}

// invalidValues lists entries Xray would reject or that can never match, so
// they are refused before a typo reaches the config and takes the core down
// at apply time.
func invalidValues(kind string, values []string) []string {
	var bad []string
	for _, v := range values {
		if !validValue(kind, v) {
			bad = append(bad, v)
		}
	}
	return bad
}

var domainValueRe = regexp.MustCompile(`^(?i)[a-z0-9_*]([a-z0-9_*.-]*[a-z0-9_*])?$`)

func validValue(kind, v string) bool {
	prefix, rest, _ := strings.Cut(v, ":")
	if strings.EqualFold(prefix, "ext") {
		file, category, ok := strings.Cut(rest, ":")
		return ok && strings.TrimSpace(file) != "" && strings.TrimSpace(category) != "" && !strings.Contains(category, ":")
	}
	if kind == "ip" {
		if strings.EqualFold(prefix, "geoip") {
			return rest != ""
		}
		if net.ParseIP(v) != nil {
			return true
		}
		_, _, err := net.ParseCIDR(v)
		return err == nil
	}
	switch strings.ToLower(prefix) {
	case "domain", "full":
		// An address belongs in an IP rule; a domain rule never sees one.
		return rest != "" && net.ParseIP(rest) == nil && domainValueRe.MatchString(rest)
	case "regexp":
		_, err := regexp.Compile(rest)
		return rest != "" && err == nil
	case "keyword", "geosite":
		return rest != ""
	}
	return false
}

// Keep the original input for errors. A malformed item rejects the whole batch.
func parseValues(kind, text string) ([]string, string) {
	values := normalizeValues(kind, text)
	if len(values) == 0 {
		return nil, "未读到内容，请每行发送一项。"
	}
	for i, v := range values {
		if validValue(kind, v) {
			continue
		}
		original := splitValues(text)[i]
		reason := "域名格式有误"
		switch {
		case kind == "ip":
			reason = "IP 或网段格式有误"
		case strings.HasPrefix(strings.ToLower(v), "regexp:"):
			reason = "正则格式有误"
		case net.ParseIP(strings.TrimPrefix(v, "domain:")) != nil:
			reason = "IP 请用 IP 规则"
		}
		if strings.HasPrefix(strings.ToLower(v), "ext:") {
			reason = "外部分类请用 ext:文件名:分类名"
		}
		return nil, fmt.Sprintf("第 %d 项%s　%s\n本次未添加，请修正后整批重发。", i+1, reason, bot.Code(truncateText(original, 90)))
	}
	return values, ""
}

func hasRoutingPrefix(s string) bool {
	for _, p := range []string{"domain:", "full:", "keyword:", "regexp:", "geosite:", "ext:"} {
		if strings.HasPrefix(strings.ToLower(s), p) {
			return true
		}
	}
	return false
}

func atoi(args []string, i int) int {
	if i >= len(args) {
		return -1
	}
	n, err := strconv.Atoi(args[i])
	if err != nil {
		return -1
	}
	return n
}

func truncateText(s string, max int) string {
	runes := []rune(s)
	if len(runes) <= max {
		return s
	}
	return string(runes[:max]) + "…"
}

// pickNewTarget lists every outbound and balancer as a retarget option for an
// existing rule; only the target field changes, so the rule keeps its position.
func (m *Module) pickNewTarget(c *bot.Context, tpl map[string]any, rules []xraycfg.Rule, idx int) error {
	if idx < 0 || idx >= len(rules) {
		return fmt.Errorf("规则 %d 不存在", idx+1)
	}
	current := rules[idx].Target()

	var choices []telego.InlineKeyboardButton
	for _, tag := range xraycfg.TargetChoices(tpl) {
		label := tag.Label()
		if tag.Matches(rules[idx]) {
			label = "• " + tag.Label()
		}
		choices = append(choices, bot.Button(label, c.CallbackData("chgset", strconv.Itoa(idx), c.Stash(draft{Target: tag.Tag, Balancer: tag.Balancer}.encode()))))
	}
	rows := bot.ChoiceRows(choices)
	rows = append(rows, bot.InlineRow(bot.Button("取消", c.CallbackData("view", strconv.Itoa(idx)))))

	return c.Replace(fmt.Sprintf("<b>规则 %d</b>\n%s\n\n当前出站 <b>%s</b>，改成哪个？",
		idx+1, bot.Escape(rules[idx].Summary()), bot.Escape(current)), bot.Keyboard(rows...))
}

func (m *Module) retarget(c *bot.Context, rules []xraycfg.Rule, args []string) error {
	if len(args) < 2 {
		return nil
	}
	idx, err := strconv.Atoi(args[0])
	if err != nil {
		return fmt.Errorf("规则序号无效")
	}
	raw, ok := c.Unstash(args[1])
	if !ok {
		return c.Expired()
	}
	selected, err := decodeDraft(raw)
	if err != nil {
		return c.Expired()
	}
	tag := selected.Target
	if idx < 0 || idx >= len(rules) {
		return fmt.Errorf("规则 %d 不存在", idx+1)
	}
	isBalancer := selected.Balancer
	before := rules[idx].Target()
	if (xraycfg.Target{Tag: tag, Balancer: isBalancer}).Matches(rules[idx]) {
		return c.Toast("已经是这个出站了")
	}

	summary := fmt.Sprintf("规则 %d 出站 %s → %s", idx+1, before, tag)
	edit, err := m.txn.EditAt(c.Revision, "routing", summary,
		func(tpl map[string]any) error {
			staged, err := xraycfg.Rules(tpl)
			if err != nil {
				return err
			}
			if idx >= len(staged) {
				return fmt.Errorf("规则 %d 不存在", idx+1)
			}
			(xraycfg.Target{Tag: tag, Balancer: isBalancer}).Apply(staged[idx])
			xraycfg.SetRules(tpl, staged)
			return nil
		})
	if err != nil {
		return err
	}
	return m.staged(c, edit, -1)
}
