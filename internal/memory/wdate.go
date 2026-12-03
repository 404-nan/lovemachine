package memory

import (
	"os/exec"
	"strconv"
	"strings"
	"time"
)

func dateInt(t time.Time) int {
	return t.Year()*10000 + int(t.Month())*100 + t.Day()
}

func fillLineDates(out []int, date int) {
	for i := range out {
		out[i] = date
	}
}

func insideGitRepo(repo string) bool {
	cmd := exec.Command("git", "-C", repo, "rev-parse", "--is-inside-work-tree")
	return cmd.Run() == nil
}

func blameLineDates(repo, rel string, count int) []int {
	out := make([]int, count)
	today := dateInt(time.Now())
	cmd := exec.Command("git", "-C", repo, "blame", "--line-porcelain", "--", rel)
	raw, err := cmd.Output()
	if err != nil {
		if insideGitRepo(repo) {
			fillLineDates(out, today)
		}
		return out
	}
	idx := 0
	sha := ""
	committerTime := int64(0)
	committerTZ := "+0000"
	for _, line := range strings.Split(string(raw), "\n") {
		if fields := strings.Fields(line); len(fields) >= 3 && isHexSHA(fields[0]) {
			sha = fields[0]
			committerTime = 0
			committerTZ = "+0000"
			continue
		}
		if v, ok := strings.CutPrefix(line, "committer-time "); ok {
			committerTime, _ = strconv.ParseInt(v, 10, 64)
			continue
		}
		if v, ok := strings.CutPrefix(line, "committer-tz "); ok {
			committerTZ = v
			continue
		}
		if !strings.HasPrefix(line, "\t") {
			continue
		}
		if idx >= len(out) {
			break
		}
		if isZeroSHA(sha) || committerTime == 0 {
			out[idx] = today
		} else {
			out[idx] = dateInt(time.Unix(committerTime, 0).In(time.FixedZone("", tzOffsetSeconds(committerTZ))))
		}
		idx++
	}
	return out
}

func isHexSHA(s string) bool {
	if len(s) < 4 {
		return false
	}
	for _, r := range s {
		if !(r >= '0' && r <= '9' || r >= 'a' && r <= 'f') {
			return false
		}
	}
	return true
}

func isZeroSHA(s string) bool {
	return s != "" && strings.Trim(s, "0") == ""
}

func tzOffsetSeconds(tz string) int {
	if len(tz) != 5 || (tz[0] != '+' && tz[0] != '-') {
		return 0
	}
	h, err1 := strconv.Atoi(tz[1:3])
	m, err2 := strconv.Atoi(tz[3:5])
	if err1 != nil || err2 != nil {
		return 0
	}
	v := h*3600 + m*60
	if tz[0] == '-' {
		return -v
	}
	return v
}

func daysApart(a, b int) int {
	ta := time.Date(a/10000, time.Month((a/100)%100), a%100, 0, 0, 0, 0, time.UTC)
	tb := time.Date(b/10000, time.Month((b/100)%100), b%100, 0, 0, 0, 0, time.UTC)
	d := int(tb.Sub(ta).Hours() / 24)
	if d < 0 {
		return -d
	}
	return d
}
