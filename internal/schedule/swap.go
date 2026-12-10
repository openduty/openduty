package schedule

import (
	"sort"
	"time"
)

// Covers reports whether the user is on call for every moment of [start, end), according to
// the given shifts. Contiguous shifts (a rotation boundary, an override that starts where the
// layer shift stops) count as one; any gap means the answer is no. A swap hands over exactly
// the time the person is really on call, so a request to give away time they do not have is refused.
func Covers(segs []Segment, user string, start, end time.Time) bool {
	if !end.After(start) {
		return false
	}
	var mine []Segment
	for _, s := range segs {
		if s.UserID == user && s.End.After(start) && s.Start.Before(end) {
			mine = append(mine, s)
		}
	}
	sort.Slice(mine, func(i, j int) bool { return mine[i].Start.Before(mine[j].Start) })
	at := start
	for _, s := range mine {
		if s.Start.After(at) {
			return false // a gap
		}
		if s.End.After(at) {
			at = s.End
		}
		if !at.Before(end) {
			return true
		}
	}
	return !at.Before(end)
}
