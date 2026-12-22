package progress

import (
	"bytes"
	"strings"
	"testing"
)

func TestBarRendering(t *testing.T) {
	var buf bytes.Buffer
	bar := NewWithWriter("安装", 100, &buf, true)
	bar.Set(25)
	bar.Update(100, "完成")
	bar.Done()
	out := buf.String()
	if !strings.Contains(out, "安装") || !strings.Contains(out, "100%") || !strings.Contains(out, "完成") {
		t.Fatalf("unexpected progress output: %q", out)
	}
	if !strings.HasSuffix(out, "\n") {
		t.Fatalf("progress output should end with newline: %q", out)
	}
}

func TestBarDisabledWritesNothing(t *testing.T) {
	var buf bytes.Buffer
	bar := NewWithWriter("x", 10, &buf, false)
	bar.Set(5)
	bar.Done()
	if buf.Len() != 0 {
		t.Fatalf("disabled bar wrote %q", buf.String())
	}
}
