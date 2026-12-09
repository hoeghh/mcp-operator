package executor

import (
	"fmt"
	"io"
	"strings"
)

const (
	// captureWarningFormat is prepended when a task produced more output
	// than the in-memory capture limit allows us to read.
	captureWarningFormat = "... [bura-mcp: WARNING: task output exceeded the %d byte capture limit; only part of the log is shown] ...\n"
	// truncationNoticeFormat is prepended when output is tail-truncated to
	// the task's maxOutputBytes.
	truncationNoticeFormat = "... [bura-mcp: output truncated to the last %d bytes of %d; %d bytes omitted] ...\n"
)

// readLogs reads at most limit bytes from rc. It reports whether the stream
// held more data than the limit (in which case data contains the first limit
// bytes).
func readLogs(rc io.Reader, limit int64) (data []byte, capped bool, err error) {
	data, err = io.ReadAll(io.LimitReader(rc, limit+1))
	if err != nil {
		return nil, false, fmt.Errorf("read task logs: %w", err)
	}
	if int64(len(data)) > limit {
		capped = true
		data = data[:limit]
	}
	return data, capped, nil
}

// formatOutput renders log data for the MCP tool result. It applies the tail
// truncation required by spec.maxOutputBytes and, when the in-memory capture
// limit was hit, an additional warning so the agent knows the log is
// incomplete. The returned text never exceeds maxBytes (when positive),
// notices included.
func formatOutput(data []byte, capped bool, maxBytes int64) (output string, truncated bool) {
	needsTruncation := maxBytes > 0 && int64(len(data)) > maxBytes
	if !capped && !needsTruncation {
		return string(data), false
	}

	var notices strings.Builder
	if capped {
		fmt.Fprintf(&notices, captureWarningFormat, len(data))
	}
	if needsTruncation {
		fmt.Fprintf(&notices, truncationNoticeFormat, maxBytes, len(data), int64(len(data))-maxBytes)
	}
	prefix := notices.String()

	if maxBytes <= 0 {
		// Unlimited output budget: only the capture cap applies.
		return prefix + string(data), true
	}

	budget := maxBytes - int64(len(prefix))
	if budget < 0 {
		budget = 0
	}
	if budget == 0 {
		// Not even the notices fit: clip them to the budget.
		if int64(len(prefix)) > maxBytes {
			prefix = prefix[:maxBytes]
		}
		return prefix, true
	}

	tail := data
	if int64(len(tail)) > budget {
		tail = tail[len(tail)-int(budget):]
	}
	return prefix + string(tail), true
}
