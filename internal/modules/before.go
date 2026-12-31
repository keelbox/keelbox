package modules

import (
	"context"
	"encoding/json"
	"slices"
	"strings"

	"github.com/keelbox/keelbox/internal/engine"
	"github.com/keelbox/keelbox/internal/system"
)

// BeforePath records what uninstall cannot read back from the machine:
// whether UFW was on before keelbox, which accounts keelbox created, and
// which sleep targets were masked before keelbox masked them all.
// What is not in it is unknown, never assumed.
const BeforePath = "/var/lib/keelbox/before.json"

type beforeRecord struct {
	UFWActive *bool          `json:"ufw_active,omitempty"`
	Created   map[string]int `json:"created_accounts,omitempty"` // name to user ID
	// SleepMasks is there, maybe empty, while keelbox holds the targets.
	SleepMasks *[]string `json:"masked_sleep_targets,omitempty"`
}

// readBefore returns ok false for a record that cannot be read. A missing
// one is empty.
func readBefore(x system.FS) (r beforeRecord, ok bool) {
	st, err := x.Stat(BeforePath)
	if err != nil || !st.Exists {
		return r, err == nil
	}
	if !st.IsRegular || st.Owner != "root" || st.Mode&0022 != 0 {
		return r, false
	}
	b, err := x.ReadFile(BeforePath)
	if err != nil || json.Unmarshal(b, &r) != nil {
		return beforeRecord{}, false
	}
	return r, true
}

// noteBefore leaves a damaged record alone: its facts stay unknown.
func noteBefore(e *engine.Env, change func(*beforeRecord)) error {
	r, ok := readBefore(e.X)
	if !ok {
		return nil
	}
	change(&r)
	b, err := json.Marshal(r)
	if err != nil {
		return err
	}
	return e.X.WriteFile(BeforePath, append(b, '\n'), 0o600, "root", "root")
}

// noteUFW runs before keelbox first changes UFW. A rule of keelbox's
// means an older keelbox got here first, so the answer is lost.
func noteUFW(e *engine.Env, prior ufwState) error {
	if r, ok := readBefore(e.X); !ok || r.UFWActive != nil {
		return nil
	}
	if prior.unreadable || strings.Contains(prior.added, "comment 'keelbox ") {
		return nil
	}
	return noteBefore(e, func(r *beforeRecord) { r.UFWActive = &prior.active })
}

// noteSleepMasks runs before keelbox masks the sleep targets. keelbox's
// logind file without a record means an older keelbox masked them.
func noteSleepMasks(ctx context.Context, e *engine.Env) error {
	if r, ok := readBefore(e.X); !ok || r.SleepMasks != nil || keelboxOwns(e, LogindDropIn) {
		return nil
	}
	yes, _ := masked(ctx, e)
	if yes == nil {
		yes = []string{}
	}
	return noteBefore(e, func(r *beforeRecord) { r.SleepMasks = &yes })
}

// ourSleepMasks are the targets to unmask when keelbox lets go of them, and
// whether a record says so. Without one that is all of them.
func ourSleepMasks(e *engine.Env) (ours []string, known bool) {
	r, _ := readBefore(e.X)
	if r.SleepMasks == nil {
		return SleepTargets, false
	}
	for _, t := range SleepTargets {
		if !slices.Contains(*r.SleepMasks, t) {
			ours = append(ours, t)
		}
	}
	return ours, true
}

func unmaskSleep(ctx context.Context, e *engine.Env, ours []string) error {
	if len(ours) == 0 {
		return nil
	}
	_, err := e.X.Run(ctx, system.C("systemctl", append([]string{"unmask"}, ours...)...))
	return err
}

func noteCreated(e *engine.Env, u system.User) error {
	return noteBefore(e, func(r *beforeRecord) {
		if r.Created == nil {
			r.Created = map[string]int{}
		}
		r.Created[u.Name] = u.UID
	})
}
