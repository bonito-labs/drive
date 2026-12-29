package merge

import (
	"math"
	"slices"
)

// maxCells bounds the work of one alignment.
const maxCells = 80 << 20

// align finds which elements of a are certainly still in b, and where. An
// element counts only if every shortest edit script from a to b keeps it at the
// same place, or if settle finds one. match[i] is an index into b, or -1.
func (j *job) align(a, b []int32) (match []int) {
	match = make([]int, len(a))
	often := map[int32][2]int32{}
	head, tail := j.anchors(a, b, often)
	for i := range head {
		match[i] = i
	}
	for i := range tail {
		match[len(a)-1-i] = len(b) - 1 - i
	}
	inner := j.closest(a[head:len(a)-tail], b[head:len(b)-tail], often)
	for i, at := range inner {
		if match[head+i] = at; at >= 0 {
			match[head+i] += head
		}
	}
	settle(match, a, b)
	return match
}

// settle places one block that is new or gone among equal elements, such as a
// paragraph between blank lines, as low as it can be. Git does the same.
func settle(match []int, a, b []int32) {
	for lo, from := 0, 0; lo <= len(a); lo++ {
		hi := lo
		for hi < len(a) && match[hi] < 0 {
			hi++
		}
		to := len(b)
		if hi < len(a) {
			to = match[hi]
		}
		short, same, rest := min(hi-lo, to-from), 0, 0
		for same < short && a[lo+same] == b[from+same] {
			same++
		}
		for rest < short-same && a[hi-1-rest] == b[to-1-rest] {
			rest++
		}
		if same+rest == short {
			for i := range same {
				match[lo+i] = from + i
			}
			for i := range rest {
				match[hi-1-i] = to - 1 - i
			}
		}
		lo, from = hi, to+1
	}
}

// anchors fills often with the counts in a and b and finds the ends that every
// shortest script keeps. An element of the common start that is nowhere else
// in a or b is kept by all of them, and then so is everything before it.
// The same holds for the end.
func (j *job) anchors(a, b []int32, often map[int32][2]int32) (head, tail int) {
	j.spend(4 * (len(a) + len(b)))
	for s, all := range [2][]int32{a, b} {
		for _, unit := range all {
			n := often[unit]
			n[s]++
			often[unit] = n
		}
	}
	once := func(unit int32) bool { return often[unit] == [2]int32{1, 1} }
	short := min(len(a), len(b))
	for i := 0; i < short && a[i] == b[i]; i++ {
		if once(a[i]) {
			head = i + 1
		}
	}
	for i := 0; i < short-head && a[len(a)-1-i] == b[len(b)-1-i]; i++ {
		if once(a[len(a)-1-i]) {
			tail = i + 1
		}
	}
	return head, tail
}

// If dropping elements absent from the other side leaves the same sequence,
// every shortest script must keep all of it, including repeats, in order.
func commonOrder(a, b []int32, often map[int32][2]int32, match []int) bool {
	for i, k := 0, 0; i < len(a) || k < len(b); {
		switch {
		case i < len(a) && k < len(b) && a[i] == b[k]:
			match[i] = k
			i++
			k++
		case i < len(a) && often[a[i]][1] == 0:
			match[i] = -1
			i++
		case k < len(b) && often[b[k]][0] == 0:
			k++
		default:
			return false
		}
	}
	return true
}

// closest finds the elements that every shortest script keeps at one place. For
// every pair of places it takes the length of a script up to there and from there.
func (j *job) closest(a, b []int32, often map[int32][2]int32) []int {
	n, m := len(a), len(b)
	match := make([]int, n)
	if n == 0 {
		return match
	}
	distance := j.distance(a, b, maxCells/(n+1)-1)
	// Every shortest script stays on the diagonals from -deleted to inserted.
	// Column c of row i is the place before a[i] and b[i+c-deleted].
	deleted := (distance - (m - n)) / 2
	width := distance + 1
	j.spend(5 * (n + 1) * width)
	// Charge the same work above so the size limit stays the same.
	if commonOrder(a, b, often, match) {
		return match
	}
	const far = math.MaxInt32 / 2
	columns := func(i int) (from, to int) { return max(0, deleted-i), min(width, m-i+deleted+1) }
	outside := func(row []int32, from, to int) {
		for c := range row {
			if c < from || c >= to {
				row[c] = far
			}
		}
	}
	forward := func(row, before []int32, i int) {
		from, to := columns(i)
		outside(row, from, to)
		last := int32(far)
		for c := from; c < to; c++ {
			at := i + c - deleted
			if at > 0 && a[i-1] == b[at-1] {
				last = before[c]
			} else if last++; c+1 < width {
				last = min(last, before[c+1]+1)
			}
			row[c] = last
		}
	}
	// Only every step-th row is kept. The rows after it are made again when they
	// are needed, which takes far less memory.
	step := int(math.Sqrt(float64(n))) + 1
	kept := make([]int32, (n/step+1)*width)
	block := make([]int32, step*width)
	in := func(rows []int32, i int) []int32 { return rows[i*width:][:width] }
	for c := range width {
		if kept[c] = far; c >= deleted && c-deleted <= m {
			kept[c] = int32(c - deleted)
		}
	}
	before := in(kept, 0)
	for i := 1; i <= n; i++ {
		row := in(block, i%step)
		if i%step == 0 {
			row = in(kept, i/step)
		}
		forward(row, before, i)
		before = row
	}
	made := -1 // the kept row that block starts with
	row, below := make([]int32, width), make([]int32, width)
	outside(row, 0, 0)
	for c := range width {
		if at := n + c - deleted; at >= 0 && at <= m {
			row[c] = int32(m - at)
		}
	}
	for i := n - 1; i >= 0; i-- {
		if i/step != made {
			made = i / step
			copy(block, in(kept, made))
			for k := 1; k < step && made*step+k < n; k++ {
				forward(in(block, k), in(block, k-1), made*step+k)
			}
		}
		// Here row still is about the places before a[i+1].
		match[i] = -1
		ways := 0
		for c, before := range in(block, i%step) {
			if at := i + c - deleted; at >= 0 && at < m && a[i] == b[at] && int(before+row[c]) == distance {
				match[i] = at
				ways++
			}
			if c > 0 && int(before+row[c-1])+1 == distance {
				ways++
			}
		}
		if ways != 1 {
			match[i] = -1
		}
		row, below = below, row
		from, to := columns(i)
		outside(row, from, to)
		last := int32(far)
		for c := to - 1; c >= from; c-- {
			at := i + c - deleted
			if at < m && a[i] == b[at] {
				last = below[c]
			} else if last++; c > 0 {
				last = min(last, below[c-1]+1)
			}
			row[c] = last
		}
	}
	return match
}

// distance counts the insertions and deletions between a and b.
func (j *job) distance(a, b []int32, limit int) int {
	for len(a) > 0 && len(b) > 0 && a[0] == b[0] {
		a, b = a[1:], b[1:]
	}
	for len(a) > 0 && len(b) > 0 && a[len(a)-1] == b[len(b)-1] {
		a, b = a[:len(a)-1], b[:len(b)-1]
	}
	n, m := len(a), len(b)
	if n == 0 || m == 0 {
		if n+m > limit {
			panic(tooMuch{})
		}
		return n + m
	}
	limit = min(limit, n+m)
	reach := slices.Repeat([]int32{-1}, 2*max(0, limit)+3)
	mid := max(0, limit) + 1
	reach[mid+1] = 0
	for d := 0; d <= limit; d++ {
		// Diagonals below -m and above n lie outside.
		low, high := -d, d
		if d > m {
			low = (d-m)&1 - m
		}
		if d > n {
			high = n - (d-n)&1
		}
		j.spend(3 * ((high-low)/2 + 1))
		for k := low; k <= high; k += 2 {
			var i int
			if k == -d || k != d && reach[mid+k-1] < reach[mid+k+1] {
				i = int(reach[mid+k+1])
			} else {
				i = int(reach[mid+k-1]) + 1
			}
			for i < n && i-k < m && a[i] == b[i-k] {
				i++
				j.left--
			}
			reach[mid+k] = int32(i)
			if i >= n && i-k >= m {
				return d
			}
		}
	}
	panic(tooMuch{})
}
