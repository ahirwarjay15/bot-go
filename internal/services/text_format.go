package services

import (
	"fmt"
	"html"
	"regexp"
	"strings"
)

var (
	reLiteralNewline = regexp.MustCompile(`\\+n`)
	reCodeBlock      = regexp.MustCompile("(?s)```\\s*\\n?(.*?)\\n?```")
	reQuotePrefix    = regexp.MustCompile(`(?m)^> ?`)
	reBoldItalic     = regexp.MustCompile(`(?s)\*\*\*(.+?)\*\*\*`)
	reBold           = regexp.MustCompile(`(?s)\*\*(.+?)\*\*`)
	reInlineCode     = regexp.MustCompile("`([^`\\n]+?)`")
)

func replaceSingleStarItalic(input string) string {
	// Emulates Python's (?<!\*)\*([^*\n]+?)\*(?!\*) without lookbehind (RE2-safe).
	var out strings.Builder
	n := len(input)
	for i := 0; i < n; {
		if input[i] == '*' && (i == 0 || input[i-1] != '*') && (i+1 < n && input[i+1] != '*' && input[i+1] != '\n') {
			end := -1
			for j := i + 1; j < n; j++ {
				if input[j] == '\n' {
					break
				}
				if input[j] == '*' {
					if j+1 < n && input[j+1] == '*' {
						break
					}
					if j > i+1 {
						end = j
					}
					break
				}
			}
			if end != -1 {
				out.WriteString("<i>")
				out.WriteString(input[i+1 : end])
				out.WriteString("</i>")
				i = end + 1
				continue
			}
		}
		out.WriteByte(input[i])
		i++
	}
	return out.String()
}

// NormalizeTelegramText converts supported Markdown into Telegram HTML while keeping markers invisible.
func NormalizeTelegramText(value string) string {
	text := reLiteralNewline.ReplaceAllString(value, "\n")

	var codeBlocks []string
	text = reCodeBlock.ReplaceAllStringFunc(text, func(match string) string {
		sub := reCodeBlock.FindStringSubmatch(match)
		body := ""
		if len(sub) > 1 {
			body = strings.Trim(sub[1], "\n")
		}
		codeBlocks = append(codeBlocks, "<pre>"+html.EscapeString(body)+"</pre>")
		return fmt.Sprintf("\x00CODE%d\x00", len(codeBlocks)-1)
	})

	text = reQuotePrefix.ReplaceAllString(text, "")
	text = reBoldItalic.ReplaceAllString(text, "<b><i>$1</i></b>")
	text = reBold.ReplaceAllString(text, "<b>$1</b>")
	text = replaceSingleStarItalic(text)
	text = reInlineCode.ReplaceAllString(text, "<code>$1</code>")
	for i, block := range codeBlocks {
		text = strings.ReplaceAll(text, fmt.Sprintf("\x00CODE%d\x00", i), block)
	}
	return text
}
