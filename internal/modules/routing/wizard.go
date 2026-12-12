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
func (m *Module) pickTarget(c *bot.Context, d draft) error {
	tpl, err := m.txn.Inspect()
	if err != nil {
		return err
	}
	targets := xraycfg.TargetChoices(tpl)
	if len(targets) == 0 {
		return fmt.Errorf("配置里没有任何出站，先到网页面板添加一个")
	}
	var rows [][]telego.InlineKeyboardButton
	var row []telego.InlineKeyboardButton
	for _, tag := range targets {
		next := d
		next.Target, next.Balancer = tag.Tag, tag.Balancer
		row = append(row, bot.Button(tag.Label(), c.CallbackData("nt", c.Stash(next.encode()))))
		if len(row) == 2 {
			rows = append(rows, row)
			row = nil
		}
	}
	if len(row) > 0 {
		rows = append(rows, row)
	}
	rows = append(rows, bot.InlineRow(bot.BackTo(c, "取消", "list")))
	step := "1/3"
	if len(d.Values) > 0 {
		step = ""
	}
	return c.Replace(d.header(step)+"\n流量走哪个出站？", bot.Keyboard(rows...))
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
	return m.pickTarget(c, draft{Kind: kind, Values: values})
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

func (m *Module) pickKind(c *bot.Context, args []string) error {
	d, ok := m.loadDraft(c, args)
	if !ok {
		return c.Expired()
	}
	if len(d.Values) > 0 {
		return m.preview(c, d)
	}
	return c.Replace(d.header("2/3")+"\n按什么匹配？",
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

	hint := "发送域名，多个用空格、逗号或换行分隔：\n\n" +
		"<code>example.com</code>  含所有子域名\n" +
		"<code>full:a.example.com</code>  只匹配这一个\n" +
		"<code>keyword:ads</code>  包含关键字\n" +
		"<code>geosite:netflix</code>  官方分类\n" +
		"<code>ext:custom.dat:CRYPTO</code>  自定义分类"
	if d.Kind == "ip" {
		hint = "发送 IP、网段或分类，多个用空格、逗号或换行分隔：\n\n" +
			"<code>1.1.1.1</code>\n<code>10.0.0.0/8</code>\n<code>geoip:cn</code>"
	}
	return c.Replace(d.header("3/3")+"\n"+hint,
		bot.Keyboard(bot.InlineRow(bot.BackTo(c, "取消", "list"))))
}

func (m *Module) askPosition(c *bot.Context, args []string) error {
	d, ok := m.loadDraft(c, args)
	if !ok {
		return c.Expired()
	}
	rules, err := m.rules()
	if err != nil {
		return err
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
		if r.Index < floor || r.Disabled() || !d.target().Matches(r) {
			continue
		}
		field, _ := r.MatchValues()
		if field != d.Kind || !plainRule(r, field) {
			continue
		}
		out = append(out, r)
	}
	return out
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
func (m *Module) preview(c *bot.Context, d draft) error {
	rules, err := m.rules()
	if err != nil {
		return err
	}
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
			rows = append(rows, bot.InlineRow(bot.Button(
				fmt.Sprintf("并入第 %d 条（%s）", r.Index+1, truncateText(r.Summary(), 24)),
				c.CallbackData("nmerge", token, strconv.Itoa(r.Index)))))
		}
	}
	if len(already) > 0 {
		body.WriteString(fmt.Sprintf("\n\nℹ️ 第 %s 条已经包含这些值，并指向同一出站。", strings.Join(already, "、")))
	}
	body.WriteString("\n\n放在哪里？")
	if len(rows) > 0 {
		body.WriteString("可以并入已有的同出站规则，或新建一条。")
	}
	if floor > 0 {
		body.WriteString(fmt.Sprintf("\n<i>前 %d 条是基础设施规则，新规则只能排在它们后面。</i>", floor))
	}

	suggestLabel := fmt.Sprintf("新建在第 %d 位（推荐）", suggested+1)
	if suggested < len(rules) {
		suggestLabel = fmt.Sprintf("新建在第 %d 位（兜底规则之前）", suggested+1)
	}
	rows = append(rows,
		bot.InlineRow(bot.Button(suggestLabel, c.CallbackData("np", token, strconv.Itoa(suggested)))),
		bot.InlineRow(
			bot.Button(fmt.Sprintf("最前（第 %d 位）", floor+1), c.CallbackData("np", token, strconv.Itoa(floor))),
			bot.Button("末尾", c.CallbackData("np", token, strconv.Itoa(len(rules)))),
		),
		bot.InlineRow(bot.Button("指定序号…", c.CallbackData("npick", token))),
		bot.InlineRow(bot.BackTo(c, "取消", "list")),
	)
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
	rules, err := m.rules()
	if err != nil {
		return err
	}
	if idx < 0 || idx >= len(rules) {
		return c.Expired()
	}
	field, existing := rules[idx].MatchValues()
	if field != d.Kind || !d.target().Matches(rules[idx]) {
		return c.Expired()
	}
	added := dedupe(existing, d.Values)
	if len(added) == 0 {
		return c.Toast("这些值已经都在这条规则里了")
	}
	summary := fmt.Sprintf("规则 %d 添加 %s: %s", idx+1, field, strings.Join(added, ", "))
	err = m.txn.EditAt(c.Revision, "routing", summary, func(tpl map[string]any) error {
		staged, err := xraycfg.Rules(tpl)
		if err != nil {
			return err
		}
		if idx >= len(staged) {
			return fmt.Errorf("规则 %d 不存在", idx+1)
		}
		staged[idx].Raw[field] = toAny(append(append([]string{}, existing...), added...))
		xraycfg.SetRules(tpl, staged)
		return nil
	})
	if err != nil {
		return err
	}
	return m.staged(c, summary)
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
		} else if r.IsCatchAll() {
			mark = "⚠️"
		}
		sb.WriteString(fmt.Sprintf("%s %d. %s → <b>%s</b>\n",
			mark, r.Index+1, bot.Escape(truncateText(r.Summary(), 46)), bot.Escape(r.Target())))
	}
	if floor > 0 {
		sb.WriteString(fmt.Sprintf("\n🔒 前 %d 条是基础设施规则，顺序承重，不能插到它们中间。\n", floor))
	}
	sb.WriteString(fmt.Sprintf("\n发送一个序号 <b>%d</b> – <b>%d</b>（新规则占据该位置，原有规则顺延）：",
		floor+1, len(rules)+1))
	return sb.String()
}

func (m *Module) PromptWith(c *bot.Context, key, payload, text string) error {
	if key != "filter" {
		if err := m.txn.CheckVersion(c.Revision); err != nil {
			return c.Expired()
		}
	}
	if key == "position" {
		return m.positionReply(c, payload, text)
	}
	if key == "moveto" {
		return m.moveToReply(c, payload, text)
	}
	if key == "valadd" {
		return m.valueAddReply(c, payload, text)
	}
	if key == "filter" {
		if strings.TrimSpace(text) == "-" {
			return m.render(c, 0, "", false)
		}
		return m.render(c, 0, strings.TrimSpace(text), false)
	}
	if key != "value" {
		return nil
	}
	d, err := decodeDraft(payload)
	if err != nil {
		return c.Expired()
	}
	values := normalizeValues(d.Kind, text)
	if len(values) == 0 {
		c.AwaitWith("value", payload)
		return fmt.Errorf("没读到匹配值，请重新发送")
	}
	if bad := invalidValues(d.Kind, values); len(bad) > 0 {
		c.AwaitWith("value", payload)
		return c.Send(fmt.Sprintf("⚠️ 这些值用不了：%s\n\n%s。请改好后重新发送全部值：",
			bot.Escape(strings.Join(bad, ", ")), valueHint(d.Kind)),
			bot.Keyboard(bot.InlineRow(bot.BackTo(c, "取消", "list"))))
	}
	d.Values = values
	return m.preview(c, d)
}

// positionReply validates a typed position and stages the rule, re-asking
// rather than silently clamping so the operator sees why a choice was refused.
func (m *Module) positionReply(c *bot.Context, payload, text string) error {
	d, err := decodeDraft(payload)
	if err != nil {
		return err
	}
	rules, err := m.rules()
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
			return 0, fmt.Errorf("第 %d 位在基础设施规则里，插进去会吃掉 api 入站的流量。请发送 %d – %d", n, lo, hi)
		}
		return 0, fmt.Errorf("序号从 %d 开始", lo)
	}
	if n > hi {
		return 0, fmt.Errorf("只有 %d 条规则，最大可填 %d", len(rules), hi)
	}
	return n - 1, nil
}

func (m *Module) askMoveTo(c *bot.Context, idx int) error {
	rules, err := m.rules()
	if err != nil {
		return err
	}
	if idx < 0 || idx >= len(rules) {
		return fmt.Errorf("规则 %d 不存在", idx+1)
	}
	if floor := xraycfg.SafeFloor(rules); idx < floor {
		return c.Toast("🔒 基础设施规则的位置不能动")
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
		case r.IsCatchAll():
			mark = "⚠️"
		}
		sb.WriteString(fmt.Sprintf("%s %d. %s → <b>%s</b>\n",
			mark, r.Index+1, bot.Escape(truncateText(r.Summary(), 46)), bot.Escape(r.Target())))
	}
	if floor > 0 {
		sb.WriteString(fmt.Sprintf("\n🔒 前 %d 条顺序承重，不能挪到它们中间。\n", floor))
	}
	sb.WriteString(fmt.Sprintf("\n发送目标序号 <b>%d</b> – <b>%d</b>：", floor+1, len(rules)))
	return sb.String()
}

func (m *Module) moveToReply(c *bot.Context, payload, text string) error {
	from, err := strconv.Atoi(payload)
	if err != nil {
		return fmt.Errorf("规则序号丢失，请重新选择")
	}
	rules, err := m.rules()
	if err != nil {
		return err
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
	return m.move(c, from, to)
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
	field := "domain"
	if d.Kind == "ip" {
		field = "ip"
	}
	values := make([]any, len(d.Values))
	for i, v := range d.Values {
		values[i] = v
	}
	rule := xraycfg.Rule{Raw: map[string]any{
		"type": "field",
		field:  values,
	}}

	(xraycfg.Target{Tag: d.Target, Balancer: d.Balancer}).Apply(rule)
	current, err := m.rules()
	if err != nil {
		return err
	}
	// Clamp again at commit time: the button carries a position computed when
	// the preview was drawn, and the rule set may have moved since.
	pos = xraycfg.ClampPosition(current, pos)

	summary := fmt.Sprintf("新增规则 @%d (%s: %s → %s)",
		pos+1, field, strings.Join(d.Values, ", "), d.Target)
	err = m.txn.EditAt(c.Revision, "routing", summary, func(tpl map[string]any) error {
		rules, err := xraycfg.Rules(tpl)
		if err != nil {
			return err
		}
		xraycfg.SetRules(tpl, xraycfg.Insert(rules, xraycfg.ClampPosition(rules, pos), rule))
		return nil
	})
	if err != nil {
		return err
	}
	return m.staged(c, summary)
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
	lower := strings.ToLower(v)
	if kind == "ip" {
		switch {
		case strings.HasPrefix(lower, "geoip:"):
			return len(v) > len("geoip:")
		case strings.HasPrefix(lower, "ext:"):
			return strings.Count(v, ":") >= 2
		}
		if net.ParseIP(v) != nil {
			return true
		}
		_, _, err := net.ParseCIDR(v)
		return err == nil
	}
	prefix, rest, _ := strings.Cut(v, ":")
	switch strings.ToLower(prefix) {
	case "domain", "full":
		// An address belongs in an IP rule; a domain rule never sees one.
		return rest != "" && net.ParseIP(rest) == nil && domainValueRe.MatchString(rest)
	case "keyword", "regexp", "geosite":
		return rest != ""
	case "ext":
		return strings.Contains(rest, ":")
	}
	return false
}

func valueHint(kind string) string {
	if kind == "ip" {
		return "IP 规则只接受 IP、网段（如 10.0.0.0/8）、<code>geoip:</code> 或 <code>ext:</code> 分类"
	}
	return "域名规则接受域名或 <code>full:</code> <code>keyword:</code> <code>regexp:</code> <code>geosite:</code> <code>ext:</code> 开头的值；IP 请用 IP 规则"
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
func (m *Module) pickNewTarget(c *bot.Context, idx int) error {
	rules, err := m.rules()
	if err != nil {
		return err
	}
	if idx < 0 || idx >= len(rules) {
		return fmt.Errorf("规则 %d 不存在", idx+1)
	}
	tpl, err := m.txn.Inspect()
	if err != nil {
		return err
	}
	current := rules[idx].Target()

	var rows [][]telego.InlineKeyboardButton
	var row []telego.InlineKeyboardButton
	for _, tag := range xraycfg.TargetChoices(tpl) {
		label := tag.Label()
		if tag.Matches(rules[idx]) {
			label = "• " + tag.Label()
		}
		row = append(row, bot.Button(label, c.CallbackData("chgset", strconv.Itoa(idx), c.Stash(draft{Target: tag.Tag, Balancer: tag.Balancer}.encode()))))
		if len(row) == 2 {
			rows = append(rows, row)
			row = nil
		}
	}
	if len(row) > 0 {
		rows = append(rows, row)
	}
	rows = append(rows, bot.InlineRow(bot.Button("取消", c.CallbackData("view", strconv.Itoa(idx)))))

	return c.Replace(fmt.Sprintf("<b>规则 %d</b>\n%s\n\n当前出站 <b>%s</b>，改成哪个？",
		idx+1, bot.Escape(rules[idx].Summary()), bot.Escape(current)), bot.Keyboard(rows...))
}

func (m *Module) retarget(c *bot.Context, args []string) error {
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
	rules, err := m.rules()
	if err != nil {
		return err
	}
	if idx < 0 || idx >= len(rules) {
		return fmt.Errorf("规则 %d 不存在", idx+1)
	}
	isBalancer := selected.Balancer
	before := rules[idx].Target()
	if (xraycfg.Target{Tag: tag, Balancer: isBalancer}).Matches(rules[idx]) {
		return c.Toast("已经是这个出站了")
	}

	summary := fmt.Sprintf("规则 %d 出站 %s → %s", idx+1, before, tag)
	err = m.txn.EditAt(c.Revision, "routing", summary,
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
	return m.staged(c, summary)
}
