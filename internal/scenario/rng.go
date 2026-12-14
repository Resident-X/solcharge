package scenario

// rng is the package's own integer random sequence (splitmix64): self-contained
// and fixed in order, so a seed gives the same draws on every platform and
// toolchain. It uses unsigned integer arithmetic only.
type rng struct{ s uint64 }

func (r *rng) next() uint64 {
	r.s += 0x9e3779b97f4a7c15
	z := r.s
	z = (z ^ (z >> 30)) * 0xbf58476d1ce4e5b9
	z = (z ^ (z >> 27)) * 0x94d049bb133111eb
	return z ^ (z >> 31)
}

// between is an integer in [lo, hi].
func (r *rng) between(lo, hi int) int {
	if hi <= lo {
		return lo
	}
	return lo + int(r.next()%uint64(hi-lo+1))
}

// differing is between(lo, hi) drawn again until it differs from every value
// in not, so that successive events are never equal in a measure. It gives up
// after a bounded number of draws and then steps off the clash, so the
// sequence of draws stays fixed whatever the range.
func (r *rng) differing(lo, hi int, not ...int) int {
	v := r.between(lo, hi)
	for i := 0; i < 8 && contains(not, v); i++ {
		v = r.between(lo, hi)
	}
	for contains(not, v) {
		v++
	}
	return v
}

func contains(xs []int, v int) bool {
	for _, x := range xs {
		if x == v {
			return true
		}
	}
	return false
}
