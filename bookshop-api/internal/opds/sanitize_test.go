package opds

import (
	"strings"
	"testing"
	"unicode/utf8"
)

func TestClean(t *testing.T) {
	tests := []struct {
		name, in, want string
	}{
		{"plain ascii", "Hello, World", "Hello, World"},
		{"empty", "", ""},
		{"keeps tab newline carriage return", "a\tb\nc\rd", "a\tb\nc\rd"},
		{"drops NUL", "a\x00b", "ab"},
		{"drops C0 controls", "\x01\x02\x08\x0b\x0c\x0e\x1fz", "z"},
		{"keeps DEL", "a\x7fb", "a\x7fb"},
		{"keeps C1-range runes (valid XML 1.0)", "a\u0085b\u009fc", "a\u0085b\u009fc"},
		{"drops U+FFFE and U+FFFF", "a￾b￿c", "abc"},
		{"keeps real U+FFFD", "a�b", "a�b"},
		{"drops lone continuation byte", "a\x80b", "ab"},
		{"drops truncated multibyte sequence", "caf\xc3", "caf"},
		{"drops overlong encoding bytes", "a\xc0\xafb", "ab"},
		{"drops UTF-8 encoded surrogate", "a\xed\xa0\x80b", "ab"},
		{"drops 0xff and 0xfe bytes", "\xff\xfeok", "ok"},
		{"keeps astral runes", "x\U0001F600y\U0010FFFF", "x\U0001F600y\U0010FFFF"},
		{"keeps CJK and accents", "日本語 café", "日本語 café"},
		{"mixed", "T\x00i\xfft\u0001l￾e", "Title"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := clean(tt.in)
			if got != tt.want {
				t.Errorf("clean(%q) = %q, want %q", tt.in, got, tt.want)
			}
			if !utf8.ValidString(got) {
				t.Errorf("clean(%q) is not valid UTF-8", tt.in)
			}
		})
	}
}

func TestCleanIsIdempotent(t *testing.T) {
	in := "a\x00\xff￾\U0001F600\u0001z"
	once := clean(in)
	if twice := clean(once); twice != once {
		t.Errorf("clean is not idempotent: %q then %q", once, twice)
	}
}

func TestStripMarkup(t *testing.T) {
	tests := []struct {
		name, in, want string
	}{
		{"no markup", "Just text", "Just text"},
		{"empty", "", ""},
		{"simple tags", "<p>Hello</p>", "Hello"},
		{"inline tags keep spacing", "Hello <b>bold</b> world", "Hello bold world"},
		{"nested tags", "<div><p>a<span><i>b</i></span></p></div>", "ab"},
		{"tag with attributes", `<a href="http://x/?a=1&b=2" title='>'>link</a>`, "link"},
		{"self closing", "a<br/>b<hr />c", "abc"},
		{"comment", "a<!-- hidden -->b", "ab"},
		{"doctype and processing", "<!DOCTYPE html><?xml v?>text", "text"},
		{"named entities", "Tom &amp; Jerry &quot;quoted&quot; &lt;3", `Tom & Jerry "quoted" <3`},
		{"numeric entities", "&#65;&#x42;&#67;", "ABC"},
		{"nbsp entity", "a&nbsp;b", "a b"},
		{"entity-encoded tag stays text", "&lt;b&gt;not a tag&lt;/b&gt;", "<b>not a tag</b>"},
		{"tags and entities together", "<p>Fish &amp; <em>chips</em></p>", "Fish & chips"},
		{"unterminated tag is dropped", "Hello <b unterminated", "Hello "},
		{"unterminated closing tag is dropped", "Hello </p", "Hello "},
		{"unterminated tag after complete one", "<p>one</p><span class=\"x", "one"},
		{"lone less-than before space is text", "1 < 2", "1 < 2"},
		{"less-than before digit is text", "x <3 y", "x <3 y"},
		{"greater-than alone is text", "a > b", "a > b"},
		{"unknown entity passes through", "AT&T &unknownentity; rocks", "AT&T &unknownentity; rocks"},
		{"multibyte untouched", "<p>日本語 &amp; café</p>", "日本語 & café"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := stripMarkup(tt.in); got != tt.want {
				t.Errorf("stripMarkup(%q) = %q, want %q", tt.in, got, tt.want)
			}
		})
	}
}

func TestStripMarkupNeverPanicsOnPathologicalInput(t *testing.T) {
	inputs := []string{
		"<", "<<<<", ">>>>", "<a", "<a b", `<a b="`, "<!--", "<!-- x", "&", "&#", "&#x", "&#xZZ;", "&#99999999999;",
		strings.Repeat("<", 10000), strings.Repeat("<a>", 10000), "\xff<\xfe>", "<\x00>",
	}
	for _, in := range inputs {
		_ = stripMarkup(in)
	}
}
