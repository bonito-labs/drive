package search

import (
	"bytes"
	"encoding/binary"
	"regexp/syntax"
	"slices"
	"unicode/utf8"
)

// dfa tells which lines the program matches, one table lookup for each byte of
// most text, built as the text asks for it. One goroutine uses it.
type dfa struct {
	prog     *syntax.Prog
	anchored bool // nothing starts past the start of a line

	states []dfaState
	ids    map[string]uint32
	next   []uint32          // by state<<8 | ASCII byte; 0 when not yet known
	other  map[uint64]uint32 // by state<<32 | rune, past ASCII

	seen        []uint32 // the step at which each instruction was last reached
	step        uint32
	stack, list []uint32
	key         []byte
}

// A state is the instructions that wait for the next character and what the
// last one was, which is all that ^, $ and \b look at.
type dfaState struct {
	pcs    []uint32
	before rune // -1 at the start of a line, else 'a' for a word character or ' '
}

const (
	noState    = iota // not yet known, or the automaton is full
	matched           // a match ended
	startState        // at the start of a line

	// Most patterns need under 40 states and .{100,} needs 203. A thousand take
	// 1 MiB for each worker, and past that the regular expression reads the lines.
	maxStates = 1000
	// With 20,000 characters in use, keeping 4,096 ran at 60 MB/s and keeping
	// all at 145. Chinese text needs fewer than this, at under 1 MiB a worker.
	maxOther = 1 << 15
)

func newDFA(prog *syntax.Prog) *dfa {
	d := &dfa{
		prog: prog, anchored: prog.StartCond()&(syntax.EmptyBeginText|syntax.EmptyBeginLine) != 0,
		ids: map[string]uint32{}, other: map[uint64]uint32{}, seen: make([]uint32, len(prog.Inst)),
	}
	d.states = make([]dfaState, startState, 16)
	d.next = make([]uint32, startState<<8)
	d.state(nil, -1)
	return d
}

func (d *dfa) state(pcs []uint32, before rune) uint32 {
	d.key = append(d.key[:0], byte(before))
	for _, pc := range pcs {
		d.key = binary.LittleEndian.AppendUint32(d.key, pc)
	}
	if id, ok := d.ids[string(d.key)]; ok {
		return id
	}
	if len(d.states) >= maxStates {
		return noState
	}
	id := uint32(len(d.states))
	d.ids[string(d.key)] = id
	d.states = append(d.states, dfaState{slices.Clone(pcs), before})
	d.next = append(d.next, make([]uint32, 256)...)
	return id
}

// closure follows all that consumes nothing from the waiting instructions, and
// from the start, as a match may begin anywhere. It returns those that consume
// a character and reports whether a match has ended.
func (d *dfa) closure(s dfaState, after rune) ([]uint32, bool) {
	holds := syntax.EmptyOpContext(s.before, after)
	d.step++
	d.stack = append(append(d.stack[:0], uint32(d.prog.Start)), s.pcs...)
	d.list = d.list[:0]
	for len(d.stack) > 0 {
		pc := d.stack[len(d.stack)-1]
		d.stack = d.stack[:len(d.stack)-1]
		if d.seen[pc] == d.step {
			continue
		}
		d.seen[pc] = d.step
		switch in := &d.prog.Inst[pc]; in.Op {
		case syntax.InstAlt, syntax.InstAltMatch:
			d.stack = append(d.stack, in.Out, in.Arg)
		case syntax.InstCapture, syntax.InstNop:
			d.stack = append(d.stack, in.Out)
		case syntax.InstEmptyWidth:
			if syntax.EmptyOp(in.Arg)&^holds == 0 {
				d.stack = append(d.stack, in.Out)
			}
		case syntax.InstMatch:
			return nil, true
		case syntax.InstRune, syntax.InstRune1, syntax.InstRuneAny, syntax.InstRuneAnyNotNL:
			d.list = append(d.list, pc)
		}
	}
	return d.list, false
}

// advance returns the state after r, or noState when there is no room for it.
func (d *dfa) advance(from uint32, r rune) uint32 {
	list, done := d.closure(d.states[from], r)
	if done {
		return matched
	}
	n := 0
	for _, pc := range list {
		in := &d.prog.Inst[pc]
		var ok bool
		switch in.Op {
		case syntax.InstRuneAny:
			ok = true
		case syntax.InstRuneAnyNotNL:
			ok = r != '\n'
		default:
			ok = in.MatchRune(r)
		}
		if ok {
			list[n] = in.Out
			n++
		}
	}
	slices.Sort(list[:n])
	before := ' '
	if syntax.IsWordChar(r) {
		before = 'a'
	}
	return d.state(slices.Compact(list[:n]), before)
}

func (d *dfa) endMatches(s uint32) bool {
	_, done := d.closure(d.states[s], -1)
	return done
}

// find returns the start of the first line at or after from, itself the start of
// a line, that holds a match, or -1. Lines end as scan ends them: before "\n" or
// "\r\n", and a last "\r" is not part of the line. ok is false when the pattern
// needs more states than are kept.
func (d *dfa) find(text []byte, from int) (at int, ok bool) {
	s, line := uint32(startState), from
	for i := from; i < len(text); {
		c := text[i]
		if n := d.next[int(s)<<8|int(c)]; n > matched {
			s = n
			i++
			continue
		} else if n == matched {
			return line, true
		}
		if c == '\n' || c == '\r' && (i+1 == len(text) || text[i+1] == '\n') {
			if d.endMatches(s) {
				return line, true
			}
			if c == '\r' {
				i++
			}
			i++
			s, line = startState, i
			continue
		}
		if state := d.states[s]; d.anchored && len(state.pcs) == 0 && state.before >= 0 {
			// Nothing can match before the next line.
			end := bytes.IndexByte(text[i:], '\n')
			if end < 0 {
				return -1, true
			}
			i += end + 1
			s, line = startState, i
			continue
		}
		var n uint32
		size := 1
		if c < utf8.RuneSelf {
			if n = d.advance(s, rune(c)); n != noState && c != '\r' {
				d.next[int(s)<<8|int(c)] = n
			}
		} else {
			var r rune
			r, size = utf8.DecodeRune(text[i:])
			key := uint64(s)<<32 | uint64(r)
			if n = d.other[key]; n == noState {
				if n = d.advance(s, r); n != noState && len(d.other) < maxOther {
					d.other[key] = n
				}
			}
		}
		switch n {
		case noState:
			return 0, false
		case matched:
			return line, true
		}
		s = n
		i += size
	}
	if line < len(text) && d.endMatches(s) {
		return line, true
	}
	return -1, true
}
