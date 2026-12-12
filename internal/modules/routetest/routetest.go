// Package routetest asks the running core which outbound a destination would
// take. It reflects the live config only — an unapplied draft cannot be tested.
package routetest

import (
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/url"
	"strconv"
	"strings"

	"github.com/mymmrac/telego"

	"github.com/sleepingF0x/xui-remote/internal/bot"
	"github.com/sleepingF0x/xui-remote/internal/detect"
	"github.com/sleepingF0x/xui-remote/internal/panel"
	"github.com/sleepingF0x/xui-remote/internal/txn"
	"github.com/sleepingF0x/xui-remote/internal/xraycfg"
)

const (
	defaultPort    = 443
	defaultNetwork = "tcp"
	maxUserButtons = 12
)

type Module struct {
	panel *panel.Client
	txn   *txn.Manager
}

func New(p *panel.Client, t *txn.Manager) *Module { return &Module{panel: p, txn: t} }

func (m *Module) Name() string  { return "rtest" }
func (m *Module) Title() string { return "🧪 路由测试" }

// probe is the full set of parameters one test runs with. It is stashed as a
// whole because Telegram's callback data cannot carry a domain plus four
// fields, and because the user constraint has to survive every re-test.
type probe struct {
	Target  string `json:"t"`
	Port    int    `json:"p"`
	Network string `json:"n"`
	Email   string `json:"e"`
}

func (p probe) encode() string {
	raw, _ := json.Marshal(p)
	return string(raw)
}

func decodeProbe(s string) (probe, error) {
	var p probe
	err := json.Unmarshal([]byte(s), &p)
	return p, err
}

func (m *Module) Commands() []bot.Command {
	return []bot.Command{{
		Name:        "test",
		Description: "测试域名或 IP 命中哪个出站",
		Handler: func(c *bot.Context, args string) error {
			if args == "" {
				return m.Menu(c)
			}
			return m.run(c, probe{Target: args, Port: defaultPort, Network: defaultNetwork}, false)
		},
	}}
}

func (m *Module) Menu(c *bot.Context) error {
	c.Await("target")
	return c.Replace("<b>🧪 路由测试</b>\n\n发送要测试的<b>域名</b>或 <b>IP</b>，例如 <code>google.com</code>。\n\n<i>测的是线上正在运行的配置。</i>",
		bot.Keyboard(bot.InlineRow(bot.Home())))
}

func (m *Module) Prompt(c *bot.Context, key, text string) error {
	if key != "target" {
		return nil
	}
	err := m.run(c, probe{Target: text, Port: defaultPort, Network: defaultNetwork}, false)
	var bad badTarget
	if errors.As(err, &bad) {
		// A typo should not cost the user a trip back through the menu.
		c.Await("target")
		return fmt.Errorf("%s，请重新发送", bad.msg)
	}
	return err
}

// badTarget is input that is not a testable destination, as opposed to a
// failure talking to the panel.
type badTarget struct{ msg string }

func (e badTarget) Error() string { return e.msg }

// MatchText offers a route lookup for anything that names a destination.
func (m *Module) MatchText(input string) []bot.TextOffer {
	r := detect.Classify(input)
	if !r.IsHostLike() {
		return nil
	}
	return []bot.TextOffer{{
		Label:    "🧪 测试走哪个出站",
		Callback: bot.CallbackData("rtest", "ask", r.Original),
	}}
}

func (m *Module) Callback(c *bot.Context, action string, args []string) error {
	switch action {
	case "menu":
		// Reached from an apply report whose buttons must stay, so the
		// question goes in a message of its own.
		c.MessageID = 0
		return m.Menu(c)
	case "again":
		return m.Menu(c)
	case "ask":
		if len(args) == 0 {
			return nil
		}
		return m.run(c, probe{Target: strings.Join(args, ":"), Port: defaultPort, Network: defaultNetwork}, true)
	}

	if len(args) == 0 {
		return nil
	}
	raw, ok := c.Unstash(args[0])
	if !ok {
		return c.Expired()
	}
	p, err := decodeProbe(raw)
	if err != nil {
		return c.Expired()
	}

	switch action {
	case "run":
		return m.run(c, p, true)
	case "askuser":
		return m.pickUser(c, p)
	case "user":
		if len(args) > 1 {
			if email, ok := c.Unstash(args[1]); ok {
				p.Email = email
			}
		} else {
			p.Email = ""
		}
		return m.run(c, p, true)
	}
	return nil
}

// pickUser lists clients as buttons: seven of this panel's rules are scoped to
// a user, and typing an address to test them would be the common case.
func (m *Module) pickUser(c *bot.Context, p probe) error {
	page, err := m.panel.SearchClients("", 1, maxUserButtons)
	if err != nil {
		return fmt.Errorf("读取客户端失败: %w", err)
	}
	var choices []telego.InlineKeyboardButton
	for _, it := range page.Items {
		label := it.Email
		if it.Email == p.Email {
			label = "• " + label
		}
		choices = append(choices, bot.Button(label, c.CallbackData("user", c.Stash(p.encode()), c.Stash(it.Email))))
	}
	rows := bot.ChoiceRows(choices)
	rows = append(rows,
		bot.InlineRow(bot.Button("不指定用户", c.CallbackData("user", c.Stash(p.encode())))),
		bot.InlineRow(bot.Back(c, "run", c.Stash(p.encode()))),
	)
	text := "以哪个客户端的身份测试？\n\n<i>限定了用户的规则，只有指定用户时才可能命中。</i>"
	if page.Filtered > len(page.Items) {
		text += fmt.Sprintf("\n<i>只列出前 %d 个客户端。</i>", len(page.Items))
	}
	return c.Replace(text, bot.Keyboard(rows...))
}

// A lookup must preserve the specific destination. Rule creation may expand
// www.example.com to the parent domain, but a probe must never do so.
func probeRequest(p probe) (probe, panel.RouteTestRequest, error) {
	target := strings.TrimSpace(p.Target)
	var req panel.RouteTestRequest
	var explicitPort string
	if strings.Contains(target, "://") {
		u, err := url.Parse(target)
		if err != nil || u.Hostname() == "" {
			return p, req, badTarget{"网址格式有误"}
		}
		target, explicitPort = u.Hostname(), u.Port()
	} else if host, port, err := net.SplitHostPort(target); err == nil {
		target, explicitPort = host, port
	}
	if explicitPort != "" {
		n, err := strconv.Atoi(explicitPort)
		if err != nil || n < 1 || n > 65535 {
			return p, req, badTarget{"端口应为 1 到 65535"}
		}
		p.Port = n
	}
	r := detect.Classify(target)
	if r.Kind == detect.KindCIDR {
		return p, req, badTarget{"路由测试需要具体 IP，不能用网段"}
	}
	if p.Port == 0 {
		p.Port = defaultPort
	}
	if p.Network == "" {
		p.Network = defaultNetwork
	}
	req = panel.RouteTestRequest{Port: p.Port, Network: p.Network, Email: p.Email}
	if r.Kind == detect.KindIP {
		p.Target = r.Value
		req.IP = p.Target
	} else {
		p.Target = strings.ToLower(strings.TrimSuffix(target, "."))
		if p.Target == "" || strings.ContainsAny(p.Target, " \t\n/@:?#") {
			return p, req, badTarget{"请发送有效的域名或 IP"}
		}
		req.Domain = p.Target
	}
	return p, req, nil
}

func (m *Module) run(c *bot.Context, p probe, replace bool) error {
	p, req, err := probeRequest(p)
	if err != nil {
		return err
	}
	res, err := m.panel.RouteTest(req)
	if err != nil {
		return fmt.Errorf("测试失败: %w", err)
	}

	tpl := m.liveTemplate()
	var sb strings.Builder
	sb.WriteString("<b>🧪 " + bot.Escape(p.Target) + "</b>\n")
	sb.WriteString("<i>" + bot.Escape(describe(p)) + "</i>\n\n")
	if !res.Matched {
		sb.WriteString("→ 没有命中任何规则，走默认出站")
		if def := defaultOutbound(tpl); def != "" {
			sb.WriteString(" <b>" + bot.Escape(def) + "</b>")
		}
	} else {
		sb.WriteString("→ 走 <b>" + bot.Escape(res.OutboundTag) + "</b>")
		if len(res.GroupTags) > 0 {
			sb.WriteString("\n经过负载均衡：" + bot.Escape(strings.Join(res.GroupTags, " → ")))
		}
	}
	if n := userScopedRules(tpl); p.Email == "" && n > 0 {
		sb.WriteString(fmt.Sprintf("\n\n<i>%d 条规则限定用户，需「指定用户」测试。</i>", n))
	}
	// The probe hits the running core, so a staged edit is invisible here while
	// the rule list already shows it — without saying so the two look broken.
	if n := m.txn.PendingCount(); n > 0 {
		sb.WriteString(fmt.Sprintf(
			"\n\n✏️ 测试<b>线上</b>配置，未含 %d 项暂存改动。", n))
	}

	token := c.Stash(p.encode())
	userLabel := "👤 指定用户"
	if p.Email != "" {
		userLabel = "👤 换用户"
	}
	kb := bot.Keyboard(
		bot.InlineRow(
			bot.Button(userLabel, c.CallbackData("askuser", token)),
			bot.Button("🔄 再测一次", c.CallbackData("run", token)),
		),
		bot.InlineRow(
			bot.Button("换个地址", c.CallbackData("again")),
			bot.Home(),
		),
	)
	if m.txn.PendingCount() > 0 {
		kb.InlineKeyboard = append(kb.InlineKeyboard,
			bot.InlineRow(bot.Button("查看改动", "config:diff")))
	}
	if replace {
		return c.Replace(sb.String(), kb)
	}
	return c.Send(sb.String(), kb)
}

// describe spells out the parameters the result was produced under, so a
// surprising answer can be traced to the inputs rather than to the rules.
func describe(p probe) string {
	user := "不指定用户"
	if p.Email != "" {
		user = "用户 " + p.Email
	}
	return fmt.Sprintf("%s · 端口 %d · %s", strings.ToUpper(p.Network), p.Port, user)
}

// liveTemplate is the running config, or nil when it cannot be read; it only
// adds context to a result, so a failure just leaves that context out.
func (m *Module) liveTemplate() map[string]any {
	setting, err := m.panel.GetXraySetting()
	if err != nil {
		return nil
	}
	tpl, err := xraycfg.ParseTemplate(setting.Template)
	if err != nil {
		return nil
	}
	return tpl
}

// defaultOutbound names the outbound unmatched traffic takes: the first one.
func defaultOutbound(tpl map[string]any) string {
	if obs := xraycfg.Outbounds(tpl); len(obs) > 0 {
		return obs[0].Tag
	}
	return ""
}

// userScopedRules counts rules that can only match when a probe names a user;
// without one they are silently unreachable and the result misleads.
func userScopedRules(tpl map[string]any) int {
	if tpl == nil {
		return 0
	}
	rules, err := xraycfg.Rules(tpl)
	if err != nil {
		return 0
	}
	n := 0
	for _, r := range rules {
		if narrows(r.Raw["user"]) {
			n++
		}
	}
	return n
}

func clip(s string, max int) string {
	r := []rune(s)
	if len(r) <= max {
		return s
	}
	return string(r[:max-1]) + "…"
}

func narrows(v any) bool {
	switch t := v.(type) {
	case nil:
		return false
	case string:
		return t != ""
	case []any:
		return len(t) > 0
	default:
		return true
	}
}
