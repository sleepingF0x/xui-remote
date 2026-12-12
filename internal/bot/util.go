package bot

import (
	"html"
	"unicode/utf8"

	"github.com/mymmrac/telego"
)

// escape guards every value interpolated into an HTML-parse-mode message; a
// remark or error string containing "<" would otherwise break the whole send.
func escape(s string) string { return html.EscapeString(s) }

// Escape is the exported form for modules building their own message bodies.
func Escape(s string) string { return html.EscapeString(s) }

// Code wraps text in a tap-to-copy code span.
func Code(s string) string { return "<code>" + html.EscapeString(s) + "</code>" }

// Back builds the standard "go up one level" button. Every screen gets one so
// a tap always has an escape that is not the persistent keyboard — which jumps
// to a module's top instead of back to where the user came from.
func Back(c *Context, action string, args ...string) telego.InlineKeyboardButton {
	return Button("← 返回", c.CallbackData(action, args...))
}

// BackTo labels the destination when "返回" alone is ambiguous.
func BackTo(c *Context, label, action string, args ...string) telego.InlineKeyboardButton {
	if action == "list" && len(args) == 0 {
		return c.ReturnButton("← "+label, CallbackData(c.Module, action))
	}
	return Button("← "+label, c.CallbackData(action, args...))
}

// Home returns to the main menu; module top-level screens use it.
func Home() telego.InlineKeyboardButton {
	return Button("← 主菜单", "core:menu")
}

// ChoiceRows pairs short choices, leaving longer names a full line.
func ChoiceRows(choices []telego.InlineKeyboardButton) [][]telego.InlineKeyboardButton {
	var rows [][]telego.InlineKeyboardButton
	for len(choices) > 0 {
		n := 1
		if len(choices) > 1 && utf8.RuneCountInString(choices[0].Text) <= 6 && utf8.RuneCountInString(choices[1].Text) <= 6 {
			n = 2
		}
		rows = append(rows, choices[:n:n])
		choices = choices[n:]
	}
	return rows
}
