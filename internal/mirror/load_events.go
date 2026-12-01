// load_events.go holds buildEvents.

package mirror

import (
	"fmt"
	"strings"
	"time"
)

// buildEvents reads the webhook ingest declaration.
//
// It lives beside the other builders rather than inside load.go so the whole
// ingest feature reads in place.
func buildEvents(n *node) (*Events, error) {
	if err := checkAttrs(n, "path", "signature-header", "type-header", "reorder-window", "id-header"); err != nil {
		return nil, err
	}
	e := &Events{
		Path:            n.Attr("path"),
		SignatureHeader: n.Attr("signature-header"),
		TypeHeader:      n.Attr("type-header"),
		IDHeader:        n.Attr("id-header"),
	}
	if w := n.Attr("reorder-window"); w != "" {
		d, err := parseWindow(w)
		if err != nil {
			return nil, err
		}
		e.ReorderWindow = d
	}
	for _, child := range n.Children() {
		switch child.Name() {
		case "secret":
			s, err := compileContent(child)
			if err != nil {
				return nil, fmt.Errorf("<secret>: %w", err)
			}
			e.Secret = strings.TrimSpace(s)
		case "event":
			ev, err := buildEvent(child)
			if err != nil {
				return nil, err
			}
			e.List = append(e.List, ev)
		case "subscriptions":
			if err := checkAttrs(child, "path", "field", "always"); err != nil {
				return nil, err
			}
			if child.Attr("path") == "" || child.Attr("field") == "" {
				return nil, fmt.Errorf("<subscriptions> needs a path and a field")
			}
			sub := &EventSubscriptions{Path: child.Attr("path"), Field: child.Attr("field")}
			for _, t := range strings.Split(child.Attr("always"), ",") {
				if t = strings.TrimSpace(t); t != "" {
					sub.Always = append(sub.Always, t)
				}
			}
			e.Subscriptions = sub
		case "subscribed":
			s, err := buildSubscribed(child)
			if err != nil {
				return nil, err
			}
			e.Subscribed = s
		default:
			return nil, fmt.Errorf("<events>: unexpected child element <%s>", child.Name())
		}
	}
	return e, nil
}

// maxReorderWindow caps how long a delivery may be held.
const maxReorderWindow = 5 * time.Second

func parseWindow(v string) (time.Duration, error) {
	v, err := loadTimeValue("<events reorder-window>", v)
	if err != nil {
		return 0, err
	}
	if v == "0" || v == "0s" {
		// is a real choice: dispatch on arrival and leave ordering
		return 0, nil
	}
	d, err := parseDuration("<events reorder-window>", v)
	if err != nil {
		return 0, err
	}
	if d > maxReorderWindow {
		return 0, fmt.Errorf("<events reorder-window>: %s is longer than the %s cap -- a provider gives up on a delivery it cannot hand over in seconds", v, maxReorderWindow)
	}
	return d, nil
}

func buildEvent(n *node) (*Event, error) {
	if err := checkAttrs(n, "type", "resource", "clock", "unordered", "absorb-when-superseded", "action", "when"); err != nil {
		return nil, err
	}
	var actions []string
	for _, a := range strings.Split(n.Attr("action"), ",") {
		if a = strings.TrimSpace(a); a != "" {
			actions = append(actions, a)
		}
	}
	ev := &Event{
		Type:                 n.Attr("type"),
		Resource:             n.Attr("resource"),
		Clock:                n.Attr("clock"),
		Unordered:            n.Attr("unordered") == "true",
		AbsorbWhenSuperseded: n.Attr("absorb-when-superseded") == "true",
		Actions:              actions,
		When:                 strings.TrimSpace(n.Attr("when")),
	}
	for _, child := range n.Children() {
		switch child.Name() {
		case "subject":
			s, err := compileContent(child)
			if err != nil {
				return nil, fmt.Errorf("event %q subject: %w", ev.Type, err)
			}
			ev.Subject = strings.TrimSpace(s)
		case "apply":
			if err := checkAttrs(child); err != nil {
				return nil, err
			}
			sets, err := buildSets(child, ev.Type, "apply")
			if err != nil {
				return nil, err
			}
			ev.Sets = append(ev.Sets, sets...)
		case "key":
			if err := checkAttrs(child, "field", "expr", "each"); err != nil {
				return nil, err
			}
			k := Set{Field: child.Attr("field"), Expr: child.Attr("expr"), Each: child.Attr("each") == "true"}
			if k.Expr == "" {
				from, err := textOf(child)
				if err != nil {
					return nil, err
				}
				k.From = strings.TrimSpace(from)
			}
			ev.Keys = append(ev.Keys, k)
		case "document":
			if err := checkAttrs(child); err != nil {
				return nil, err
			}
			path, err := textOf(child)
			if err != nil {
				return nil, err
			}
			ev.Document = strings.TrimSpace(path)
		case "patch":
			if err := checkAttrs(child, "match", "from", "expr"); err != nil {
				return nil, err
			}
			p := &Patch{Match: child.Attr("match"), From: child.Attr("from"), Expr: child.Attr("expr")}
			sets, err := buildSets(child, ev.Type, "patch")
			if err != nil {
				return nil, err
			}
			p.Sets = sets
			ev.Patch = p
		case "invalidate":
			if err := checkAttrs(child, "reason", "all", "every", "field", "differs"); err != nil {
				return nil, err
			}
			ev.Invalidate = &Invalidate{
				Reason:  child.Attr("reason"),
				All:     child.Attr("all") == "true",
				Every:   child.Attr("every") == "true",
				Field:   child.Attr("field"),
				Differs: child.Attr("differs"),
			}
		default:
			return nil, fmt.Errorf("<event type=%q>: unexpected child element <%s>", ev.Type, child.Name())
		}
	}
	return ev, nil
}

// buildSets reads the <set> children of an <apply> or a <patch>. The caller
// checks the parent's own attributes.
func buildSets(n *node, eventType, parent string) ([]Set, error) {
	var out []Set
	for _, child := range n.Children() {
		if child.Name() != "set" {
			return nil, fmt.Errorf("event %q: <%s> holds <set> elements, not <%s>", eventType, parent, child.Name())
		}
		if err := checkAttrs(child, "field", "expr", "null"); err != nil {
			return nil, err
		}
		s := Set{
			Field:     child.Attr("field"),
			Expr:      child.Attr("expr"),
			AllowNull: child.Attr("null") == "allow",
		}
		if v := child.Attr("null"); v != "" && v != "allow" {
			return nil, fmt.Errorf("event %q set %q: null=%q -- the only value is \"allow\"", eventType, s.Field, v)
		}
		if s.Expr == "" {
			from, err := textOf(child)
			if err != nil {
				return nil, err
			}
			s.From = strings.TrimSpace(from)
		}
		out = append(out, s)
	}
	return out, nil
}
