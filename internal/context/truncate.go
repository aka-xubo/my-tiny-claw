package context

import (
	"fmt"
	"unicode/utf8"
)

const ToolOutputMaxBytes = 16 * 1024

func headEnd(s string, n int) int {
	for n > 0 && n < len(s) && !utf8.RuneStart(s[n]) {
		n--
	}
	return n
}

func TruncateHead(s string, maxBytes int) string {
	return truncate(s, maxBytes, false)
}

func TruncateMiddle(s string, maxBytes int) string {
	return truncate(s, maxBytes, true)
}

func truncate(s string, maxBytes int, keepTail bool) string {
	if len(s) <= maxBytes {
		return s
	}
	// 按最大可能的省略字节数预留标记空间，使标记也计入字节上限。
	const format = "…[省略 %d 字节，原始长度 %d 字节]…"
	budget := maxBytes - len(fmt.Sprintf(format, len(s), len(s)))
	if budget < 0 {
		return s[:headEnd(s, max(0, maxBytes))]
	}
	tail := len(s)
	if keepTail {
		tail -= budget / 2
		budget -= budget / 2
		for tail < len(s) && !utf8.RuneStart(s[tail]) {
			tail++
		}
	}
	head := headEnd(s, budget)
	return s[:head] + fmt.Sprintf(format, tail-head, len(s)) + s[tail:]
}
