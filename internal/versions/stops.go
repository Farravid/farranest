package versions

import (
	"fmt"
	"slices"
	"strings"

	"github.com/farravid/farranest/internal/upd"
)

// Rule kinds of upd.StopRule.
const (
	StopMajor    = "major"    // one major at a time
	StopVersions = "versions" // the versions the app names
)

// stopRules: apps that break when an update jumps over certain versions. Only
// what their official documentation says, with the page that says it.
var stopRules = []struct {
	images []string // last part of the repository
	rule   upd.StopRule
	// series lists the mandatory stops, as X.Y; from openFrom on, every major
	// stops at the minors in every.
	series   []string
	openFrom int
	every    []int
}{
	{
		images: []string{"nextcloud"},
		rule:   upd.StopRule{Kind: StopMajor, Doc: "https://docs.nextcloud.com/server/latest/admin_manual/maintenance/upgrade.html"},
	},
	{
		images: []string{"gitlab-ce", "gitlab-ee"},
		rule:   upd.StopRule{Kind: StopVersions, Doc: "https://docs.gitlab.com/update/upgrade_paths/"},
		series: []string{
			"12.0", "12.1", "12.10", "13.0", "13.1", "13.8", "13.12", "14.0", "14.3", "14.9", "14.10",
			// 15.1, 16.0, 16.1, 16.2 and 17.1 are stops only for some
			// installations (several web nodes, npm packages, many users or
			// pipelines). Farranest can't tell which, and stopping there is safe.
			"15.0", "15.1", "15.4", "15.11", "16.0", "16.1", "16.2", "16.3", "16.7", "16.11",
			"17.1", "17.3", "17.5", "17.8", "17.11",
		},
		openFrom: 18,
		every:    []int{2, 5, 8, 11},
	},
}

func lastPart(repo string) string {
	return strings.ToLower(repo[strings.LastIndex(repo, "/")+1:])
}

// StopRule returns the rule an image is born with, or nil.
func StopRule(repo string) *upd.StopRule {
	for _, r := range stopRules {
		if slices.Contains(r.images, lastPart(repo)) {
			rule := r.rule
			return &rule
		}
	}
	return nil
}

// NextStop returns the version that has to go before `to`, or nil when `to`
// can be reached from `from` in one update. oneMajor is the rule a person
// ticked; an image with its own rule keeps that one.
func NextStop(repo string, oneMajor bool, from, to string, tags []string) *upd.Stop {
	cur, ok1 := Parse(from)
	dst, ok2 := Parse(to)
	if !ok1 || !ok2 || Compare(dst, cur) <= 0 || !sameScheme(cur, dst) {
		return nil
	}
	var series [][]int
	rule := StopRule(repo)
	switch {
	case rule != nil && rule.Kind == StopVersions:
		series = versionStops(repo, cur, dst)
	case rule != nil || oneMajor:
		if dst.Nums[0] == cur.Nums[0] {
			return nil
		}
		own := []int{cur.Nums[0]}
		if last := latestOf(own, cur, dst, tags); last.Raw != "" && Compare(last, cur) > 0 && !covers(cur, last) {
			series = append(series, own)
		}
		for m := cur.Nums[0] + 1; m < dst.Nums[0]; m++ {
			series = append(series, []int{m})
		}
	}
	if len(series) == 0 {
		return nil
	}
	s := &upd.Stop{Target: to, Left: len(series) - 1}
	last := latestOf(series[0], cur, dst, tags)
	if last.Raw == "" {
		s.Missing = seriesName(series[0])
		s.Text = fmt.Sprintf("Version %s can't be reached in one go: it has to stop at %s first, and the registry has no such tag. Nothing is proposed.", to, s.Missing)
		return s
	}
	s.Tag = last.Raw
	if s.Left == 0 {
		s.Text = fmt.Sprintf("Version %s can't be reached in one go: %s goes first. It is the last stop before it.", to, s.Tag)
	} else {
		s.Text = fmt.Sprintf("Version %s can't be reached in one go: %s goes first. Stops left after it: %d.", to, s.Tag, s.Left)
	}
	return s
}

// versionStops lists the named stops after the series of cur and before dst's.
func versionStops(repo string, cur, dst Version) [][]int {
	var out [][]int
	add := func(major, minor int) {
		after := major > cur.Nums[0] || major == cur.Nums[0] && minor > cur.Nums[1]
		before := major < dst.Nums[0] || major == dst.Nums[0] && minor < dst.Nums[1]
		if after && before {
			out = append(out, []int{major, minor})
		}
	}
	for _, r := range stopRules {
		if !slices.Contains(r.images, lastPart(repo)) {
			continue
		}
		for _, s := range r.series {
			if v, ok := Parse(s); ok {
				add(v.Nums[0], v.Nums[1])
			}
		}
		for m := max(r.openFrom, cur.Nums[0]); m <= dst.Nums[0]; m++ {
			for _, minor := range r.every {
				add(m, minor)
			}
		}
	}
	return out
}

// latestOf returns the newest published tag of a series (17, or 17.5) that is
// written like the current one and is older than dst.
func latestOf(series []int, cur, dst Version, tags []string) Version {
	var best Version
next:
	for _, t := range tags {
		v, ok := Parse(t)
		if !ok || v.Family != cur.Family || v.Pre != "" || v.Parts < max(len(series), min(cur.Parts, 3)) || Compare(v, dst) >= 0 {
			continue
		}
		for i, n := range series {
			if v.Nums[i] != n {
				continue next
			}
		}
		if c := Compare(v, best); best.Raw == "" || c > 0 || c == 0 && writtenBetter(cur, v, best) {
			best = v
		}
	}
	return best
}

func seriesName(series []int) string {
	if len(series) == 1 {
		return fmt.Sprintf("%d.x", series[0])
	}
	return fmt.Sprintf("%d.%d.x", series[0], series[1])
}

// ImageVersion reads the version an image says it carries, for the tags that
// don't tell (latest, stable). "" when it doesn't say: a plain OCI version of
// two numbers is usually the one of the base image (GitLab's says 24.04).
func ImageVersion(repo string, mf upd.Manifest) string {
	env := strings.ToUpper(strings.NewReplacer("-", "_", ".", "_").Replace(lastPart(repo))) + "_VERSION"
	if v := mf.Env[env]; IsVersion(v) {
		return v
	}
	if v, ok := Parse(mf.Labels["org.opencontainers.image.version"]); ok && v.Parts >= 3 {
		return v.Raw
	}
	return ""
}
