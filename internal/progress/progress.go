package progress

import (
	"fmt"
	"io"
	"os"
	"strings"
	"sync"
	"time"
)

// Bar is a small terminal progress bar. Output is written to stderr and is
// disabled automatically when stderr is not a terminal. Set FMPM_PROGRESS=1 to
// force it on (useful for logs/tests).
type Bar struct {
	mu      sync.Mutex
	title   string
	label   string
	total   int64
	current int64
	width   int
	out     io.Writer
	enabled bool
	last    time.Time
	lastCur int64
	done    bool
}

func shouldShow() bool {
	switch strings.ToLower(strings.TrimSpace(os.Getenv("FMPM_PROGRESS"))) {
	case "0", "false", "never":
		return false
	case "1", "true", "always", "force":
		return true
	}
	st, err := os.Stderr.Stat()
	return err == nil && st.Mode()&os.ModeCharDevice != 0
}

func New(title string, total int64) *Bar {
	return NewWithWriter(title, total, os.Stderr, shouldShow())
}

// NewWithWriter is useful for tests and for callers that want a custom writer.
func NewWithWriter(title string, total int64, out io.Writer, enabled bool) *Bar {
	return &Bar{title: title, total: total, width: 30, out: out, enabled: enabled}
}

func humanBytes(n int64) string {
	const unit = 1024
	if n < unit {
		return fmt.Sprintf("%d B", n)
	}
	div, exp := int64(unit), 0
	for v := n / unit; v >= unit; v /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f %ciB", float64(n)/float64(div), "KMGTPE"[exp])
}

func (b *Bar) renderLocked(force bool) {
	if !b.enabled || b.done {
		return
	}
	now := time.Now()
	if !force && now.Sub(b.last) < 80*time.Millisecond {
		return
	}
	b.last = now
	b.lastCur = b.current
	label := ""
	if b.label != "" {
		label = " " + b.label
	}
	title := b.title + label
	if b.total > 0 {
		ratio := float64(b.current) / float64(b.total)
		if ratio < 0 {
			ratio = 0
		}
		if ratio > 1 {
			ratio = 1
		}
		filled := int(ratio * float64(b.width))
		bar := strings.Repeat("#", filled) + strings.Repeat("-", b.width-filled)
		fmt.Fprintf(b.out, "\r%s [%s] %3.0f%% %s/%s", title, bar, ratio*100, humanBytes(b.current), humanBytes(b.total))
		return
	}
	spinner := []string{"|", "/", "-", "\\"}
	idx := int(time.Now().UnixNano()/int64(120*time.Millisecond)) % len(spinner)
	fmt.Fprintf(b.out, "\r%s [%s] %s", title, spinner[idx], humanBytes(b.current))
}

// Set updates the current value and throttles repaint.
func (b *Bar) Set(current int64) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.current = current
	b.renderLocked(false)
}

// Update is used for explicit steps; it repaints immediately.
func (b *Bar) Update(current int64, label string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.current = current
	if label != "" {
		b.label = label
	}
	b.renderLocked(true)
}

// Add increments the current value and throttles repaint.
func (b *Bar) Add(n int64) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.current += n
	b.renderLocked(false)
}

// Done paints the final state and terminates the bar line.
func (b *Bar) Done() {
	b.mu.Lock()
	defer b.mu.Unlock()
	if !b.enabled || b.done {
		return
	}
	if b.total > 0 && b.current >= b.total && b.lastCur != b.current {
		b.renderLocked(true)
	}
	fmt.Fprintln(b.out)
	b.done = true
}
