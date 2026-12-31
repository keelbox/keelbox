package ui

import (
	"bytes"
	"io"
	"regexp"
	"strings"
	"sync"
)

// Report styles the text plan, doctor and status print, on the
// box or here, as it passes to a terminal: marks for ok, warn and FAIL,
// module names as headings, keys dimmed. It adds style around the lines it
// recognises and passes every other line unchanged, so a box on another
// keelbox version still reads; the text itself is the box's, already made
// plain (internal/plain) where an account on the box could have written it.
type Report struct {
	mu       sync.Mutex
	out      io.Writer
	st       Style
	status   bool
	partial  []byte
	failures []string
}

// NewReport styles plan or doctor output (status false) or status output to out.
func NewReport(out io.Writer, st Style, status bool) *Report {
	return &Report{out: out, st: st, status: status}
}

func (r *Report) Write(b []byte) (int, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.partial = append(r.partial, b...)
	for {
		i := bytes.IndexByte(r.partial, '\n')
		if i < 0 {
			break
		}
		line := string(r.partial[:i])
		r.partial = r.partial[i+1:]
		if !r.status && strings.HasPrefix(line, "  FAIL  ") {
			r.failures = append(r.failures, line)
		}
		if _, err := io.WriteString(r.out, r.line(line)+"\n"); err != nil {
			return len(b), err
		}
	}
	return len(b), nil
}

// Close repeats failures after all the checks, including any that
// ran on the laptop after the box finished its report.
func (r *Report) Close() {
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.partial) > 0 {
		_, _ = io.WriteString(r.out, r.line(string(r.partial)))
		r.partial = nil
	}
	if len(r.failures) > 0 {
		_, _ = io.WriteString(r.out, "\n"+r.st.Bold("Failed checks")+"\n")
		for _, line := range r.failures {
			_, _ = io.WriteString(r.out, r.line(line)+"\n")
		}
		r.failures = nil
	}
}

var (
	reportHeadRe  = regexp.MustCompile(`^keelbox (doctor|status|plan): (\S+) \((.*)\)$`)
	planRowRe     = regexp.MustCompile(`^  ([+=!])  (\S+)(?: +(.*))?$`)
	findingRe     = regexp.MustCompile(`^  (ok  |warn|FAIL)  (.{24}\S*) (.*)$`)
	moduleRe      = regexp.MustCompile(`^[a-z][a-z-]*$`)
	doctorCountRe = regexp.MustCompile(`^(\d+) ok, (\d+) warnings?, (\d+) failures?\.$`)
	statusRowRe   = regexp.MustCompile(`^([a-z][a-z -]{0,9}?)( +)(\S.*)$`)
)

// statusValueCol is the column a status row's value starts at.
const statusValueCol = 11

// findingDetailCol is the column a finding's detail starts at: the mark,
// the 24-column check name and the spaces around them.
const findingDetailCol = 30

func (r *Report) line(l string) string {
	st := r.st
	if !st.Live {
		if st.Width > 0 && Width(l) > st.Cols() {
			return st.Plain(l, 2)
		}
		return l
	}
	if m := reportHeadRe.FindStringSubmatch(l); m != nil {
		return st.Plain(st.Heading(capital(m[1]))+st.Sep()+st.Bold(m[2])+" "+st.Dim(m[3]), 0)
	}
	if r.status {
		// A row's value wraps under itself, and so does a line that
		// carries on under a value.
		if m := statusRowRe.FindStringSubmatch(l); m != nil && len(m[1])+len(m[2]) == statusValueCol {
			return st.Dim(m[1]) + m[2] + Hang(m[3], st.Cols()-statusValueCol, statusValueCol)
		}
		if rest, ok := strings.CutPrefix(l, strings.Repeat(" ", statusValueCol)); ok && rest != "" && rest[0] != ' ' {
			return strings.Repeat(" ", statusValueCol) + Hang(rest, st.Cols()-statusValueCol-2, statusValueCol+2)
		}
		return l
	}
	if m := planRowRe.FindStringSubmatch(l); m != nil {
		return st.reportRow(m[1], m[2], m[3])
	}
	if strings.HasPrefix(l, "Plan: ") || strings.HasPrefix(l, "No changes.") {
		return st.Plain(st.Bold(l), 0)
	}
	if m := findingRe.FindStringSubmatch(l); m != nil {
		return st.reportRow(strings.TrimSpace(m[1]), strings.TrimRight(m[2], " "), m[3])
	}
	if moduleRe.MatchString(l) {
		return st.Bold(l)
	}
	if m := doctorCountRe.FindStringSubmatch(l); m != nil {
		// A count of none is dimmed and unmarked: a red cross beside
		// "0 failures" reads as a failure.
		count := func(mark string, n int, one, many string) string {
			if n == 0 {
				return st.Dim(plural(n, one, many))
			}
			return mark + " " + plural(n, one, many)
		}
		return st.Tick() + " " + m[1] + " ok" + st.Sep() + count(st.Bang(), atoi(m[2]), "warning", "warnings") + st.Sep() + count(st.Cross(), atoi(m[3]), "failure", "failures")
	}
	return l
}

// reportRow gives a plan step and a doctor check the same columns.
// When there is too little room beside the name, start the detail below it.
func (st Style) reportRow(level, name, detail string) string {
	// The mark and its surrounding spaces take five columns.
	longName := Width(name)+5 > st.Cols()
	if longName {
		name = Hang(name, st.Cols()-5, 5)
	}
	var mark string
	switch level {
	case "ok", "=":
		mark = st.Tick()
	case "+":
		mark = st.Accent("+")
	case "warn":
		mark, name = st.Bang(), st.Warn(name)
	default:
		mark, name = st.Cross(), st.Bad(st.Bold(name))
	}
	head := "  " + Pad(mark, 2) + " " + name
	if detail == "" {
		return head
	}
	col := max(findingDetailCol, Width(head)+1)
	room := st.Cols() - col
	if longName || room < 30 && Width(detail) > room {
		col = 6
		head += "\n      "
	} else {
		head = Pad(head, col)
	}
	detail = Hang(detail, st.Cols()-col, col)
	if level == "ok" || level == "=" {
		detail = st.Dim(detail)
	}
	return head + detail
}

func atoi(s string) int {
	n := 0
	for _, c := range s {
		n = n*10 + int(c-'0')
	}
	return n
}
