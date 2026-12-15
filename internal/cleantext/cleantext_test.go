package cleantext

import (
	"strings"
	"testing"
)

func TestClean(t *testing.T) {
	for in, want := range map[string]string{
		"plain\ttext\n": "plain\ttext\n", "a\r\nb\rc": "a\nb\nc", "\x00\b\x7f": `\u0000\u0008\u007f`,
		"\x1b]52;c;aGk=\a": `\u001b]52;c;aGk=\u0007`, "\u009b2J": `\u009b2J`, "a\x9b\xffb": "a\ufffd\ufffdb",
		"\u202e\u2066\u200b\ufeff\u2028\u0085\u00ad": `\u202e\u2066\u200b\ufeff\u2028\u0085\u00ad`, "\U000e0041": `\U000e0041`,
		"żółw 日本 👩\u200d💻": "żółw 日本 👩\u200d💻",
	} {
		if got := Clean(in); got != want {
			t.Errorf("Clean(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestLine(t *testing.T) {
	for in, want := range map[string]string{
		"": "", "\n a\r\n\tb \n": "a b", "exactly10!": "exactly10!", "more than ten": "more than…",
		"123456789ż": "123456789…", "\x1b\x1b": `\u001b\u00…`, strings.Repeat("\n", 20): "…",
	} {
		if got := Line(in, 10); got != want {
			t.Errorf("Line(%q) = %q, want %q", in, got, want)
		}
	}
}
