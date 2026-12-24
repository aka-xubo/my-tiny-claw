package context

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestTruncationBudgetAndMarker(t *testing.T) {
	s := "HEAD" + strings.Repeat("甲🙂", 3000) + "TAIL"
	for _, tc := range []struct {
		name     string
		truncate func(string, int) string
	}{{"middle", TruncateMiddle}, {"head", TruncateHead}} {
		for _, budget := range []int{0, 1, 6, 45, 100, ToolOutputMaxBytes, len(s), len(s) + 1} {
			got := tc.truncate(s, budget)
			if !utf8.ValidString(got) || len(got) > budget || (len(s) <= budget && got != s) {
				t.Fatalf("%s budget=%d len=%d", tc.name, budget, len(got))
			}
			if budget >= 100 && budget < len(s) {
				match := regexp.MustCompile("…\\[省略 ([0-9]+) 字节，原始长度 ([0-9]+) 字节\\]…").FindStringSubmatch(got)
				if len(match) != 3 || !strings.HasPrefix(got, "HEAD") || (tc.name == "middle" && !strings.HasSuffix(got, "TAIL")) {
					t.Fatal(tc.name, budget)
				}
				dropped, _ := strconv.Atoi(match[1])
				if dropped != len(s)-len(got)+len(match[0]) || match[2] != fmt.Sprint(len(s)) {
					t.Fatal(match)
				}
			}
		}
	}
}
