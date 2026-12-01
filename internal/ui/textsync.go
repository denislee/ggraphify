package ui

import (
	"hash/maphash"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/diamondburned/gotk4/pkg/gtk/v4"
)

// textMark fingerprints the text a view last rendered, without holding it:
// its length plus copies of its first and last few bytes. A log view keeps one
// of these instead of the previous string, which for a job log is up to the
// ring buffer's 256 KiB pinned per open view.
type textMark struct {
	n          int
	head, tail string
	set        bool
}

// markEdge is how many bytes of each end a mark keeps.
const markEdge = 64

func markOf(s string) textMark {
	h := s
	if len(h) > markEdge {
		h = s[:markEdge]
	}
	t := s
	if len(t) > markEdge {
		t = s[len(s)-markEdge:]
	}
	return textMark{n: len(s), head: string([]byte(h)), tail: string([]byte(t)), set: true}
}

// appendDelta reports whether s is the previously rendered text plus a suffix,
// and returns that suffix. ok is false whenever an in-place append would not
// reproduce s exactly — nothing rendered yet, the text shrank (a carriage
// return erased a line, a buffer reset), the front moved (ring-buffer
// eviction, the "lines elided" note), the old end was rewritten, or the
// suffix would start inside a UTF-8 sequence — and the caller then falls back
// to a full SetText. A false negative only costs the old full redraw.
func appendDelta(m textMark, s string) (delta string, ok bool) {
	if !m.set || len(s) < m.n {
		return "", false
	}
	if len(m.head) > len(s) || s[:len(m.head)] != m.head {
		return "", false
	}
	if s[m.n-len(m.tail):m.n] != m.tail {
		return "", false
	}
	if m.n < len(s) && !utf8.RuneStart(s[m.n]) {
		return "", false
	}
	return s[m.n:], true
}

// textSync keeps a TextView's buffer equal to a string that grows by
// appending — or that is a sliding window over such a stream, as a log's
// Tail(n) or a ring buffer's String() are once their front starts moving.
// The new bytes are inserted at the end and, for a window, the lines that
// slid off the front are deleted from the start; anything else is a full
// redraw. The rendered content is always exactly s.
//
// It keeps a fingerprint per complete line of the last s rather than s
// itself, which for a job log would pin up to 256 KiB per open view.
type textSync struct {
	m     textMark
	lines []lineMark // the last s's complete lines, in order
	done  int        // bytes of the last s those lines cover
	seed  maphash.Seed
}

// lineMark is one line of a rendered text: its hash, and its length in bytes
// and in characters (a TextBuffer's offsets count characters).
type lineMark struct {
	h     uint64
	n     int
	runes int
}

// syncOp is what one update does to the buffer: a full redraw of text, or
// delete the first cut characters, insert head at the start and append text
// at the end. cutBytes is cut in bytes, for a caller that is not a TextBuffer.
type syncOp struct {
	full     bool
	text     string
	head     string
	cut      int
	cutBytes int
}

func (t *textSync) reset() { *t = textSync{seed: t.seed} }

func (t *textSync) update(buf *gtk.TextBuffer, s string) {
	op := t.plan(s)
	if op.full {
		buf.SetText(op.text)
		return
	}
	if op.cut > 0 {
		buf.Delete(buf.StartIter(), buf.IterAtOffset(op.cut))
	}
	if op.head != "" {
		buf.Insert(buf.StartIter(), op.head)
	}
	if op.text != "" {
		buf.Insert(buf.EndIter(), op.text)
	}
}

// plan works out the update that turns the last s into this one, and records
// this one as the last.
func (t *textSync) plan(s string) syncOp {
	if t.seed == (maphash.Seed{}) {
		t.seed = maphash.MakeSeed()
	}
	if delta, ok := appendDelta(t.m, s); ok {
		t.lines, t.done = t.appendLines(t.lines, s, t.done)
		t.m = markOf(s)
		return syncOp{text: delta}
	}
	op, ok := t.slide(s)
	if !ok {
		op = syncOp{full: true, text: s}
		t.lines, t.done = t.appendLines(t.lines[:0], s, 0)
	}
	t.m = markOf(s)
	return op
}

// slide matches s as the last s with whole lines gone off its front and new
// text on its end. One leading line of s may be new as well — the ring
// buffer's "… N earlier lines elided …" note, whose count moves on the same
// eviction. On a match t.lines holds s's lines.
func (t *textSync) slide(s string) (syncOp, bool) {
	old := t.lines
	// The last s has to have ended on a line boundary: a partial last line
	// may have been rewritten in place, which no line match can see.
	if !t.m.set || t.done != t.m.n || len(old) < 2 {
		return syncOp{}, false
	}
	cur, done := t.appendLines(nil, s, 0)
	for skip := 0; skip <= 1 && skip < len(cur); skip++ {
		for k := 1; k < len(old); k++ {
			keep := len(old) - k
			if skip+keep > len(cur) || !slices.Equal(old[k:], cur[skip:skip+keep]) {
				continue
			}
			p, headLen := 0, 0
			for i, l := range cur[:skip+keep] {
				if i < skip {
					headLen += l.n
				}
				p += l.n
			}
			// The fingerprints matched; the bytes around the seam must too.
			if len(t.m.tail) > p || s[p-len(t.m.tail):p] != t.m.tail {
				continue
			}
			op := syncOp{head: s[:headLen], text: s[p:]}
			for _, l := range old[:k] {
				op.cut += l.runes
				op.cutBytes += l.n
			}
			t.lines, t.done = cur, done
			return op, true
		}
	}
	return syncOp{}, false
}

// appendLines adds the complete lines of s from byte from onwards to lines,
// and returns them with the offset just past the last one.
func (t *textSync) appendLines(lines []lineMark, s string, from int) ([]lineMark, int) {
	for {
		i := strings.IndexByte(s[from:], '\n')
		if i < 0 {
			return lines, from
		}
		line := s[from : from+i+1]
		lines = append(lines, lineMark{h: maphash.String(t.seed, line), n: len(line), runes: utf8.RuneCountInString(line)})
		from += i + 1
	}
}
