package executor

import (
	"bytes"
	"fmt"
	"io"
	"strings"
	"testing"
)

func TestFormatOutputShortUnchanged(t *testing.T) {
	data := []byte("all good\n")
	out, truncated := formatOutput(data, false, 32768)
	if out != "all good\n" || truncated {
		t.Errorf("formatOutput(short) = (%q, %v), want unchanged", out, truncated)
	}
}

func TestFormatOutputExactBoundary(t *testing.T) {
	data := bytes.Repeat([]byte("x"), 100)
	out, truncated := formatOutput(data, false, 100)
	if out != string(data) || truncated {
		t.Errorf("formatOutput(exact boundary) = (%q, %v), want unchanged", out, truncated)
	}
}

func TestFormatOutputTailTruncation(t *testing.T) {
	data := []byte(strings.Repeat("0123456789", 10000)) // 100_000 bytes
	const maxBytes = 1000

	out, truncated := formatOutput(data, false, maxBytes)
	if !truncated {
		t.Fatal("truncated = false, want true")
	}
	if int64(len(out)) > maxBytes {
		t.Errorf("output length %d exceeds maxOutputBytes %d", len(out), maxBytes)
	}
	if !strings.HasPrefix(out, "... [bura-mcp: output truncated") {
		t.Errorf("output does not start with the truncation notice: %q", out[:min(80, len(out))])
	}
	if !strings.Contains(out, "100000") {
		t.Errorf("truncation notice does not mention the total size: %q", out)
	}
	// The kept tail must be the final bytes of the original data.
	tail := out[len(out)-10:]
	wantTail := string(data[len(data)-10:])
	if tail != wantTail {
		t.Errorf("kept tail %q, want %q", tail, wantTail)
	}
}

func TestFormatOutputTinyBudget(t *testing.T) {
	data := []byte(strings.Repeat("y", 5000))
	const maxBytes = 10 // smaller than any notice
	out, truncated := formatOutput(data, false, maxBytes)
	if !truncated {
		t.Fatal("truncated = false, want true")
	}
	if len(out) != maxBytes {
		t.Errorf("output length %d, want exactly %d", len(out), maxBytes)
	}
}

func TestFormatOutputUnlimited(t *testing.T) {
	data := []byte("anything")
	out, truncated := formatOutput(data, false, 0)
	if out != "anything" || truncated {
		t.Errorf("formatOutput(maxBytes=0) = (%q, %v), want unchanged and not truncated", out, truncated)
	}
}

func TestFormatOutputCapped(t *testing.T) {
	data := bytes.Repeat([]byte("c"), 4096) // exactly at the capture limit
	const maxBytes = 2048

	out, truncated := formatOutput(data, true, maxBytes)
	if !truncated {
		t.Fatal("truncated = false, want true")
	}
	if int64(len(out)) > maxBytes {
		t.Errorf("output length %d exceeds maxOutputBytes %d", len(out), maxBytes)
	}
	if !strings.Contains(out, "capture limit") {
		t.Errorf("output does not mention the capture limit: %q", out)
	}
	if !strings.Contains(out, "truncated") {
		t.Errorf("output does not mention truncation: %q", out)
	}
}

func TestFormatOutputCappedUnlimitedBudget(t *testing.T) {
	data := []byte(strings.Repeat("z", 1024))
	out, truncated := formatOutput(data, true, 0)
	if !truncated {
		t.Fatal("truncated = false, want true")
	}
	if !strings.Contains(out, "capture limit") || !strings.HasSuffix(out, string(data)) {
		t.Errorf("capped unlimited output = %q", out[:min(120, len(out))])
	}
}

func TestReadLogsLimits(t *testing.T) {
	const limit = 100
	payload := []byte(strings.Repeat("q", limit*3))

	data, capped, err := readLogs(bytes.NewReader(payload), limit)
	if err != nil {
		t.Fatalf("readLogs: %v", err)
	}
	if !capped {
		t.Error("capped = false, want true")
	}
	if len(data) != limit {
		t.Errorf("len(data) = %d, want %d", len(data), limit)
	}

	small := []byte("tiny")
	data, capped, err = readLogs(bytes.NewReader(small), limit)
	if err != nil {
		t.Fatalf("readLogs: %v", err)
	}
	if capped {
		t.Error("capped = true for small input, want false")
	}
	if !bytes.Equal(data, small) {
		t.Errorf("data = %q, want %q", data, small)
	}
}

func TestReadLogsPropagatesError(t *testing.T) {
	_, _, err := readLogs(errReader{}, 10)
	if err == nil {
		t.Fatal("readLogs with failing reader = nil error, want error")
	}
}

type errReader struct{}

func (errReader) Read(p []byte) (int, error) {
	return 0, fmt.Errorf("boom")
}

var _ io.Reader = errReader{}
