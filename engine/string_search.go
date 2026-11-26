package engine

// Linear-time UTF-16 string search (indexOf, includes, lastIndexOf).
//
// Both forward and backward search start with a fast direct scan over the
// code units (optimised for short needles and typical text where mismatches
// happen immediately) and hand over to the O(n+m), O(1)-space Two-Way
// algorithm (Crochemore & Perrin, 1991) once partial-match work exceeds a
// small constant threshold, avoiding quadratic O(n*m) worst-case blowups.

const twoWayHandoverThreshold = 64

// indexUnits returns the first index of ndl in hay, or -1 if absent.
// Caller ensures len(ndl) > 0 and len(ndl) <= len(hay).
func indexUnits(hay, ndl []uint16) int {
	m := len(ndl)
	first := ndl[0]
	if m == 1 {
		for i, c := range hay {
			if c == first {
				return i
			}
		}
		return -1
	}
	last := ndl[m-1]
	limit := len(hay) - m
	fails := 0
	for i := 0; i <= limit; i++ {
		if hay[i] != first {
			continue
		}
		if hay[i+m-1] != last {
			fails++
			if fails >= twoWayHandoverThreshold {
				if idx := twoWayIndex(hay[i+1:], ndl); idx >= 0 {
					return i + 1 + idx
				}
				return -1
			}
			continue
		}
		j := 1
		for j < m-1 && hay[i+j] == ndl[j] {
			j++
		}
		if j == m-1 {
			return i
		}
		fails += j
		if fails >= twoWayHandoverThreshold {
			if idx := twoWayIndex(hay[i+1:], ndl); idx >= 0 {
				return i + 1 + idx
			}
			return -1
		}
	}
	return -1
}

// indexUnitsASCII returns the first index of the ASCII needle ndl in hay,
// or -1 if absent. Caller ensures len(ndl) > 0 and len(ndl) <= len(hay).
func indexUnitsASCII(hay []uint16, ndl string) int {
	m := len(ndl)
	first := uint16(ndl[0])
	if m == 1 {
		for i, c := range hay {
			if c == first {
				return i
			}
		}
		return -1
	}
	last := uint16(ndl[m-1])
	limit := len(hay) - m
	fails := 0
	for i := 0; i <= limit; i++ {
		if hay[i] != first {
			continue
		}
		if hay[i+m-1] != last {
			fails++
			if fails >= twoWayHandoverThreshold {
				if idx := twoWayIndexASCII(hay[i+1:], ndl); idx >= 0 {
					return i + 1 + idx
				}
				return -1
			}
			continue
		}
		j := 1
		for j < m-1 && hay[i+j] == uint16(ndl[j]) {
			j++
		}
		if j == m-1 {
			return i
		}
		fails += j
		if fails >= twoWayHandoverThreshold {
			if idx := twoWayIndexASCII(hay[i+1:], ndl); idx >= 0 {
				return i + 1 + idx
			}
			return -1
		}
	}
	return -1
}

// lastIndexUnits returns the last index of ndl in hay, or -1 if absent.
// Caller ensures len(ndl) > 0 and len(ndl) <= len(hay).
func lastIndexUnits(hay, ndl []uint16) int {
	m := len(ndl)
	first := ndl[0]
	if m == 1 {
		for i := len(hay) - 1; i >= 0; i-- {
			if hay[i] == first {
				return i
			}
		}
		return -1
	}
	last := ndl[m-1]
	fails := 0
	for i := len(hay) - m; i >= 0; i-- {
		if hay[i+m-1] != last {
			continue
		}
		if hay[i] != first {
			fails++
			if fails >= twoWayHandoverThreshold {
				return twoWayLastIndex(hay[:i+m-1], ndl)
			}
			continue
		}
		j := 1
		for j < m-1 && hay[i+j] == ndl[j] {
			j++
		}
		if j == m-1 {
			return i
		}
		fails += j
		if fails >= twoWayHandoverThreshold {
			return twoWayLastIndex(hay[:i+m-1], ndl)
		}
	}
	return -1
}

// lastIndexUnitsASCII returns the last index of the ASCII needle ndl in hay,
// or -1 if absent. Caller ensures len(ndl) > 0 and len(ndl) <= len(hay).
func lastIndexUnitsASCII(hay []uint16, ndl string) int {
	m := len(ndl)
	first := uint16(ndl[0])
	if m == 1 {
		for i := len(hay) - 1; i >= 0; i-- {
			if hay[i] == first {
				return i
			}
		}
		return -1
	}
	last := uint16(ndl[m-1])
	fails := 0
	for i := len(hay) - m; i >= 0; i-- {
		if hay[i+m-1] != last {
			continue
		}
		if hay[i] != first {
			fails++
			if fails >= twoWayHandoverThreshold {
				return twoWayLastIndexASCII(hay[:i+m-1], ndl)
			}
			continue
		}
		j := 1
		for j < m-1 && hay[i+j] == uint16(ndl[j]) {
			j++
		}
		if j == m-1 {
			return i
		}
		fails += j
		if fails >= twoWayHandoverThreshold {
			return twoWayLastIndexASCII(hay[:i+m-1], ndl)
		}
	}
	return -1
}

// --- Two-Way algorithm (Crochemore & Perrin, 1991) -------------------------------------

// maximalSuffixUnits computes the maximal suffix of p under normal (<,
// reverse=false) or reversed (>, reverse=true) code-unit order. It returns
// (split, period) where p[split:] is the maximal suffix and period is its
// minimal period (0 <= split < len(p), 1 <= period <= len(p)-split).
func maximalSuffixUnits(p []uint16, reverse bool) (split, period int) {
	m := len(p)
	ms := -1
	j := 0
	k := 1
	per := 1
	for j+k < m {
		a := p[j+k]
		b := p[ms+k]
		if a == b {
			if k == per {
				j += per
				k = 1
			} else {
				k++
			}
		} else if (!reverse && a < b) || (reverse && a > b) {
			j += k
			k = 1
			per = j - ms
		} else {
			ms = j
			j = ms + 1
			k = 1
			per = 1
		}
	}
	return ms + 1, per
}

func criticalFactorUnits(p []uint16) (split, period int) {
	s1, p1 := maximalSuffixUnits(p, false)
	s2, p2 := maximalSuffixUnits(p, true)
	if s2 > s1 {
		return s2, p2
	}
	return s1, p1
}

func unitsPrefixPeriodic(p []uint16, split, period int) bool {
	if split > period {
		return false
	}
	for i := range split {
		if p[i] != p[period+i] {
			return false
		}
	}
	return true
}

func twoWayIndex(hay, ndl []uint16) int {
	n, m := len(hay), len(ndl)
	if m > n {
		return -1
	}
	split, period := criticalFactorUnits(ndl)
	if unitsPrefixPeriodic(ndl, split, period) {
		pos := 0
		memory := 0
		for pos <= n-m {
			i := max(split, memory)
			for i < m && ndl[i] == hay[pos+i] {
				i++
			}
			if i < m {
				pos += i - split + 1
				memory = 0
				continue
			}
			j := split - 1
			for j >= memory && ndl[j] == hay[pos+j] {
				j--
			}
			if j < memory {
				return pos
			}
			pos += period
			memory = m - period
		}
		return -1
	}
	period = max(split, m-split) + 1
	pos := 0
	for pos <= n-m {
		i := split
		for i < m && ndl[i] == hay[pos+i] {
			i++
		}
		if i < m {
			pos += i - split + 1
			continue
		}
		j := split - 1
		for j >= 0 && ndl[j] == hay[pos+j] {
			j--
		}
		if j < 0 {
			return pos
		}
		pos += period
	}
	return -1
}

// maximalPrefixUnits is maximalSuffixUnits on the reverse of p.
func maximalPrefixUnits(p []uint16, reverse bool) (rsplit, period int) {
	m := len(p)
	ms := -1
	j := 0
	k := 1
	per := 1
	for j+k < m {
		a := p[m-1-(j+k)]
		b := p[m-1-(ms+k)]
		if a == b {
			if k == per {
				j += per
				k = 1
			} else {
				k++
			}
		} else if (!reverse && a < b) || (reverse && a > b) {
			j += k
			k = 1
			per = j - ms
		} else {
			ms = j
			j = ms + 1
			k = 1
			per = 1
		}
	}
	return ms + 1, per
}

func criticalFactorUnitsRev(p []uint16) (rsplit, period int) {
	s1, p1 := maximalPrefixUnits(p, false)
	s2, p2 := maximalPrefixUnits(p, true)
	if s2 > s1 {
		return s2, p2
	}
	return s1, p1
}

func unitsSuffixPeriodic(p []uint16, rsplit, period int) bool {
	if rsplit > period {
		return false
	}
	m := len(p)
	for i := range rsplit {
		if p[m-1-i] != p[m-1-(period+i)] {
			return false
		}
	}
	return true
}

func twoWayLastIndex(hay, ndl []uint16) int {
	n, m := len(hay), len(ndl)
	if m > n {
		return -1
	}
	rsplit, period := criticalFactorUnitsRev(ndl)
	if unitsSuffixPeriodic(ndl, rsplit, period) {
		rpos := 0
		memory := 0
		for rpos <= n-m {
			i := max(rsplit, memory)
			for i < m && ndl[m-1-i] == hay[n-1-(rpos+i)] {
				i++
			}
			if i < m {
				rpos += i - rsplit + 1
				memory = 0
				continue
			}
			j := rsplit - 1
			for j >= memory && ndl[m-1-j] == hay[n-1-(rpos+j)] {
				j--
			}
			if j < memory {
				return n - m - rpos
			}
			rpos += period
			memory = m - period
		}
		return -1
	}
	period = max(rsplit, m-rsplit) + 1
	rpos := 0
	for rpos <= n-m {
		i := rsplit
		for i < m && ndl[m-1-i] == hay[n-1-(rpos+i)] {
			i++
		}
		if i < m {
			rpos += i - rsplit + 1
			continue
		}
		j := rsplit - 1
		for j >= 0 && ndl[m-1-j] == hay[n-1-(rpos+j)] {
			j--
		}
		if j < 0 {
			return n - m - rpos
		}
		rpos += period
	}
	return -1
}

// --- Two-Way for ASCII needle inside UTF-16 haystack (zero allocation) -----------------

func maximalSuffixASCII(p string, reverse bool) (split, period int) {
	m := len(p)
	ms := -1
	j := 0
	k := 1
	per := 1
	for j+k < m {
		a := p[j+k]
		b := p[ms+k]
		if a == b {
			if k == per {
				j += per
				k = 1
			} else {
				k++
			}
		} else if (!reverse && a < b) || (reverse && a > b) {
			j += k
			k = 1
			per = j - ms
		} else {
			ms = j
			j = ms + 1
			k = 1
			per = 1
		}
	}
	return ms + 1, per
}

func twoWayIndexASCII(hay []uint16, ndl string) int {
	n, m := len(hay), len(ndl)
	if m > n {
		return -1
	}
	split, period := maximalSuffixASCII(ndl, false)
	if s2, p2 := maximalSuffixASCII(ndl, true); s2 > split {
		split, period = s2, p2
	}
	if split <= period && ndl[:split] == ndl[period:period+split] {
		pos := 0
		memory := 0
		for pos <= n-m {
			i := max(split, memory)
			for i < m && uint16(ndl[i]) == hay[pos+i] {
				i++
			}
			if i < m {
				pos += i - split + 1
				memory = 0
				continue
			}
			j := split - 1
			for j >= memory && uint16(ndl[j]) == hay[pos+j] {
				j--
			}
			if j < memory {
				return pos
			}
			pos += period
			memory = m - period
		}
		return -1
	}
	period = max(split, m-split) + 1
	pos := 0
	for pos <= n-m {
		i := split
		for i < m && uint16(ndl[i]) == hay[pos+i] {
			i++
		}
		if i < m {
			pos += i - split + 1
			continue
		}
		j := split - 1
		for j >= 0 && uint16(ndl[j]) == hay[pos+j] {
			j--
		}
		if j < 0 {
			return pos
		}
		pos += period
	}
	return -1
}

func maximalPrefixASCII(p string, reverse bool) (rsplit, period int) {
	m := len(p)
	ms := -1
	j := 0
	k := 1
	per := 1
	for j+k < m {
		a := p[m-1-(j+k)]
		b := p[m-1-(ms+k)]
		if a == b {
			if k == per {
				j += per
				k = 1
			} else {
				k++
			}
		} else if (!reverse && a < b) || (reverse && a > b) {
			j += k
			k = 1
			per = j - ms
		} else {
			ms = j
			j = ms + 1
			k = 1
			per = 1
		}
	}
	return ms + 1, per
}

func twoWayLastIndexASCII(hay []uint16, ndl string) int {
	n, m := len(hay), len(ndl)
	if m > n {
		return -1
	}
	rsplit, period := maximalPrefixASCII(ndl, false)
	if s2, p2 := maximalPrefixASCII(ndl, true); s2 > rsplit {
		rsplit, period = s2, p2
	}
	if rsplit <= period && ndl[m-rsplit:] == ndl[m-period-rsplit:m-period] {
		rpos := 0
		memory := 0
		for rpos <= n-m {
			i := max(rsplit, memory)
			for i < m && uint16(ndl[m-1-i]) == hay[n-1-(rpos+i)] {
				i++
			}
			if i < m {
				rpos += i - rsplit + 1
				memory = 0
				continue
			}
			j := rsplit - 1
			for j >= memory && uint16(ndl[m-1-j]) == hay[n-1-(rpos+j)] {
				j--
			}
			if j < memory {
				return n - m - rpos
			}
			rpos += period
			memory = m - period
		}
		return -1
	}
	period = max(rsplit, m-rsplit) + 1
	rpos := 0
	for rpos <= n-m {
		i := rsplit
		for i < m && uint16(ndl[m-1-i]) == hay[n-1-(rpos+i)] {
			i++
		}
		if i < m {
			rpos += i - rsplit + 1
			continue
		}
		j := rsplit - 1
		for j >= 0 && uint16(ndl[m-1-j]) == hay[n-1-(rpos+j)] {
			j--
		}
		if j < 0 {
			return n - m - rpos
		}
		rpos += period
	}
	return -1
}
