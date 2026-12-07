package gent

import (
	"encoding/binary"
	"encoding/json"
	"strconv"
)

// Children precede parents. Identity includes each property name and child ID, so equal
// subtrees share storage without conflating different roles, order, or changed Hook input.
type displayNode struct {
	literal string
	kind    byte
	names   []string
	items   []int
	size    int
	uses    int
	shared  int
}

type displayWire struct {
	nodes   []displayNode
	ids     map[string]int
	strings map[string]int
	names   map[string]string
	key     []byte
}

func (w *displayWire) intern(key string, node displayNode) int {
	if id, ok := w.ids[key]; ok {
		return id
	}
	id := len(w.nodes)
	w.ids[key] = id
	node.shared = -1
	w.nodes = append(w.nodes, node)
	return id
}

func (w *displayWire) literal(raw string) int {
	return w.intern(raw, displayNode{literal: raw, size: len(raw)})
}

func (w *displayWire) text(s string) int {
	if id, ok := w.strings[s]; ok {
		return id
	}
	raw, _ := json.Marshal(s) // A Go string always has a JSON representation.
	id := w.literal(string(raw))
	w.strings[s] = id
	return id
}

func (w *displayWire) name(s string) string {
	if raw, ok := w.names[s]; ok {
		return raw
	}
	raw, _ := json.Marshal(s)
	w.names[s] = string(raw)
	return w.names[s]
}

func (w *displayWire) composite(kind byte, names []string, items []int) int {
	// Prefix binary keys with NUL, which cannot start a JSON literal.
	key := append(w.key[:0], 0, kind)
	for i, id := range items {
		if kind == '{' {
			key = binary.AppendUvarint(key, uint64(len(names[i])))
			key = append(key, names[i]...)
		}
		key = binary.AppendUvarint(key, uint64(id))
	}
	w.key = key
	if id, ok := w.ids[string(key)]; ok {
		return id
	}
	return w.intern(string(key), displayNode{kind: kind, names: names, items: items})
}

// {"$":0} is a reference. Escape literal singleton objects named "$" or "~" as {"~":object}.
// This works for arbitrary application JSON, including a literal escape inside another escape.
func (n *displayNode) escaped() bool {
	return len(n.names) == 1 && (n.names[0] == "$" || n.names[0] == "~")
}

func (w *displayWire) document(root int) []byte {
	// Count edges in the unique tree first. A shared parent already covers all repeated uses
	// of its children. This conservative count avoids paying twice for the same saving.
	for _, parent := range w.nodes {
		for _, id := range parent.items {
			w.nodes[id].uses++
		}
	}
	var shared []int
	definitionBytes := 0
	for i := range w.nodes {
		n := &w.nodes[i]
		if n.kind != 0 {
			n.size = 2 + max(0, len(n.items)-1)
			for j, id := range n.items {
				n.size += w.nodes[id].size
				if n.kind == '{' {
					n.size += len(w.name(n.names[j])) + 1
				}
			}
			if n.escaped() {
				n.size += len(`{"~":}`)
			}
		}
		refSize := len(`{"$":}`) + len(strconv.Itoa(len(shared)))
		overhead := 1 // Comma between definitions.
		if len(shared) == 0 {
			overhead = len(`,"displayValues":[]`)
		}
		if n.uses > 1 && n.uses*(n.size-refSize) > n.size+overhead {
			n.shared = len(shared)
			shared = append(shared, i)
			definitionBytes += n.size + overhead
			n.size = refSize
		}
	}
	size := w.nodes[root].size + len(`"displayVersion":1,`) + definitionBytes
	out := make([]byte, 0, size)
	out = append(out, `{"displayVersion":1`...)
	if len(shared) > 0 {
		out = append(out, `,"displayValues":[`...)
		for i, id := range shared {
			if i > 0 {
				out = append(out, ',')
			}
			out = w.appendNode(out, id, true)
		}
		out = append(out, ']')
	}
	n := &w.nodes[root]
	for i, id := range n.items {
		out = append(out, ',')
		out = append(out, w.name(n.names[i])...)
		out = append(out, ':')
		out = w.appendNode(out, id, false)
	}
	return append(out, '}')
}

func (w *displayWire) appendNode(out []byte, id int, definition bool) []byte {
	n := &w.nodes[id]
	if n.shared >= 0 && !definition {
		out = append(out, `{"$":`...)
		out = strconv.AppendInt(out, int64(n.shared), 10)
		return append(out, '}')
	}
	if n.kind == 0 {
		return append(out, n.literal...)
	}
	if n.escaped() {
		out = append(out, `{"~":`...)
	}
	out = append(out, n.kind)
	for i, item := range n.items {
		if i > 0 {
			out = append(out, ',')
		}
		if n.kind == '{' {
			out = append(out, w.name(n.names[i])...)
			out = append(out, ':')
		}
		out = w.appendNode(out, item, false)
	}
	if n.kind == '[' {
		return append(out, ']')
	}
	out = append(out, '}')
	if n.escaped() {
		out = append(out, '}')
	}
	return out
}
