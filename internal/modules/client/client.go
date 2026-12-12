// Package client manages clients: lookup, subscription and share links, and the
// writes in manage.go. Client changes take effect on the panel immediately, so
// none of this touches the config staging area.
package client

import (
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/mymmrac/telego"
	qrcode "github.com/skip2/go-qrcode"

	"github.com/sleepingF0x/xui-remote/internal/bot"
	"github.com/sleepingF0x/xui-remote/internal/detect"
	"github.com/sleepingF0x/xui-remote/internal/panel"
	"github.com/sleepingF0x/xui-remote/internal/state"
)

// clientsPerPage keeps the button column readable; the panel pages server-side
// so a large install never loads more than one screen.
const clientsPerPage = 8

type Module struct {
	panel *panel.Client
	// store keeps what an undo of a deletion needs.
	store *state.Store
}

func New(p *panel.Client, s *state.Store) *Module { return &Module{panel: p, store: s} }

func (m *Module) Name() string  { return "client" }
func (m *Module) Title() string { return "👥 客户端" }

func (m *Module) Commands() []bot.Command {
	return []bot.Command{{
		Name:        "client",
		Description: "客户端列表与订阅链接",
		Handler: func(c *bot.Context, args string) error {
			if args == "" {
				return m.Menu(c)
			}
			return m.list(c, 0, args, false)
		},
	}}
}

func (m *Module) Menu(c *bot.Context) error {
	return m.list(c, 0, "", true)
}

func (m *Module) Prompt(c *bot.Context, key, text string) error {
	if key != "search" {
		return nil
	}
	query := strings.TrimSpace(text)
	if query == "-" {
		query = ""
	}
	return m.list(c, 0, query, false)
}

// list renders one page of clients. Their identifiers are the names people
// know them by, so the buttons carry them directly rather than an index.
func (m *Module) list(c *bot.Context, page int, filter string, replace bool) error {
	if page < 0 {
		page = 0
	}
	result, err := m.panel.SearchClients(filter, page+1, clientsPerPage)
	if err != nil {
		return fmt.Errorf("读取客户端失败: %w", err)
	}
	pages := max(1, (result.Filtered+clientsPerPage-1)/clientsPerPage)
	if page >= pages && pages > 0 {
		return m.list(c, pages-1, filter, replace)
	}

	var sb strings.Builder
	sb.WriteString(fmt.Sprintf("<b>👥 客户端</b> (%d)", result.Total))
	if filter != "" {
		sb.WriteString(fmt.Sprintf("  <i>搜索 “%s” — %d 个</i>", bot.Escape(filter), result.Filtered))
	}
	sb.WriteString("\n\n")
	if len(result.Items) == 0 {
		sb.WriteString("<i>没有匹配的客户端。</i>\n")
	}
	for _, it := range result.Items {
		sb.WriteString(fmt.Sprintf("%s <b>%s</b>\n      %s · %s\n",
			statusMark(it), bot.Escape(it.Email), slimTraffic(it), slimExpiry(it)))
	}
	if len(result.Items) > 0 {
		sb.WriteString("\n<i>点客户端查看订阅链接、续期、改额度。</i>\n")
	}
	if pages > 1 {
		sb.WriteString(fmt.Sprintf("\n第 %d / %d 页\n", page+1, pages))
	}

	token := c.Stash(filter)
	c.ReturnTo = bot.CallbackData("client", "page", strconv.Itoa(page), token)
	var rows [][]telego.InlineKeyboardButton
	var row []telego.InlineKeyboardButton
	for _, it := range result.Items {
		row = append(row, bot.Button(truncate(it.Email, 18), c.CallbackData("view", stashedRef(c, it.Email))))
		if len(row) == 2 {
			rows = append(rows, row)
			row = nil
		}
	}
	if len(row) > 0 {
		rows = append(rows, row)
	}
	if pages > 1 {
		var nav []telego.InlineKeyboardButton
		if page > 0 {
			nav = append(nav, bot.Button("← 上一页", c.CallbackData("page", strconv.Itoa(page-1), token)))
		}
		if page < pages-1 {
			nav = append(nav, bot.Button("下一页 →", c.CallbackData("page", strconv.Itoa(page+1), token)))
		}
		rows = append(rows, nav)
	}
	searchAction := "search"
	searchLabel := "🔍 搜索"
	if filter != "" {
		searchLabel = "🔍 清除搜索"
		searchAction = "clearsearch"
	}
	rows = append(rows, []telego.InlineKeyboardButton{
		bot.Button("+ 新增客户端", c.CallbackData("new")),
		bot.Button(searchLabel, c.CallbackData(searchAction)),
	}, []telego.InlineKeyboardButton{bot.Home()})

	if replace {
		return c.Replace(sb.String(), bot.Keyboard(rows...))
	}
	return c.Send(sb.String(), bot.Keyboard(rows...))
}

func slimTraffic(it panel.ClientSlim) string {
	var used int64
	if it.Traffic != nil {
		used = it.Traffic.Up + it.Traffic.Down
	}
	if it.TotalGB <= 0 {
		return humanBytes(used) + " / 不限"
	}
	return fmt.Sprintf("%s / %s", humanBytes(used), humanBytes(it.TotalGB))
}

func slimExpiry(it panel.ClientSlim) string {
	if it.ExpiryTime <= 0 {
		return expiryText(it.ExpiryTime)
	}
	return remaining(time.Until(time.UnixMilli(it.ExpiryTime)))
}

func remaining(left time.Duration) string {
	switch {
	case left <= 0:
		return "已过期"
	case left < time.Minute:
		return "不足 1 分钟"
	case left < time.Hour:
		return fmt.Sprintf("剩 %d 分钟", int(left.Minutes()))
	case left < 24*time.Hour:
		return fmt.Sprintf("约剩 %d 小时", int(left.Round(time.Hour).Hours()))
	default:
		return fmt.Sprintf("剩 %d 天", int(left.Hours()/24))
	}
}

func truncate(s string, max int) string {
	runes := []rune(s)
	if len(runes) <= max {
		return s
	}
	return string(runes[:max-1]) + "…"
}

// MatchText offers a client lookup for an email-shaped input, which is what
// x-ui uses as the client identifier.
func (m *Module) MatchText(input string) []bot.TextOffer {
	if detect.Classify(input).Kind != detect.KindEmail {
		return nil
	}
	return []bot.TextOffer{{
		Label:    "查看客户端",
		Callback: bot.CallbackData("client", "view", inlineRef(strings.TrimSpace(input))),
	}}
}

func (m *Module) Callback(c *bot.Context, action string, args []string) error {
	// Navigation carries a page or a filter, not a client, so it is dispatched
	// before the identifier is resolved.
	switch action {
	case "clearsearch":
		return m.list(c, 0, "", true)
	case "list":
		return m.list(c, 0, "", true)
	case "page":
		return m.list(c, atoiArg(args, 0), stashedArg(c, args, 1), true)
	case "search":
		c.Await("search")
		return c.Replace("<b>🔍 搜索客户端</b>\n\n发送客户端标识（email）的一部分：",
			bot.Keyboard(bot.InlineRow(bot.BackTo(c, "取消", "list"))))
	}

	if handled, err := m.manageCallback(c, action, args); handled {
		return err
	}

	email, ok := resolve(c, args)
	if !ok {
		return c.Expired()
	}
	switch action {
	case "view", "reopen":
		return m.view(c, email, action == "view")
	case "sub":
		return m.subscription(c, email)
	case "links":
		return m.shareLinks(c, email)
	case "qr":
		return m.qr(c, email)
	case "traffic":
		return m.traffic(c, email)
	}
	return nil
}

func atoiArg(args []string, i int) int {
	if i >= len(args) {
		return 0
	}
	n, err := strconv.Atoi(args[i])
	if err != nil {
		return 0
	}
	return n
}

// stashedArg reads an optional stashed value; a miss means the filter is gone,
// which is a harmless fallback to the unfiltered list.
func stashedArg(c *bot.Context, args []string, i int) string {
	if i >= len(args) {
		return ""
	}
	v, _ := c.Unstash(args[i])
	return v
}

// An identifier reaches a callback either stashed — it can outgrow Telegram's
// 64-byte limit — or inline, from the text dispatcher, which has no Context to
// stash with. The kind is marked so a stash miss is a stale button rather than
// the token itself being mistaken for the identifier.
const (
	refStashed = "s"
	refInline  = "r"
)

func stashedRef(c *bot.Context, email string) string { return refStashed + ":" + c.Stash(email) }

func inlineRef(email string) string { return refInline + ":" + email }

// parseRef splits a reference into its kind and value without resolving it, so
// the classification can be checked on its own.
func parseRef(args []string) (kind, value string, ok bool) {
	if len(args) < 2 {
		return "", "", false
	}
	kind = args[0]
	if kind != refStashed && kind != refInline {
		return "", "", false
	}
	// The value is rejoined: an address may itself contain a colon.
	return kind, strings.Join(args[1:], ":"), true
}

func resolve(c *bot.Context, args []string) (string, bool) {
	kind, value, ok := parseRef(args)
	if !ok {
		return "", false
	}
	if kind == refInline {
		return value, value != ""
	}
	return c.Unstash(value)
}

// A confirmed change stays visible even if the follow-up read fails. Only
// retry the read: replaying a renewal would add the same days twice.
func (m *Module) viewWithNote(c *bot.Context, email, note string) error {
	return m.afterWrite(c, email, note, nil)
}

func (m *Module) afterWrite(c *bot.Context, email, note string, warning func(*panel.ClientTraffic) string) error {
	c.RetireButton()
	t, err := m.panel.ClientTraffic(email)
	if err == nil {
		detail := note
		if warning != nil {
			detail += warning(t)
		}
		if err := m.render(c, email, t, detail, true); err == nil {
			return nil
		}
		// The panel write also succeeded when Telegram refused the edit.
		// Post the receipt separately without retrying the write.
		c.MessageID = 0
	}
	return c.Replace(note+"\n\n"+bot.Code(email)+" 的详情暂时无法刷新，请稍后点「刷新」。",
		bot.Keyboard(bot.InlineRow(
			bot.Button("🔄 刷新", c.CallbackData("view", stashedRef(c, email))),
			c.ReturnButton("← 返回列表", "client:list"))))
}

func (m *Module) view(c *bot.Context, email string, replace bool) error {
	if email == "" {
		return fmt.Errorf("没有指定客户端")
	}
	t, err := m.panel.ClientTraffic(email)
	if err != nil {
		return fmt.Errorf("读取客户端失败: %w", err)
	}
	return m.render(c, email, t, "", replace)
}

func (m *Module) render(c *bot.Context, email string, t *panel.ClientTraffic, note string, replace bool) error {
	var sb strings.Builder
	if note != "" {
		sb.WriteString(note + "\n\n")
	}
	sb.WriteString(fmt.Sprintf("<b>👤 %s</b>\n\n", bot.Escape(email)))
	sb.WriteString("状态：" + enabledText(t.Enable) + "\n")
	sb.WriteString("流量：" + trafficText(t) + "\n")
	sb.WriteString("到期：" + expiryText(t.ExpiryTime) + "\n")
	if t.LastOnline > 0 {
		sb.WriteString("最后在线：" + humanMillis(t.LastOnline) + "\n")
	}

	token := stashedRef(c, email)
	toggle := "⏸ 停用"
	if !t.Enable {
		toggle = "▶️ 启用"
	}
	kb := bot.Keyboard(
		bot.InlineRow(
			bot.Button("订阅链接", c.CallbackData("sub", token)),
			bot.Button("二维码", c.CallbackData("qr", token)),
		),
		bot.InlineRow(
			bot.Button("分享链接", c.CallbackData("links", token)),
			bot.Button("⏳ 有效期", c.CallbackData("exp", token)),
		),
		bot.InlineRow(
			bot.Button("流量额度", c.CallbackData("quota", token)),
			bot.Button("清零流量", c.CallbackData("reset", token)),
		),
		bot.InlineRow(
			bot.Button(toggle, c.StashedData("toggle", token)),
			bot.Button("删除客户端", c.CallbackData("del", token)),
		),
		bot.InlineRow(
			bot.Button("🔄 刷新", c.CallbackData("view", token)),
			c.ReturnButton("← 返回列表", "client:list"),
		),
	)
	if replace {
		return c.Replace(sb.String(), kb)
	}
	return c.Send(sb.String(), kb)
}

func (m *Module) subscription(c *bot.Context, email string) error {
	subURL, err := m.subURL(email)
	if err != nil {
		return err
	}
	// Its own message, so the link stays in the chat to copy or forward; its
	// button adds the QR code rather than navigating the link away.
	return c.Send(fmt.Sprintf("<b>🔗 %s 的订阅链接</b>\n%s\n\n<i>点链接即可复制，也可以直接转发这条消息。</i>", bot.Escape(email), bot.Code(subURL)),
		shareKeyboard(c, email, "sub"))
}

func (m *Module) shareLinks(c *bot.Context, email string) error {
	subID, err := m.subID(email)
	if err != nil {
		return err
	}
	links, err := m.panel.SubLinks(subID)
	if err != nil {
		return fmt.Errorf("读取链接失败: %w", err)
	}
	if len(links) == 0 {
		return c.Toast("这个客户端没有可用的分享链接")
	}
	var sb strings.Builder
	sb.WriteString(fmt.Sprintf("<b>分享链接 — %s</b>\n\n", bot.Escape(email)))
	for _, l := range links {
		sb.WriteString(bot.Code(l) + "\n\n")
	}
	return c.Send(sb.String(), shareKeyboard(c, email, "links"))
}

// The link and QR code can be forwarded. Leave them intact on return, even
// when their callbacks expire. The stashed reference also carries the filter.
func shareKeyboard(c *bot.Context, email, showing string) *telego.InlineKeyboardMarkup {
	var row []telego.InlineKeyboardButton
	if showing != "sub" {
		row = append(row, bot.Button("订阅链接", c.StashedData("sub", inlineRef(email))))
	}
	if showing != "qr" {
		row = append(row, bot.Button("二维码", c.StashedData("qr", inlineRef(email))))
	}
	return bot.Keyboard(row, bot.InlineRow(bot.Button("← 返回客户端", c.StashedData("reopen", inlineRef(email)))))
}

func (m *Module) qr(c *bot.Context, email string) error {
	subURL, err := m.subURL(email)
	if err != nil {
		return err
	}
	png, err := qrcode.Encode(subURL, qrcode.Medium, 512)
	if err != nil {
		return fmt.Errorf("生成二维码失败: %w", err)
	}
	return c.SendPhoto("sub.png", png, "📱 "+bot.Escape(email)+" 的订阅二维码",
		shareKeyboard(c, email, "qr"))
}

func (m *Module) traffic(c *bot.Context, email string) error {
	t, err := m.panel.ClientTraffic(email)
	if err != nil {
		return err
	}
	return c.Send(fmt.Sprintf("<b>%s</b>\n上行 %s · 下行 %s\n%s",
		bot.Escape(email), humanBytes(t.Up), humanBytes(t.Down), trafficText(t)),
		backToClient(c, email))
}

// subURL joins the panel's configured subscription base with the client's
// subId. The base comes from the panel so a reverse-proxied setup renders the
// same URL the panel's own pages do.
func (m *Module) subID(email string) (string, error) {
	page, err := m.panel.SearchClients(email, 1, 5)
	if err != nil {
		return "", fmt.Errorf("读取客户端失败: %w", err)
	}
	for _, it := range page.Items {
		if it.Email == email {
			if it.SubID == "" {
				return "", fmt.Errorf("客户端 %s 没有 subId", email)
			}
			return it.SubID, nil
		}
	}
	return "", fmt.Errorf("找不到客户端 %s", email)
}

func (m *Module) subURL(email string) (string, error) {
	subID, err := m.subID(email)
	if err != nil {
		return "", err
	}
	settings, err := m.panel.PanelSettings()
	if err != nil {
		return "", fmt.Errorf("读取面板订阅设置失败: %w", err)
	}
	if !settings.SubEnable {
		return "", fmt.Errorf("面板的订阅服务未启用")
	}
	if settings.SubURI == "" {
		return "", fmt.Errorf("面板没有配置订阅地址（subURI），生成出来的链接客户端访问不到")
	}
	return strings.TrimSuffix(settings.SubURI, "/") + "/" + subID, nil
}

// Detail actions carry the original list context through the client screen.
func backToClient(c *bot.Context, email string) *telego.InlineKeyboardMarkup {
	return bot.Keyboard(bot.InlineRow(bot.BackTo(c, "返回客户端", "view", stashedRef(c, email))))
}

func statusMark(it panel.ClientSlim) string {
	if !it.Enable {
		return "⏸"
	}
	return "✅"
}

func enabledText(enabled bool) string {
	if enabled {
		return "✅ 启用"
	}
	return "⛔️ 停用"
}

func trafficText(t *panel.ClientTraffic) string {
	used := t.Up + t.Down
	if t.Total <= 0 {
		return humanBytes(used) + " / 不限"
	}
	pct := float64(used) / float64(t.Total) * 100
	return fmt.Sprintf("%s / %s (%.0f%%)", humanBytes(used), humanBytes(t.Total), pct)
}

func expiryText(millis int64) string {
	if millis == 0 {
		return "不限期"
	}
	// The panel stores "expires N days after first use" as -N days in ms.
	if millis < 0 {
		return fmt.Sprintf("首次使用后 %d 天", -millis/(24*int64(time.Hour/time.Millisecond)))
	}
	t := time.UnixMilli(millis)
	return t.Format("2006-01-02 15:04 UTC-07:00") + "（" + remaining(time.Until(t)) + "）"
}

func humanMillis(millis int64) string {
	d := time.Since(time.UnixMilli(millis))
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

func humanBytes(b int64) string {
	const unit = 1024
	if b < unit {
		return fmt.Sprintf("%d B", b)
	}
	div, exp := int64(unit), 0
	for n := b / unit; n >= unit; n /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f %cB", float64(b)/float64(div), "KMGTPE"[exp])
}
