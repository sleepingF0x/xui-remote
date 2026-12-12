package outbound

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/mymmrac/telego"

	"github.com/sleepingF0x/xui-remote/internal/bot"
	"github.com/sleepingF0x/xui-remote/internal/panel"
)

// MatchText offers subscription import for anything that looks like a fetchable
// list URL. The panel refuses what it cannot parse, so guessing here is cheap.
func (m *Module) MatchText(input string) []bot.TextOffer {
	s := strings.TrimSpace(input)
	if !strings.HasPrefix(s, "http://") && !strings.HasPrefix(s, "https://") {
		return nil
	}
	return []bot.TextOffer{{
		Label:    "添加为出站订阅",
		Callback: bot.CallbackData("out", "subpreview", s),
	}}
}

func (m *Module) Prompt(c *bot.Context, key, text string) error {
	if key != "suburl" {
		return nil
	}
	rawURL := strings.TrimSpace(text)
	if !strings.HasPrefix(rawURL, "http://") && !strings.HasPrefix(rawURL, "https://") {
		c.Await("suburl")
		return fmt.Errorf("订阅链接要以 http:// 或 https:// 开头，请重新发送")
	}
	_ = c.Progress("正在拉取并解析订阅…")
	obs, err := m.panel.PreviewOutboundSub(rawURL)
	if err != nil || len(obs) == 0 {
		reason := "这个链接没解析出任何节点"
		if err != nil {
			reason = "解析失败：" + bot.Escape(err.Error())
		}
		return c.Replace("⚠️ "+reason, bot.Keyboard(
			bot.InlineRow(bot.Button("🔄 重试解析", c.StashedData("subpreview", rawURL)),
				bot.Button("换个链接", c.CallbackData("subnew"))),
			bot.InlineRow(bot.BackTo(c, "取消", "subs")),
		))
	}

	token := c.Stash(rawURL)
	body := fmt.Sprintf("<b>📥 添加出站订阅</b>\n\n%s\n\n解析到 <b>%d</b> 个节点。保存后面板会定期自动刷新。",
		bot.Code(truncate(rawURL, 80)), len(obs))
	return c.Replace(body, bot.Keyboard(
		bot.InlineRow(bot.Button(fmt.Sprintf("确认添加 (%d 个节点)", len(obs)), c.StashedData("subadd", token))),
		bot.InlineRow(bot.BackTo(c, "取消", "subs")),
	))
}

func (m *Module) askSubURL(c *bot.Context) error {
	c.Await("suburl")
	return c.Replace("<b>📥 添加出站订阅</b>\n\n发送订阅链接，建议 HTTPS，也支持 HTTP。",
		bot.Keyboard(bot.InlineRow(bot.BackTo(c, "取消", "subs"))))
}

func (m *Module) addSub(c *bot.Context, args []string) error {
	if len(args) == 0 {
		return c.Expired()
	}
	rawURL, ok := c.Unstash(args[0])
	if !ok {
		return c.Expired()
	}
	_ = c.Progress("正在添加并首次拉取…")
	sub, err := m.panel.CreateOutboundSub(defaultRemark(rawURL), rawURL, "")
	if err != nil {
		return fmt.Errorf("添加失败: %w", err)
	}
	c.RetireButton()
	if _, err := m.panel.RefreshOutboundSub(sub.Id); err != nil {
		return retryRefresh(c, sub.Id, "订阅已添加，但首次拉取失败", err)
	}
	return c.Replace(
		fmt.Sprintf("✅ 订阅 <b>%s</b> 已添加并拉取。\n\n%s", bot.Escape(sub.Remark), restartNotice()),
		bot.Keyboard(
			bot.InlineRow(bot.Button("重启 Xray 使其生效", "status:restart")),
			bot.InlineRow(bot.Button("← 订阅列表", c.CallbackData("subs"))),
		))
}

func (m *Module) listSubs(c *bot.Context, replace bool) error {
	subs, err := m.panel.ListOutboundSubs()
	if err != nil {
		return fmt.Errorf("读取订阅失败: %w", err)
	}

	var sb strings.Builder
	sb.WriteString("<b>📥 出站订阅</b>\n\n")
	if len(subs) == 0 {
		sb.WriteString("<i>还没有订阅。</i>\n")
	}
	var rows [][]telego.InlineKeyboardButton
	for i, s := range subs {
		n := strconv.Itoa(i + 1)
		sb.WriteString(n + ". " + subLine(s) + "\n")
		if s.LastError != "" {
			sb.WriteString("    ⚠️ " + bot.Escape(truncate(s.LastError, 80)) + "\n")
		}
		id := strconv.Itoa(s.Id)
		toggle := "停用"
		if !s.Enabled {
			toggle = "启用"
		}
		rows = append(rows, []telego.InlineKeyboardButton{
			bot.Button("刷新 "+n, c.CallbackData("subref", id)),
			bot.Button(toggle+" "+n, c.CallbackData("subtoggle", id)),
			bot.Button("删除 "+n, c.CallbackData("subdel", id)),
		})
	}
	if len(subs) > 0 {
		sb.WriteString("\n<i>订阅改动直接保存，重启 Xray 后生效。</i>")
	}
	rows = append(rows,
		bot.InlineRow(bot.Button("+ 添加订阅", c.CallbackData("subnew"))),
		bot.InlineRow(bot.Button("← 返回出站", c.CallbackData("menu"))),
	)
	return send(c, replace, sb.String(), bot.Keyboard(rows...))
}

func (m *Module) refreshSub(c *bot.Context, id int) error {
	_ = c.Progress("正在刷新订阅…")
	obs, err := m.panel.RefreshOutboundSub(id)
	if err != nil {
		return retryRefresh(c, id, "刷新失败", err)
	}
	return c.Replace(
		fmt.Sprintf("✅ 已刷新，拉到 <b>%d</b> 个节点。\n\n%s", len(obs), restartNotice()),
		bot.Keyboard(
			bot.InlineRow(bot.Button("重启 Xray 使其生效", "status:restart")),
			bot.InlineRow(bot.Button("← 订阅列表", c.CallbackData("subs"))),
		))
}

func retryRefresh(c *bot.Context, id int, note string, err error) error {
	return c.Replace("⚠️ "+note+"："+bot.Escape(err.Error()), bot.Keyboard(
		bot.InlineRow(bot.Button("🔄 重试刷新", c.CallbackData("subref", strconv.Itoa(id)))),
		bot.InlineRow(bot.Button("← 订阅列表", c.CallbackData("subs"))),
	))
}

func (m *Module) toggleSub(c *bot.Context, id int) error {
	subs, err := m.panel.ListOutboundSubs()
	if err != nil {
		return err
	}
	for _, s := range subs {
		if s.Id != id {
			continue
		}
		if err := m.panel.SetOutboundSubEnabled(s, !s.Enabled); err != nil {
			return fmt.Errorf("切换失败: %w", err)
		}
		if s.Enabled {
			_ = c.Toast("⏸ 已停用，重启 Xray 后生效")
		} else {
			_ = c.Toast("✅ 已启用，重启 Xray 后生效")
		}
		return m.listSubs(c, true)
	}
	return c.Expired()
}

func (m *Module) confirmDeleteSub(c *bot.Context, id int) error {
	name := "这个订阅"
	if subs, err := m.panel.ListOutboundSubs(); err == nil {
		for _, s := range subs {
			if s.Id == id {
				name = "订阅 <b>" + bot.Escape(s.Remark) + "</b>"
			}
		}
	}
	return c.Replace("确认删除"+name+"？它带来的节点会在下次重启 Xray 后消失，引用这些节点的规则会失效。",
		bot.Keyboard(
			bot.InlineRow(bot.Button("🗑 确认删除", c.CallbackData("subdelgo", strconv.Itoa(id)))),
			bot.InlineRow(bot.Button("取消", c.CallbackData("subs"))),
		))
}

func (m *Module) deleteSub(c *bot.Context, id int) error {
	if err := m.panel.DeleteOutboundSub(id); err != nil {
		return fmt.Errorf("删除失败: %w", err)
	}
	return c.Replace("✅ 订阅已删除。\n\n"+restartNotice(), bot.Keyboard(
		bot.InlineRow(bot.Button("重启 Xray 使其生效", "status:restart")),
		bot.InlineRow(bot.Button("← 订阅列表", c.CallbackData("subs"))),
	))
}

func subLine(s panel.OutboundSub) string {
	state := "✅"
	if !s.Enabled {
		state = "⏸"
	}
	if s.LastError != "" {
		state = "⚠️"
	}
	return fmt.Sprintf("%s <b>%s</b>  %d 节点 · 上次更新 %s",
		state, bot.Escape(s.Remark), s.OutboundCount, humanAge(s.LastUpdated))
}

// restartNotice states the one thing the subscription endpoints do not do: the
// panel only flags xray as needing a restart, it does not perform one.
func restartNotice() string {
	return "<i>订阅节点要等 Xray 重启后才会进入运行配置。</i>"
}

func defaultRemark(rawURL string) string {
	s := strings.TrimPrefix(strings.TrimPrefix(rawURL, "https://"), "http://")
	if i := strings.IndexAny(s, "/?"); i > 0 {
		s = s[:i]
	}
	if s == "" {
		return "订阅"
	}
	return truncate(s, 40)
}
