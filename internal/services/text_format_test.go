package services

import "testing"

func TestPythonParityTelegramMarkdownNormalization(t *testing.T) {
	cases := map[string]string{
		"**bold**": "<b>bold</b>",
		"*italic*": "<i>italic</i>",
		"***bold italic***": "<b><i>bold italic</i></b>",
		"\x60code\x60": "<code>code</code>",
		"> quoted\nnext": "quoted\nnext",
		"line\\n\\nnext": "line\n\nnext",
		"\x60\x60\x60go\nfmt.Println(\"<tag>\")\n\x60\x60\x60": "<pre>fmt.Println(&#34;&lt;tag&gt;&#34;)</pre>",
	}
	for input, want := range cases {
		if got := NormalizeTelegramText(input); got != want {
			t.Errorf("NormalizeTelegramText(%q) = %q, want %q", input, got, want)
		}
	}
}

func TestPythonParityTelegramMarkdownDoesNotItalicizeDoubleStarsOrCrossLines(t *testing.T) {
	cases := map[string]string{
		"**bold**": "<b>bold</b>",
		"*first\nsecond*": "*first\nsecond*",
		"**bold *nested***": "<b>bold *nested</b>*",
	}
	for input, want := range cases {
		if got := NormalizeTelegramText(input); got != want {
			t.Errorf("NormalizeTelegramText(%q) = %q, want %q", input, got, want)
		}
	}
}
