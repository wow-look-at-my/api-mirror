// events_each.go holds eachKey.

package mirror

import (
	"encoding/json"
	"fmt"
	"github.com/wow-look-at-my/go-containers/set"
	"slices"
	"strings"
)

// eachKey returns the event's <key each="true">, if it has one.
func eachKey(ev *Event) (Set, bool) {
	i := slices.IndexFunc(ev.Keys, func(s Set) bool { return s.Each })
	if i < 0 {
		return Set{}, false
	}
	return ev.Keys[i], true
}

// eachKeys expands base by the event's each key: one key per value the
// expr renders. Without an each key it is base alone. A payload often names
// one thing under several spellings, and each spelling keys its own rows.
func eachKeys(res *Resource, ev *Event, payload any, base map[string]string) ([]map[string]string, error) {
	st, ok := eachKey(ev)
	if !ok {
		return []map[string]string{base}, nil
	}
	rendered, err := renderString(st.Expr, map[string]any{"payload": payload})
	if err != nil {
		return nil, fmt.Errorf("key %q: %w", st.Field, err)
	}
	var values []string
	if err := json.Unmarshal([]byte(strings.TrimSpace(rendered)), &values); err != nil {
		return nil, fmt.Errorf("key %q: each=\"true\" needs a JSON array of strings, got %q: %w", st.Field, rendered, err)
	}
	k := res.Keys[slices.IndexFunc(res.Keys, func(k Key) bool { return k.Name == st.Field })]
	out := make([]map[string]string, 0, len(values))
	seen := set.New[string]()
	for _, v := range values {
		v = foldKey(k, v)
		if seen.Contains(v) {
			continue
		}
		seen.Add(v)
		key := make(map[string]string, len(base)+1)
		for name, val := range base {
			key[name] = val
		}
		key[st.Field] = v
		out = append(out, key)
	}
	return out, nil
}

// validateEachKey checks the shape of an each key. Only a drop can fan out:
// a write under several keys would put one payload on rows it is not about.
func validateEachKey(ev *Event) error {
	n := 0
	for _, k := range ev.Keys {
		if !k.Each {
			continue
		}
		n++
		if k.Expr == "" {
			return fmt.Errorf("event %q key %q: each=\"true\" renders a list, so it needs expr=", ev.Type, k.Field)
		}
	}
	if n == 0 {
		return nil
	}
	if n > 1 {
		return fmt.Errorf("event %q: at most one <key each=\"true\">, because two would drop their cross product", ev.Type)
	}
	if ev.Invalidate == nil {
		return fmt.Errorf("event %q: <key each=\"true\"> works only with <invalidate>", ev.Type)
	}
	if ev.Invalidate.Field != "" {
		return fmt.Errorf("event %q: a conditional <invalidate> compares one row, so it takes no <key each=\"true\">", ev.Type)
	}
	return nil
}
