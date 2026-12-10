package services

import "testing"

func TestApplyDefaultItalicToPlainText(t *testing.T) {
	cases := []struct {
		name string
		params map[string]any
		wantText string
		wantMode string
	}{
		{"plain text", map[string]any{"text": "Hello <world>"}, "<i>Hello &lt;world&gt;</i>", "HTML"},
		{"existing bold", map[string]any{"text": "<b>Hello</b>", "parse_mode": "HTML"}, "<b>Hello</b>", "HTML"},
		{"existing italic", map[string]any{"text": "<i>Hello</i>", "parse_mode": "HTML"}, "<i>Hello</i>", "HTML"},
		{"markdown", map[string]any{"text": "**Hello**", "parse_mode": "MarkdownV2"}, "**Hello**", "MarkdownV2"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			applyDefaultItalicToPlainText(tc.params)
			if got := tc.params["text"]; got != tc.wantText {
				t.Fatalf("text = %#v, want %#v", got, tc.wantText)
			}
			if got := tc.params["parse_mode"]; got != tc.wantMode {
				t.Fatalf("parse_mode = %#v, want %#v", got, tc.wantMode)
			}
		})
	}
}
