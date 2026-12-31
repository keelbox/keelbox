package settings

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
)

// Read only the TOML forms we can locate unambiguously. Keep the spans of
// assignments so an edit leaves comments, hooks and unrelated tables alone.
// Never try to recognise a key in the middle of a string or array.
type document struct {
	root  object
	spans []span
}

type span struct {
	keys       []string
	start, end int
}

type object = map[string]any

var errUnsupported = errors.New("unsupported settings")

type parser struct{ s string }

func (p *parser) take(prefix string) bool {
	var ok bool
	p.s, ok = strings.CutPrefix(p.s, prefix)
	return ok
}

func (p *parser) space() {
	p.s = strings.TrimLeft(p.s, " \t\r")
	if p.take("#") {
		p.s = p.s[len(strings.SplitN(p.s, "\n", 2)[0]):]
	}
}

func (p *parser) quoted(multi bool) (string, bool) {
	q := p.s[:1]
	if multi && strings.HasPrefix(p.s, strings.Repeat(q, 3)) {
		q = strings.Repeat(q, 3)
	}
	p.take(q)
	if len(q) == 3 {
		p.take("\n")
	}
	start := p.s
	for len(p.s) > 0 {
		if strings.HasPrefix(p.s, q) {
			raw := start[:len(start)-len(p.s)]
			p.take(q)
			if len(q) == 3 && q[0] == '"' {
				// Embedded quotes are valid in a multiline basic string.
				var b strings.Builder
				for n := 0; n < len(raw); n++ {
					if raw[n] == '"' {
						b.WriteByte('\\')
					}
					if raw[n] == '\\' && n+1 < len(raw) {
						b.WriteByte(raw[n])
						n++
					}
					b.WriteByte(raw[n])
				}
				raw = b.String()
			}
			if q[0] == '\'' {
				return raw, true
			}
			v, err := strconv.Unquote("\"" + strings.ReplaceAll(strings.ReplaceAll(raw, "\n", "\\n"), "\r", "\\r") + "\"")
			return v, err == nil
		}
		if p.s[0] == '\n' && len(q) == 1 {
			break
		}
		if q[0] == '"' && p.take("\\") && len(p.s) == 0 {
			break
		}
		p.s = p.s[1:]
	}
	return "", false
}

func (p *parser) word(delims string) string {
	n := strings.IndexAny(p.s, delims)
	if n < 0 {
		n = len(p.s)
	}
	s := p.s[:n]
	p.s = p.s[n:]
	return s
}

func (p *parser) keys() []string {
	var out []string
	for {
		p.space()
		if len(p.s) == 0 {
			return nil
		}
		var k string
		if p.s[0] == '"' || p.s[0] == '\'' {
			var ok bool
			if k, ok = p.quoted(false); !ok {
				return nil
			}
		} else {
			k = p.word(" \t\r\n.]=,}")
		}
		if k == "" || len(out) > 16 {
			return nil
		}
		out = append(out, k)
		p.space()
		if !p.take(".") {
			return out
		}
	}
}

func (p *parser) value(depth int) (any, bool) {
	p.space()
	if depth > 16 || len(p.s) == 0 {
		return nil, false
	}
	switch p.s[0] {
	case '"', '\'':
		return p.quoted(true)
	case '[', '{':
		table := p.take("{")
		stop := "}"
		if !table {
			p.take("[")
			stop = "]"
		}
		obj := object{}
		list := []any{}
		for {
			p.space()
			for p.take("\n") {
				p.space()
			}
			if p.take(stop) {
				break
			}
			var keys []string
			if table {
				keys = p.keys()
				if len(keys) != 1 || !p.take("=") {
					return nil, false
				}
			}
			v, ok := p.value(depth + 1)
			if !ok {
				return nil, false
			}
			if table {
				obj[keys[0]] = v
			} else {
				list = append(list, v)
			}
			p.space()
			for p.take("\n") {
				p.space()
			}
			if p.take(stop) {
				break
			}
			if !p.take(",") {
				return nil, false
			}
		}
		if table {
			return obj, true
		}
		return list, true
	default:
		word := p.word(" \t\r\n,#]}")
		switch word {
		case "true", "false":
			return word == "true", true
		case "":
			return nil, false
		}
		// Numbers and dates are never imported.
		return nil, strings.ContainsAny(word[:1], "+-0123456789")
	}
}

func parseTOML(s string) (*document, error) {
	// As with JSON, refuse a byte order mark before reading or editing.
	// Otherwise it becomes part of the first key.
	if strings.HasPrefix(s, "\ufeff") {
		return nil, errUnsupported
	}
	p := parser{s}
	d := &document{root: object{}}
	var section []string
	for len(p.s) > 0 {
		start := len(s) - len(p.s)
		p.space()
		if p.take("\n") || p.s == "" {
			continue
		}
		header := p.take("[")
		array := header && p.take("[")
		keys := p.keys()
		if len(keys) == 0 {
			return nil, errUnsupported
		}
		if header {
			if !p.take("]") || array && !p.take("]") {
				return nil, errUnsupported
			}
			section = keys
			if array {
				// No imported setting lives in an array of tables.
				if keys[0] == "mcp_servers" {
					return nil, errUnsupported
				}
				section = []string{"__ignored"}
			}
		} else {
			if !p.take("=") {
				return nil, errUnsupported
			}
			keys = append(slices.Clone(section), keys...)
			v, ok := p.value(0)
			if !ok {
				return nil, errUnsupported
			}
			if keys[0] != "__ignored" {
				m := d.root
				for _, k := range keys[:len(keys)-1] {
					if _, exists := m[k]; !exists {
						m[k] = object{}
					}
					m, _ = m[k].(object)
					if m == nil {
						return nil, errUnsupported
					}
				}
				k := keys[len(keys)-1]
				if _, exists := m[k]; exists {
					return nil, errUnsupported
				}
				m[k] = v
			}
		}
		end := len(s) - len(p.s)
		p.space()
		if len(p.s) > 0 && !p.take("\n") {
			return nil, errUnsupported
		}
		d.spans = append(d.spans, span{keys, start, end})
	}
	return d, nil
}

// MCP values have already been reduced to strings, lists of strings and
// flat string tables. JSON strings and lists of strings are valid TOML.
func tomlValue(v any) string {
	if m, ok := v.(object); ok {
		var fields []string
		for _, k := range sorted(m) {
			fields = append(fields, encode(k)+" = "+tomlValue(m[k]))
		}
		return "{ " + strings.Join(fields, ", ") + " }"
	}
	return encode(v)
}

func encode(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}

func (d *document) edit(s string, i Item) (string, error) {
	keys := []string{i.Name}
	var replacement string
	if i.Kind == "mcp" {
		keys = []string{"mcp_servers", i.Name}
		var m object
		if json.Unmarshal([]byte(i.Value), &m) != nil {
			return "", errUnsupported
		}
		if _, ok := d.root["mcp_servers"]; ok {
			// An inline parent table is closed to further definitions.
			for _, r := range d.spans {
				if slices.Equal(r.keys, keys[:1]) && strings.Contains(s[r.start:r.end], "=") {
					return "", errUnsupported
				}
			}
		}
		replacement = fmt.Sprintf("[mcp_servers.%s]", encode(i.Name))
		for _, k := range sorted(m) {
			replacement += "\n" + k + " = " + tomlValue(m[k])
		}
	} else {
		replacement = i.Name + " = " + i.Value
	}
	// Keep any neighbouring tables (including tables of other servers).
	var b strings.Builder
	pos := 0
	for _, r := range d.spans {
		if len(r.keys) < len(keys) || !slices.Equal(r.keys[:len(keys)], keys) {
			continue
		}
		b.WriteString(s[pos:r.start])
		if i.Kind != "mcp" {
			b.WriteString(replacement)
			replacement = ""
		}
		pos = r.end
	}
	b.WriteString(s[pos:])
	out := b.String()
	if replacement != "" {
		if i.Kind == "mcp" {
			out = strings.TrimRight(out, "\n") + "\n" + replacement + "\n"
		} else {
			out = replacement + "\n" + out
		}
	}
	return out, nil
}
