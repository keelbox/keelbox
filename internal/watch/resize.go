package watch

import (
	"context"
	"fmt"
	"time"

	"github.com/keelbox/keelbox/internal/agentlimits"
	"github.com/keelbox/keelbox/internal/config"
	"github.com/keelbox/keelbox/internal/engine"
	"github.com/keelbox/keelbox/internal/events"
	"github.com/keelbox/keelbox/internal/logbook"
	"github.com/keelbox/keelbox/internal/snapshot"
	"github.com/keelbox/keelbox/internal/system"
)

// Only include capacity. MemAvailable changes with every allocation.
type boxSize struct {
	CPUs int   `json:"cpus"`
	RAM  int64 `json:"ram"`
}

func (s boxSize) String() string {
	if s.CPUs == 1 {
		return "1 CPU and " + agentlimits.Size(s.RAM) + " RAM"
	}
	return fmt.Sprintf("%d CPUs and %s RAM", s.CPUs, agentlimits.Size(s.RAM))
}

func (st *State) sizeOf(h *snapshot.Host) *boxSize {
	if h == nil || h.CPUs <= 0 || h.Memory <= 0 {
		return nil
	}
	return &boxSize{CPUs: h.CPUs, RAM: st.LimitRAM(h.Memory)}
}

// RAMThreshold is the smallest change that counts as a resize.
func RAMThreshold(ram int64) int64 { return max(64<<20, ram/20) }

func ramChanged(old, next int64) bool {
	minimum := RAMThreshold(old)
	return next-old >= minimum || old-next >= minimum
}

// Matches reports whether the CPU count is unchanged and RAM is within the resize threshold.
func (s boxSize) Matches(cpus int, ram int64) bool {
	return s.CPUs == cpus && !ramChanged(s.RAM, ram)
}

// LimitRAM keeps the same baseline for apply, doctor, the primer and watch.
func (st *State) LimitRAM(ram int64) int64 {
	if st.Size != nil && ram > 0 && !ramChanged(st.Size.RAM, ram) {
		return st.Size.RAM
	}
	return ram
}

func (st *State) setSize(s *boxSize) {
	st.Size, st.PendingSize = s, nil
	st.SizeHeld, st.SizeFailed = false, false
}

// SizeStep records the size apply set the limits for, even on a box that
// has not run the watch service yet. Leave the heartbeat to the service.
func SizeStep(resize engine.Step) engine.Step {
	return engine.Step{
		Name:        "limits-size",
		Bookkeeping: true,
		Check: func(ctx context.Context, e *engine.Env) (engine.Status, error) {
			st, _ := ReadState(e.X)
			s := st.sizeOf(snapshot.ReadHost(ctx, e.X))
			if s == nil || st.Size != nil && st.Size.Matches(s.CPUs, s.RAM) {
				return engine.Converged(), nil
			}
			// Keep the old baseline while a reload is still due, including
			// when only a confirmed resize can justify a blind reload.
			if st.Size != nil {
				if status, err := resize.Check(ctx, e); err != nil || !status.OK {
					return engine.Converged(), nil
				}
			}
			return engine.Pending("record the agent's limits for %s", s), nil
		},
		Apply: func(ctx context.Context, e *engine.Env) error {
			st, _ := ReadState(e.X)
			st.setSize(st.sizeOf(snapshot.ReadHost(ctx, e.X)))
			return writeState(e.X, st)
		},
	}
}

// ResizeFunc runs only the steps that depend on the box's size (ADR 0115).
type ResizeFunc func(context.Context, *engine.Env, *snapshot.Host) error

// confirmed waits for two consecutive, matching readings. Compare with
// the last size applied, so a gradual change that settles counts too.
func (st *State) confirmed(next *boxSize) bool {
	switch {
	case next == nil:
		st.PendingSize = nil
	case st.Size == nil || *st.Size == *next:
		// An older box has no baseline. Apply checks the live limits
		// independently, even if they were stale before the first run.
		st.setSize(next)
	case st.PendingSize != nil && st.PendingSize.Matches(next.CPUs, next.RAM):
		st.PendingSize = next
		return true
	default:
		if st.PendingSize != nil {
			st.SizeHeld, st.SizeFailed = false, false
		}
		st.PendingSize = next
	}
	return false
}

// FixedCeilingWarning gives the same remedy in doctor and the resize event.
func FixedCeilingWarning(box string, ceiling, ram int64) string {
	return fmt.Sprintf("The fixed ceiling of %s no longer limits the agent on %s of RAM. Set memory: %s under users.agent.limits and run keelbox apply %s", agentlimits.Size(ceiling), agentlimits.Size(ram), config.DefaultMemoryLimit, box)
}

func followSize(ctx context.Context, e *engine.Env, st *State, host *snapshot.Host, now time.Time, resize ResizeFunc) {
	next := st.sizeOf(host)
	if resize == nil || !st.confirmed(next) {
		return
	}
	u := e.AgentUser()
	if u.UID < 0 {
		return
	}
	run, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	l, _ := e.Cfg.AgentLimits()
	ceiling := l.MemoryMax(next.RAM)
	figure := agentlimits.Size(ceiling)
	detail := fmt.Sprintf("The box changed from %s to %s. ", st.Size, next)
	held := holdCeiling(run, e, u, ceiling)
	var err error
	if !held {
		err = resize(run, e, host)
	}
	switch {
	case held && st.SizeHeld:
		return
	case held:
		detail += fmt.Sprintf("Lowering the ceiling to %s now could stop the agent's work. The watch run will try again when memory use falls.", figure)
	case err != nil:
		detail += "The watch run could not finish updating the limits and primer. The intended memory ceiling was " + figure + "."
	default:
		// An override or a missing control can leave a different ceiling.
		c, found, _ := agentlimits.ReadSlice(run, e.X, u.UID)
		figure = ""
		if found && c.HasMemoryMax {
			figure = agentlimits.Size(c.MemoryMax)
		}
		switch {
		case !found:
			detail += "The watch run could not check the live memory ceiling."
		case l.MemoryBytes >= next.RAM && c.MemoryMax == l.MemoryBytes:
			detail += FixedCeilingWarning(e.Cfg.Box, c.MemoryMax, next.RAM)
		case c.MemoryMax < 0:
			detail += "The agent has no memory ceiling."
		default:
			detail += "The agent's memory ceiling is " + figure + "."
		}
	}
	rec := logbook.Record{Time: now, Kind: logbook.KindWatch, Changes: []engine.Change{{Module: "watch", Step: "box-resized", Detail: detail}}}
	if err != nil {
		rec.Result, rec.Error = logbook.ResultFailed, errText(err)
		e.Printf("keelbox watch-run: resize: %s\n", rec.Error)
		if st.SizeFailed {
			return
		}
		st.SizeFailed = true
	}
	if logErr := logbook.Action(e.X, rec); logErr != nil {
		e.Printf("keelbox watch-run: logbook: %v\n", logErr)
	}
	if err != nil {
		return // keep the old size and retry
	}
	if !st.SizeHeld {
		k, _ := events.Lookup("box-resized")
		ev := events.Event{Time: now, Source: events.SourceWatch, Kind: k.Name, Level: k.Level, Box: e.Cfg.Box, Key: "watch:resize",
			Fields: map[string]string{"old_size": st.Size.String(), "new_size": next.String(), "detail": detail}}
		if figure != "" {
			ev.Fields["ceiling"] = figure
		}
		if _, err := events.Emit(e.X, ev); err != nil {
			e.Printf("keelbox watch-run: event %s: %v\n", k.Name, err)
		}
	}
	if held {
		st.SizeHeld = true
	} else {
		st.setSize(next)
	}
}

// Leave a tenth of the new ceiling free for allocations while systemd
// reloads. A reload by something else can still lower it at any time.
func holdCeiling(ctx context.Context, e *engine.Env, u system.User, ceiling int64) bool {
	if ceiling < 0 {
		return false
	}
	c, found, _ := agentlimits.ReadSlice(ctx, e.X, u.UID)
	if !found || !c.HasMemoryMax || c.MemoryMax >= 0 && c.MemoryMax <= ceiling {
		return false
	}
	var reader agentlimits.Reader = e.X
	if c.Systemd {
		reader = e.FS(u.Name)
	}
	return c.Memory < 0 || agentlimits.WorkingSet(reader, u.UID, c.Memory) > ceiling-ceiling/10
}
