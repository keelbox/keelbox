package modules

import (
	"bytes"
	"encoding/json"
	"reflect"

	"github.com/keelbox/keelbox/internal/engine"
)

// Disconnect just our Stop hook. Leave edited entries for review, keeping
// the binary while a hook could still call it.
func (p *RemovalPlan) antigravityHook(e *engine.Env) (bool, error) {
	u := p.agent
	f, err := readRemoval(e, u.Home+agyHooksPath, u.Name, settings)
	if err != nil || !f.info.Exists {
		return false, err
	}
	if f.info.IsRegular && f.info.Owner == u.Name {
		if next, ok := withoutAgyHook(f.before); ok {
			f.edit, f.after = next != nil, next
			if f.edit {
				f.part = " (keelbox Stop hook)"
			}
			p.files = append(p.files, f)
			if !bytes.Contains(next, []byte(BinaryPath)) {
				return false, nil
			}
		}
	}
	p.left = append(p.left, f.path+" (personal or unverified hooks)")
	if f.info.IsSymlink || bytes.Contains(f.before, []byte(BinaryPath)) {
		p.Remaining = append(p.Remaining, f.path)
		return true, nil
	}
	return false, nil
}

// Splice the member out of the original bytes. Re-encoding a map could
// discard duplicate keys or change the owner's values and formatting.
func withoutAgyHook(data []byte) ([]byte, bool) {
	if !json.Valid(data) {
		return nil, false
	}
	d := json.NewDecoder(bytes.NewReader(data))
	if t, _ := d.Token(); t != json.Delim('{') {
		return nil, false
	}
	var start, end int64
	for d.More() {
		before := d.InputOffset()
		key, _ := d.Token()
		var value json.RawMessage
		if d.Decode(&value) != nil {
			return nil, false
		}
		if key != agyHookKey {
			continue
		}
		if end != 0 || !reflect.DeepEqual(hookValue(value), hookValue(agyHook)) {
			return nil, false
		}
		start, end = before, d.InputOffset()
		if data[start] != ',' { // First member has no preceding comma.
			if !d.More() {
				return nil, true
			}
			end = d.InputOffset() + 1
		}
	}
	if end == 0 {
		return nil, false
	}
	return append(bytes.Clone(data[:start]), data[end:]...), true
}
