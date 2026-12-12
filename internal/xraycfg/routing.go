// Package xraycfg reads and edits sections of the Xray config template that the
// panel stores as one JSON document.
package xraycfg

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
)

// Rule is a routing rule in the order it appears; Index is its position, which
// decides everything because the router takes the first match.
type Rule struct {
	Index int
	Raw   map[string]any
}

// Rules returns routing.rules, or an empty slice when the template has no
// routing section yet.
func Rules(tpl map[string]any) ([]Rule, error) {
	routing, ok := tpl["routing"].(map[string]any)
	if !ok {
		return nil, nil
	}
	raw, ok := routing["rules"].([]any)
	if !ok {
		return nil, nil
	}
	out := make([]Rule, 0, len(raw))
	for i, r := range raw {
		m, ok := r.(map[string]any)
		if !ok {
			return nil, fmt.Errorf("routing.rules[%d] 不是对象", i)
		}
		out = append(out, Rule{Index: i, Raw: m})
	}
	return out, nil
}

// SetRules writes the slice back, creating the routing section if needed.
func SetRules(tpl map[string]any, rules []Rule) {
	routing, ok := tpl["routing"].(map[string]any)
	if !ok {
		routing = map[string]any{}
		tpl["routing"] = routing
	}
	raw := make([]any, len(rules))
	for i, r := range rules {
		raw[i] = r.Raw
	}
	routing["rules"] = raw
}

// Target is the outbound or balancer the rule sends matching traffic to.
func (r Rule) Target() string {
	if s, _ := r.Raw["outboundTag"].(string); s != "" {
		return s
	}
	if s, _ := r.Raw["balancerTag"].(string); s != "" {
		return s + " (balancer)"
	}
	return "(未设置)"
}

// Disabled reports a rule switched off in the panel's routing editor. The
// panel drops such a rule when it builds the core's config, so it routes
// nothing; "enabled" and "comment" never reach Xray at all.
func (r Rule) Disabled() bool {
	enabled, ok := r.Raw["enabled"].(bool)
	return ok && !enabled
}

// PanelOnlyKeys are rule fields the panel strips before handing the config to
// Xray. They are bookkeeping, not matchers.
var PanelOnlyKeys = map[string]bool{"enabled": true, "comment": true}

// Summary is a one-line description for the rule list.
func (r Rule) Summary() string {
	if r.Disabled() {
		return "（已停用）" + r.matchSummary()
	}
	return r.matchSummary()
}

func (r Rule) matchSummary() string {
	var parts []string
	if v := stringsOf(r.Raw["domain"]); len(v) > 0 {
		parts = append(parts, "domain: "+joinPreview(v, 2))
	}
	if v := stringsOf(r.Raw["ip"]); len(v) > 0 {
		parts = append(parts, "ip: "+joinPreview(v, 2))
	}
	if v := scalarString(r.Raw["port"]); v != "" {
		parts = append(parts, "port: "+v)
	}
	if v := scalarString(r.Raw["network"]); v != "" {
		parts = append(parts, "net: "+v)
	}
	if v := stringsOf(r.Raw["inboundTag"]); len(v) > 0 {
		parts = append(parts, "in: "+joinPreview(v, 2))
	}
	if v := stringsOf(r.Raw["protocol"]); len(v) > 0 {
		parts = append(parts, "proto: "+joinPreview(v, 2))
	}
	if v := stringsOf(r.Raw["user"]); len(v) > 0 {
		parts = append(parts, "user: "+joinPreview(v, 2))
	}
	if len(parts) == 0 {
		return "(无匹配条件)"
	}
	return strings.Join(parts, "  ")
}

// IsCatchAll reports whether the rule constrains nothing that narrows traffic,
// so every rule after it is unreachable for the traffic class it covers.
// inboundTag counts as narrowing: a rule scoped to one inbound never sees
// traffic arriving on another, so it shadows nothing for the rest of them.
func (r Rule) IsCatchAll() bool {
	if r.Disabled() {
		return false
	}
	for _, key := range []string{"domain", "ip", "port", "source", "sourcePort", "protocol", "user", "attrs", "inboundTag"} {
		if has(r.Raw[key]) {
			return false
		}
	}
	return true
}

// SetTarget points the rule at tag, clearing the other targeting field so a
// rule never carries both an outboundTag and a balancerTag.
func (r Rule) SetTarget(tag string, isBalancer bool) {
	if isBalancer {
		r.Raw["balancerTag"] = tag
		delete(r.Raw, "outboundTag")
		return
	}
	r.Raw["outboundTag"] = tag
	delete(r.Raw, "balancerTag")
}

// MatchValues returns the rule's domain or ip matchers, whichever it uses.
func (r Rule) MatchValues() (field string, values []string) {
	if v := stringsOf(r.Raw["domain"]); len(v) > 0 {
		return "domain", v
	}
	if v := stringsOf(r.Raw["ip"]); len(v) > 0 {
		return "ip", v
	}
	return "", nil
}

func (r Rule) Tag() string {
	s, _ := r.Raw["ruleTag"].(string)
	return s
}

// Insert places a rule at position idx, clamped into range.
func Insert(rules []Rule, idx int, rule Rule) []Rule {
	if idx < 0 {
		idx = 0
	}
	if idx > len(rules) {
		idx = len(rules)
	}
	out := make([]Rule, 0, len(rules)+1)
	out = append(out, rules[:idx]...)
	out = append(out, rule)
	out = append(out, rules[idx:]...)
	return reindex(out)
}

func Remove(rules []Rule, idx int) ([]Rule, error) {
	if idx < 0 || idx >= len(rules) {
		return nil, fmt.Errorf("规则序号 %d 不存在", idx+1)
	}
	out := append(append([]Rule{}, rules[:idx]...), rules[idx+1:]...)
	return reindex(out), nil
}

func Move(rules []Rule, from, to int) ([]Rule, error) {
	if from < 0 || from >= len(rules) {
		return nil, fmt.Errorf("规则序号 %d 不存在", from+1)
	}
	if to < 0 {
		to = 0
	}
	if to >= len(rules) {
		to = len(rules) - 1
	}
	rule := rules[from]
	out, err := Remove(rules, from)
	if err != nil {
		return nil, err
	}
	return Insert(out, to, rule), nil
}

// SafeFloor is the earliest index a new destination rule may take. A stock
// 3x-ui rule set opens with infrastructure rules that carry no domain matcher
// — the api inbound's route, the private-address block, protocol blocks — and
// their order is load-bearing: the api inbound's own traffic targets 127.0.0.1,
// so a rule placed above the api route can swallow it and take the panel's
// gRPC API (stats, online clients, route testing) down with it.
func SafeFloor(rules []Rule) int {
	floor := 0
	for i, r := range rules {
		// Protect the API even on a panel with a custom rule before it.
		if r.Raw["outboundTag"] == "api" || slices.Contains(stringsOf(r.Raw["inboundTag"]), "api") {
			floor = i + 1
			continue
		}
		// Otherwise only the infrastructure prefix is reserved. A user
		// IP rule above the first domain rule must still be movable.
		if i != floor {
			continue
		}
		if slices.Contains(stringsOf(r.Raw["ip"]), "geoip:private") ||
			(has(r.Raw["protocol"]) && !has(r.Raw["domain"]) && !has(r.Raw["ip"])) {
			floor++
		}
	}
	return floor
}

// SuggestPosition returns the index a new rule should take: just before the
// first catch-all, but never above SafeFloor. It is a heuristic — overlap
// between geosite categories is not evaluated.
func SuggestPosition(rules []Rule) int {
	floor := SafeFloor(rules)
	for i, r := range rules {
		if r.IsCatchAll() && i >= floor {
			return i
		}
	}
	return len(rules)
}

// ClampPosition keeps a chosen index out of the infrastructure prefix.
func ClampPosition(rules []Rule, idx int) int {
	if floor := SafeFloor(rules); idx < floor {
		return floor
	}
	if idx > len(rules) {
		return len(rules)
	}
	return idx
}

// BalancerTags lists routing.balancers, whose tags a rule may target instead
// of an outbound.
func BalancerTags(tpl map[string]any) []string {
	routing, ok := tpl["routing"].(map[string]any)
	if !ok {
		return nil
	}
	list, ok := routing["balancers"].([]any)
	if !ok {
		return nil
	}
	var tags []string
	for _, b := range list {
		if m, ok := b.(map[string]any); ok {
			if tag, _ := m["tag"].(string); tag != "" {
				tags = append(tags, tag)
			}
		}
	}
	return tags
}

func reindex(rules []Rule) []Rule {
	for i := range rules {
		rules[i].Index = i
	}
	return rules
}

func has(v any) bool {
	switch t := v.(type) {
	case nil:
		return false
	case []any:
		return len(t) > 0
	case string:
		return t != ""
	default:
		return true
	}
}

func stringsOf(v any) []string {
	items, ok := v.([]any)
	if !ok {
		return nil
	}
	out := make([]string, 0, len(items))
	for _, it := range items {
		if s, ok := it.(string); ok {
			out = append(out, s)
		}
	}
	return out
}

func scalarString(v any) string {
	switch t := v.(type) {
	case string:
		return t
	case float64:
		return fmt.Sprintf("%d", int64(t))
	default:
		return ""
	}
}

func joinPreview(items []string, max int) string {
	if len(items) <= max {
		return strings.Join(items, ", ")
	}
	return fmt.Sprintf("%s … +%d", strings.Join(items[:max], ", "), len(items)-max)
}

// ParseTemplate decodes the config template into the map form every edit
// helper here operates on.
func ParseTemplate(raw []byte) (map[string]any, error) {
	var tpl map[string]any
	if err := json.Unmarshal(raw, &tpl); err != nil {
		return nil, fmt.Errorf("配置模板不是合法 JSON 对象: %w", err)
	}
	return tpl, nil
}
