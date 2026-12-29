package proxy

import (
	"errors"
	"fmt"
	"io"
	"net/url"
	"regexp"
	"regexp/syntax"
	"slices"
	"strings"
	"unicode"
)

// maxHeld bounds the bytes withheld while they may still become a match. An
// encoded key is far shorter unless an escape is padded without limit. Such a
// match loses its start to the caller, but is still cut off before its end.
const maxHeld = 16 << 10

var errKeyFound = errors.New("service key in response body")

// keyMatcher finds what keyPattern describes, one table lookup per byte. Unlike
// regexp, it can stop and resume anywhere, so a match may span reads. It is
// read-only after construction.
type keyMatcher struct {
	next [][256]uint32 // state, input byte -> state
}

const (
	idle    = 0 // no match has begun
	matched = 1
)

func newKeyMatcher(key string) *keyMatcher {
	if key == "" {
		return &keyMatcher{next: make([][256]uint32, 1)} // Stays idle.
	}
	re, err := syntax.Parse(keyPattern(key), syntax.Perl)
	if err != nil {
		panic(err)
	}
	prog, err := syntax.Compile(re.Simplify())
	if err != nil {
		panic(err)
	}

	// closure adds pc and what it reaches without input. A match can begin at
	// any byte, so the start closure belongs to every state and is left out.
	var start map[uint32]bool
	var closure func(set map[uint32]bool, pc uint32)
	closure = func(set map[uint32]bool, pc uint32) {
		if set[pc] || start[pc] {
			return
		}
		set[pc] = true
		switch in := &prog.Inst[pc]; in.Op {
		case syntax.InstAlt, syntax.InstAltMatch:
			closure(set, in.Out)
			closure(set, in.Arg)
		case syntax.InstCapture, syntax.InstNop:
			closure(set, in.Out)
		}
	}
	accepts := make([][]byte, len(prog.Inst)) // bytes each instruction consumes
	for pc := range prog.Inst {
		in := &prog.Inst[pc]
		if in.Op != syntax.InstRune && in.Op != syntax.InstRune1 {
			continue
		}
		for b := range 256 {
			if in.MatchRune(rune(b)) {
				accepts[pc] = append(accepts[pc], byte(b))
			}
		}
	}
	// moves collects, per input byte, the instructions that follow those in set.
	moves := func(set map[uint32]bool) map[byte][]uint32 {
		to := map[byte][]uint32{}
		for pc := range set {
			for _, b := range accepts[pc] {
				to[b] = append(to[b], prog.Inst[pc].Out)
			}
		}
		return to
	}
	first := map[uint32]bool{}
	closure(first, uint32(prog.Start))
	start = first
	fromStart := moves(start)

	// Subset construction. Each entry of sets is a state's instruction set.
	m := &keyMatcher{next: make([][256]uint32, 2)}
	sets := []map[uint32]bool{{}, {}}
	ids := map[string]uint32{"[]": idle}
	target := func(outs []uint32) uint32 {
		set := map[uint32]bool{}
		for _, pc := range outs {
			closure(set, pc)
		}
		pcs := make([]uint32, 0, len(set))
		for pc := range set {
			if prog.Inst[pc].Op == syntax.InstMatch {
				return matched
			}
			pcs = append(pcs, pc)
		}
		slices.Sort(pcs)
		name := fmt.Sprint(pcs)
		id, ok := ids[name]
		if !ok {
			id = uint32(len(sets))
			ids[name] = id
			sets = append(sets, set)
			m.next = append(m.next, [256]uint32{})
		}
		return id
	}
	for b, outs := range fromStart {
		id := target(outs)
		m.next[idle][b] = id
	}
	for id := matched + 1; id < len(sets); id++ {
		m.next[id] = m.next[idle]
		for b, outs := range moves(sets[id]) {
			to := target(append(outs, fromStart[b]...))
			m.next[id][b] = to
		}
	}
	return m
}

// scan continues from state through p. It stops at a match, and otherwise also
// returns the length of the part of p that no pending match includes.
func (m *keyMatcher) scan(state uint32, p []byte) (next uint32, clear int) {
	for i, b := range p {
		state = m.next[state][b]
		if state == idle {
			clear = i + 1
		} else if state == matched {
			break
		}
	}
	return state, clear
}

func (m *keyMatcher) contains(s string) bool {
	state, _ := m.scan(idle, []byte(s))
	return state == matched
}

// copyUnmatched copies src to dst like io.Copy, but returns errKeyFound instead
// of completing a match. Bytes that may begin one wait for the next read.
func (m *keyMatcher) copyUnmatched(dst io.Writer, src io.Reader) error {
	buf := make([]byte, 2*maxHeld)
	held, state := 0, uint32(idle)
	for {
		n, readErr := src.Read(buf[held:])
		end := held + n
		var clear int
		state, clear = m.scan(state, buf[held:end])
		if state == matched {
			return errKeyFound
		}
		if clear > 0 {
			clear += held
		}
		clear = max(clear, end-maxHeld)
		if errors.Is(readErr, io.EOF) {
			clear = end
		}
		if clear > 0 { // Even an empty write would commit the status.
			if _, err := dst.Write(buf[:clear]); err != nil {
				return err
			}
		}
		if errors.Is(readErr, io.EOF) {
			return nil
		}
		if readErr != nil {
			return readErr
		}
		held = copy(buf, buf[clear:end])
	}
}

// keyPattern matches key with each character written literally or in an
// equivalent encoded form, so partial and mixed encodings match as well. Its
// characters stand for bytes: one outside ASCII is written as its UTF-8 bytes.
func keyPattern(key string) string {
	var b strings.Builder
	for _, r := range key {
		b.WriteString(encodedForms(r, 2))
	}
	return b.String() + "|" + regexp.QuoteMeta(url.QueryEscape(key))
}

var namedReferences = map[rune]string{'&': "amp", '%': "percnt", '\\': "bsol", '+': "plus", '/': "sol", '=': "equals"}

// encodedForms returns a pattern for r as is, percent-encoded, backslash-escaped
// or as a character reference. The character that starts an escape may itself be
// encoded, up to depth layers in total. Only escapes ignore case, never r itself.
func encodedForms(r rune, depth int) string {
	literal := regexp.QuoteMeta(bytesAsRunes(string(r)))
	if depth == 0 {
		return literal
	}
	percent, backslash, amp := encodedForms('%', depth-1), encodedForms('\\', depth-1), encodedForms('&', depth-1)
	forms := []string{
		literal,
		fmt.Sprintf(`%s(?i:(?:u00)?%02x)`, percent, r),
		fmt.Sprintf(`%s+(?i:(?:u00|x)%02x)`, backslash, r),
		fmt.Sprintf(`%s#(?i:0*%d|x0*%x);`, amp, r, r),
	}
	if !unicode.IsLetter(r) && !unicode.IsDigit(r) {
		forms = append(forms, backslash+"+"+literal) // Before a letter or digit, a backslash means something else.
	}
	if name, ok := namedReferences[r]; ok {
		forms = append(forms, amp+name+";")
	}
	if r == ' ' {
		forms = append(forms, `\+`) // As in a query string.
	}
	return "(?:" + strings.Join(forms, "|") + ")"
}

func bytesAsRunes(s string) string {
	runes := make([]rune, len(s))
	for i := range len(s) {
		runes[i] = rune(s[i])
	}
	return string(runes)
}
