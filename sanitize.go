package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"unicode"
)

// cleanText makes text from GitHub safe to show on one line: line breaks,
// tabs and other whitespace controls become spaces, and any other control,
// bidirectional or zero-width character becomes U+FFFD. Replacing rather than
// dropping them keeps a name with one distinct from a name without.
func cleanText(s string) string {
	return strings.Map(func(r rune) rune {
		switch {
		case !special(r):
			return r
		case unicode.IsSpace(r):
			return ' '
		}
		return unicode.ReplacementChar
	}, s)
}

// cleanLines is cleanText for multi-line text: it keeps newlines.
func cleanLines(s string) string {
	lines := strings.Split(s, "\n")
	for i, l := range lines {
		lines[i] = cleanText(l)
	}
	return strings.Join(lines, "\n")
}

// special reports whether r is a control (C0, DEL, C1), line separator,
// bidirectional or zero-width character. The zero-width joiner is not: emoji
// such as 👩‍💻 are built with it.
func special(r rune) bool {
	switch {
	case unicode.IsControl(r), unicode.Is(unicode.Bidi_Control, r):
		return true
	case r == '\u200d':
		return false
	}
	return r == '\u00ad' || r == '\u180e' || r >= '\u200b' && r <= '\u200f' ||
		r == '\u2028' || r == '\u2029' || r >= '\u2060' && r <= '\u206f' || r == '\ufeff'
}

// clean cleans everything shown of s. The branch and URLs stay as they are,
// as they are used to reach GitHub; the branch is cleaned where it is drawn.
func (s *RepoStatus) clean() {
	s.SHA = cleanText(s.SHA)
	for i, e := range s.Errors {
		s.Errors[i] = cleanText(e)
	}
	for i := range s.Checks {
		c := &s.Checks[i]
		c.Name, c.Status, c.Conclusion = cleanText(c.Name), cleanText(c.Status), cleanText(c.Conclusion)
		c.HeadSHA = cleanText(c.HeadSHA) // compared with SHA
	}
}

// clean cleans everything shown of w.
func (w *Wrapped) clean() {
	w.Login, w.Name = cleanText(w.Login), cleanText(w.Name)
	for i := range w.Repos {
		r := &w.Repos[i]
		r.Name, r.Language = cleanText(r.Name), cleanText(r.Language)
	}
	for i := range w.Languages {
		w.Languages[i].Name = cleanText(w.Languages[i].Name)
	}
	if p := w.BiggestPR; p != nil {
		p.Title, p.URL, p.Repo = cleanText(p.Title), cleanText(p.URL), cleanText(p.Repo)
	}
	for i, warn := range w.Warnings {
		w.Warnings[i] = cleanText(warn)
	}
}

// writeJSON prints v as indented JSON, with any special character still in it
// (in a branch or URL) as a \u escape, so the value stays complete.
func writeJSON(w io.Writer, v any) error {
	var enc, out bytes.Buffer
	e := json.NewEncoder(&enc)
	e.SetIndent("", "  ")
	if err := e.Encode(v); err != nil {
		return err
	}
	// The encoder has already escaped C0 characters inside strings, so what is
	// left below U+0020 is its own layout, and the rest can only be in strings.
	for _, r := range enc.String() {
		if r >= ' ' && special(r) {
			fmt.Fprintf(&out, `\u%04x`, r)
		} else {
			out.WriteRune(r)
		}
	}
	_, err := w.Write(out.Bytes())
	return err
}
