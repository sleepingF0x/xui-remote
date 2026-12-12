package bot

import (
	"context"
	"encoding/json"
	"fmt"
	"html"
	"log"
	"strings"
	"sync"
	"unicode/utf8"

	"github.com/mymmrac/telego"
	tu "github.com/mymmrac/telego/telegoutil"
)

// telegramMessageLimit is the hard cap on one message; longer output is split
// on line boundaries rather than truncated.
const telegramMessageLimit = 4096

type Context struct {
	ctx    context.Context
	bot    *telego.Bot
	b      *Bot
	ChatID int64
	// MessageID is the message carrying the inline keyboard, when this
	// Context came from a callback; zero for a plain message.
	MessageID      int
	Module         string
	Revision       string
	ReturnTo       string
	interaction    uint64
	obsoletePrompt bool
	// tap is what this interaction has shown, and the button press it
	// answers when it is one (an empty id otherwise).
	tap *tapState
}

// tapState tracks the one answer a button press gets. Telegram keeps a
// spinner on the button until it is answered, which doubles as the "working"
// indicator, and the answer can carry a short toast or a popup alert.
type tapState struct {
	mu       sync.Mutex
	id       string
	data     string
	ref      string
	keyboard *telego.InlineKeyboardMarkup
	answered bool
	// touched is set once this interaction has put anything on screen, so a
	// later error is shown in a message rather than a popup over a screen that
	// has already moved on.
	touched bool
	// progress is set while the screen shows a placeholder that only the
	// outcome may replace.
	progress bool
}

func (c *Context) Ctx() context.Context { return c.ctx }

// answer settles the button press once; later calls do nothing.
func (c *Context) answer(text string, alert bool) bool {
	return c.b.answerTap(c.ctx, c.tap, text, alert)
}

// toastLimit is Telegram's cap on a callback answer's text.
const toastLimit = 200

func clip(s string, max int) string {
	r := []rune(s)
	if len(r) <= max {
		return s
	}
	return string(r[:max-1]) + "…"
}

func (c *Context) markTouched() {
	if c.tap != nil {
		c.tap.mu.Lock()
		c.tap.touched = true
		c.tap.progress = false
		c.tap.mu.Unlock()
	}
}

func (c *Context) touched() (touched, progress bool) {
	if c.tap == nil {
		return false, false
	}
	c.tap.mu.Lock()
	defer c.tap.mu.Unlock()
	return c.tap.touched, c.tap.progress
}

// Toast answers the tapped button with a brief notice that leaves the screen as
// it is: for "nothing to do" outcomes that do not deserve a message. Outside a
// button press, where there is nothing to answer, it posts the notice instead.
func (c *Context) Toast(text string) error {
	if c.answer(text, false) {
		return nil
	}
	// A late answer needs its own message. The next Replace still belongs
	// to the original button, especially when it was a confirmation.
	notice := *c
	return notice.Send(html.EscapeString(text), c.moduleKeyboard())
}

// Progress drops the action that started the work. Any controls offered
// while it runs must leave the placeholder for the result to replace.
func (c *Context) Progress(text string, keyboard ...*telego.InlineKeyboardMarkup) error {
	c.answer("", false)
	err := c.Replace("⏳ "+text, keyboard...)
	if err == nil && c.tap != nil {
		c.tap.mu.Lock()
		c.tap.progress = true
		c.tap.mu.Unlock()
	}
	return err
}

// RemoveTappedButton preserves the original callbacks, including their
// configuration versions. Never reissue old actions against a fresh view.
func (c *Context) RemoveTappedButton(fallback *telego.InlineKeyboardMarkup) {
	var rows [][]telego.InlineKeyboardButton
	if c.tap != nil && c.tap.keyboard != nil {
		for _, row := range c.tap.keyboard.InlineKeyboard {
			var kept []telego.InlineKeyboardButton
			for _, b := range row {
				if b.CallbackData != c.tap.data {
					kept = append(kept, b)
				}
			}
			if len(kept) > 0 {
				rows = append(rows, kept)
			}
		}
	}
	if len(rows) != 0 {
		fallback = Keyboard(rows...)
	}
	c.DropButtons(fallback)
}

// Delete removes the message the tapped button belongs to, falling back to a
// short note when Telegram no longer allows deleting it.
func (c *Context) Delete(fallback string) error {
	if c.MessageID != 0 {
		err := c.bot.DeleteMessage(c.ctx, &telego.DeleteMessageParams{ChatID: tu.ID(c.ChatID), MessageID: c.MessageID})
		if err == nil {
			return nil
		}
	}
	return c.Replace(fallback, Keyboard(InlineRow(Home())))
}

// DropButtons edits only the keyboard of the tapped message, keeping its text.
func (c *Context) DropButtons(keyboard *telego.InlineKeyboardMarkup) {
	if c.MessageID == 0 {
		return
	}
	if keyboard == nil {
		keyboard = Keyboard()
	}
	_, err := c.bot.EditMessageReplyMarkup(c.ctx, &telego.EditMessageReplyMarkupParams{
		ChatID: tu.ID(c.ChatID), MessageID: c.MessageID, ReplyMarkup: keyboard,
	})
	if err != nil && !isUnmodified(err) && !isUneditable(err) {
		log.Printf("更新按钮失败: %v", err)
	}
}

// Send posts a new message, splitting anything over Telegram's size limit.
func (c *Context) Send(text string, keyboard ...*telego.InlineKeyboardMarkup) error {
	if c.obsoletePrompt {
		return nil
	}
	chunks := splitMessage(text)
	for i, chunk := range chunks {
		params := tu.Message(tu.ID(c.ChatID), chunk).WithParseMode(telego.ModeHTML)
		// Only the final chunk carries the keyboard, so the buttons sit at the
		// bottom of the output rather than in the middle of it.
		if i == len(chunks)-1 && len(keyboard) > 0 && keyboard[0] != nil {
			params = params.WithReplyMarkup(keyboard[0])
		}
		msg, err := c.bot.SendMessage(c.ctx, params)
		if err != nil {
			return err
		}
		// A later Replace in the same interaction edits what was just posted,
		// so "working…" turns into the result instead of a second message.
		if msg != nil {
			c.MessageID = msg.MessageID
		}
	}
	c.markTouched()
	return nil
}

// Replace edits the message the tapped button belongs to, falling back to a new
// message when there is nothing to edit or the text outgrew one message.
func (c *Context) Replace(text string, keyboard ...*telego.InlineKeyboardMarkup) error {
	if c.obsoletePrompt {
		return nil
	}
	if c.MessageID == 0 {
		return c.Send(text, keyboard...)
	}
	if len(text) > telegramMessageLimit {
		// Too long to edit in. A placeholder has nothing worth keeping, so it
		// goes rather than sit above the result saying "working…" forever.
		if _, progress := c.touched(); progress {
			_ = c.bot.DeleteMessage(c.ctx, &telego.DeleteMessageParams{ChatID: tu.ID(c.ChatID), MessageID: c.MessageID})
		}
		return c.Send(text, keyboard...)
	}
	params := &telego.EditMessageTextParams{
		ChatID:      tu.ID(c.ChatID),
		MessageID:   c.MessageID,
		Text:        text,
		ParseMode:   telego.ModeHTML,
		ReplyMarkup: Keyboard(),
	}
	if len(keyboard) > 0 {
		params.ReplyMarkup = keyboard[0]
	}
	_, err := c.bot.EditMessageText(c.ctx, params)
	switch {
	case err == nil:
		c.markTouched()
		return nil
	case isUnmodified(err):
		c.markTouched()
		return nil
	case isUneditable(err):
		// A photo or an aged-out message cannot take edited text; the screen
		// still has to appear, so post it instead of surfacing a 400.
		return c.Send(text, keyboard...)
	}
	return err
}

// isUnmodified reports Telegram rejecting an edit that would change nothing.
func isUnmodified(err error) bool {
	return strings.Contains(err.Error(), "message is not modified")
}

// isUneditable reports an edit Telegram will never accept for this message,
// as opposed to a transient failure worth surfacing.
func isUneditable(err error) bool {
	msg := err.Error()
	for _, s := range []string{
		"there is no text in the message to edit",
		"message can't be edited",
		"MESSAGE_ID_INVALID",
		"message to edit not found",
	} {
		if strings.Contains(msg, s) {
			return true
		}
	}
	return false
}

// Errorf reports a failure. For a button press that has not changed the screen
// yet, a popup is the least disruptive: the screen stays, so the same button
// can simply be tried again. Otherwise the error replaces a progress
// placeholder or arrives as its own message, always with a way back.
func (c *Context) Errorf(format string, args ...any) error {
	msg := fmt.Sprintf(format, args...)
	touched, progress := c.touched()
	if !touched && utf8.RuneCountInString(msg) <= toastLimit-4 && c.answer("⚠️ "+msg, true) {
		return nil
	}
	body := "⚠️ " + html.EscapeString(msg)
	if progress {
		return c.Replace(body, c.moduleKeyboard())
	}
	return c.Send(body, c.moduleKeyboard())
}

// moduleKeyboard leads back to the module's own screen, or to the main menu.
func (c *Context) moduleKeyboard() *telego.InlineKeyboardMarkup {
	if m, ok := c.b.byName[c.Module]; ok {
		return Keyboard(InlineRow(Button("↩️ 返回"+bareTitle(m.Title()), CallbackData("core", "open", c.Module)), Home()))
	}
	return Keyboard(InlineRow(Home()))
}

// bareTitle drops a title's leading emoji, for use inside a sentence or label.
func bareTitle(title string) string {
	if _, rest, ok := strings.Cut(title, " "); ok {
		return rest
	}
	return title
}

// Await routes the chat's next plain message back to this module under key.
func (c *Context) Await(key string) {
	c.obsoletePrompt = !c.b.setPrompt(c.ChatID, c.interaction, pendingPrompt{Module: c.Module, Key: key, Revision: c.Revision, ReturnTo: c.ReturnTo})
}

// AwaitWith is Await plus a payload handed back with the reply, so a multi-step
// wizard keeps its partial state without a second store.
func (c *Context) AwaitWith(key, payload string) {
	c.obsoletePrompt = !c.b.setPrompt(c.ChatID, c.interaction, pendingPrompt{Module: c.Module, Key: key, Payload: payload, Revision: c.Revision, ReturnTo: c.ReturnTo})
}

// CallbackData builds a namespaced callback for this module.
func (c *Context) CallbackData(action string, args ...string) string {
	if c.Revision != "" || c.ReturnTo != "" {
		return c.StashedData(action, args...)
	}
	return CallbackData(c.Module, action, args...)
}

// StashedData gives a button its own reference even without a revision or
// return path. A successful write can retire it before refreshing the screen.
func (c *Context) StashedData(action string, args ...string) string {
	raw, _ := json.Marshal(callbackRef{Action: action, Args: args, Revision: c.Revision, ReturnTo: c.ReturnTo, ChatID: c.ChatID})
	return CallbackData(c.Module, "ref", c.Stash(string(raw)))
}

// RetireButton prevents a queued second tap from repeating a completed write.
func (c *Context) RetireButton() {
	if c.tap != nil && c.tap.ref != "" {
		c.b.stash.retire(c.tap.ref)
	}
}

func CallbackData(module, action string, args ...string) string {
	parts := append([]string{module, action}, args...)
	return strings.Join(parts, ":")
}

func Button(label, data string) telego.InlineKeyboardButton {
	return tu.InlineKeyboardButton(label).WithCallbackData(data)
}

func Keyboard(rows ...[]telego.InlineKeyboardButton) *telego.InlineKeyboardMarkup {
	return tu.InlineKeyboard(rows...)
}

// splitMessage keeps HTML tags balanced in every chunk. Escaped entities and
// UTF-8 runes are indivisible. The byte budget is conservative even for UTF-16
// Telegram clients, leaving room to close and reopen the few formatting tags.
func splitMessage(text string) []string {
	if len(text) <= telegramMessageLimit {
		return []string{text}
	}
	var chunks, stack []string
	var buf strings.Builder
	closeTags := func() string {
		var out strings.Builder
		for i := len(stack) - 1; i >= 0; i-- {
			out.WriteString("</" + stack[i] + ">")
		}
		return out.String()
	}
	flush := func() {
		chunks = append(chunks, buf.String()+closeTags())
		buf.Reset()
		for _, tag := range stack {
			buf.WriteString("<" + tag + ">")
		}
	}
	for len(text) > 0 {
		_, n := utf8.DecodeRuneInString(text)
		if text[0] == '<' {
			if end := strings.IndexByte(text, '>'); end >= 0 {
				n = end + 1
			}
		} else if text[0] == '&' {
			if end := strings.IndexByte(text, ';'); end >= 0 && end < 12 {
				n = end + 1
			}
		}
		token := text[:n]
		text = text[n:]
		if buf.Len()+len(token)+len(closeTags()) > telegramMessageLimit-64 {
			flush()
		}
		buf.WriteString(token)
		if strings.HasPrefix(token, "</") {
			if len(stack) > 0 {
				stack = stack[:len(stack)-1]
			}
		} else if strings.HasPrefix(token, "<") {
			stack = append(stack, strings.TrimSuffix(strings.TrimPrefix(token, "<"), ">"))
		}
	}
	if buf.Len() > 0 {
		chunks = append(chunks, buf.String())
	}
	return chunks
}

// SendPhoto posts an in-memory image, used for QR codes.
func (c *Context) SendPhoto(name string, data []byte, caption string, keyboard ...*telego.InlineKeyboardMarkup) error {
	params := tu.Photo(tu.ID(c.ChatID), tu.FileFromBytes(data, name))
	if caption != "" {
		params = params.WithCaption(caption).WithParseMode(telego.ModeHTML)
	}
	if len(keyboard) > 0 && keyboard[0] != nil {
		params = params.WithReplyMarkup(keyboard[0])
	}
	msg, err := c.bot.SendPhoto(c.ctx, params)
	if err != nil {
		return err
	}
	if msg != nil {
		c.MessageID = msg.MessageID
	}
	c.markTouched()
	return nil
}

// A reference binds an object index to its entire configuration version.
// Navigation and prompt state travel with it, never in a shared chat cursor.
type callbackRef struct {
	Action             string
	Args               []string
	Revision, ReturnTo string
	ChatID             int64
}

// Expired answers a button whose context is gone: the config changed under it,
// or the bot restarted and forgot what the button referred to.
func (c *Context) Expired() error {
	return c.Replace("这个按钮已失效：配置刚刚变过，或机器人重启过。点「刷新」重新打开。", Keyboard(InlineRow(
		Button("🔄 刷新", CallbackData("core", "open", c.Module)), Home())))
}
func (c *Context) ReturnButton(label, fallback string) telego.InlineKeyboardButton {
	dest := c.ReturnTo
	if dest == "" {
		dest = fallback
	}
	return Button(label, dest)
}
