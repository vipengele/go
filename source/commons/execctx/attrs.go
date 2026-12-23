package execctx

import (
	"cmp"
	"context"
	"log/slog"
	"maps"
	"slices"
	"strings"
)

// groupKey is the name of the group Attrs writes a node's ID, chain and entry point in.
const groupKey = "execution_context"

// correlationIDKey is the name of the attribute Attrs writes the Correlation ID in.
const correlationIDKey = "correlation_id"

// Attrs returns the attributes a log record written under ctx carries, and nil when ctx holds no
// node.
//
// The first is the group "execution_context" holding "id", the ID of the node ctx holds; "chain",
// the IDs from the root to that node, a Remote parent's among them, joined by "," into one string,
// which slog's JSON and text handlers each write as one value with no escaping, since no ID
// holds a comma, a space, a quote or '='; and "entry_point", the
// function, file and line that started the node, left out for a node with none.
// "correlation_id", the node's Correlation ID, follows as an attribute of its own, left out when it
// has none. Each property set on the node or an ancestor comes last, named by its key's name and
// holding the nearest node's value, in order of name and then of type, so the same chain yields the same order on every call.
func Attrs(ctx context.Context) []slog.Attr {
	n := nodeFrom(ctx)
	if n == nil {
		return nil
	}

	var ids []string
	props := make(map[propKey]any)
	for cur := n; cur != nil; cur = cur.parent {
		ids = append(ids, cur.id)
		cur.mergeInto(props)
	}
	slices.Reverse(ids)

	group := []slog.Attr{
		slog.String("id", n.id),
		slog.String("chain", strings.Join(ids, ",")),
	}
	if e := n.entry.format(); e != "" {
		group = append(group, slog.String("entry_point", e))
	}

	keys := slices.SortedFunc(maps.Keys(props), func(a, b propKey) int {
		return cmp.Or(cmp.Compare(a.name, b.name), cmp.Compare(a.typ.String(), b.typ.String()))
	})
	attrs := make([]slog.Attr, 0, 2+len(keys))
	attrs = append(attrs, slog.Attr{Key: groupKey, Value: slog.GroupValue(group...)})
	if n.correlationID != "" {
		attrs = append(attrs, slog.String(correlationIDKey, n.correlationID))
	}
	for _, k := range keys {
		attrs = append(attrs, slog.Any(k.name, props[k]))
	}
	return attrs
}

// mergeInto copies into dst each property held on n itself whose key dst does not hold, under n's
// lock alone. Called from the node upward, the nearest node's value wins.
func (n *node) mergeInto(dst map[propKey]any) {
	n.mu.RLock()
	defer n.mu.RUnlock()
	for k, v := range n.props {
		if _, ok := dst[k]; !ok {
			dst[k] = v
		}
	}
}
