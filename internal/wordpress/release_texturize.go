package wordpress

import (
	"regexp"
	"strings"

	"golang.org/x/net/html"
)

func releaseBodyDigest(source string) string {
	return releaseBodyDigestVersion(source, false)
}

func releaseBodyDigestVersion(source string, media bool) string {
	return releaseBodyDigestWithMode(source, media, false)
}

func releaseBodyDigestWithMode(source string, media, repair bool) string {
	doc, err := html.Parse(strings.NewReader(source))
	if err != nil {
		return ""
	}
	blocks, ok := releaseBodyBlocksWithMode(doc, media, repair)
	if !ok || len(blocks) == 0 {
		return ""
	}
	return Hash([]byte(strings.Join(blocks, "\x00")))
}

// EquivalentReleaseBody compares a frozen visible projection against approved markup.
func EquivalentReleaseBody(source, visible string) bool {
	expected, observed := releaseBodyDigest(source), releaseBodyDigest(visible)
	return expected != "" && observed != "" && (expected == observed || releaseTexturizedBodyDigest(source) == observed)
}

// wordpress-texturize-v1 projects standard typography from approved V3
// paragraphs and headings. The observed digest retains its original format.
func releaseTexturizedBodyDigest(source string) string {
	return releaseBodyTypography(source, "")
}

func releaseBodyTypography(source, quoteLocale string) string {
	return releaseBodyTypographyVersion(source, quoteLocale, false)
}

func releaseBodyTypographyVersion(source, quoteLocale string, media bool) string {
	return releaseBodyTypographyWithMode(source, quoteLocale, media, false)
}

func releaseBodyTypographyWithMode(source, quoteLocale string, media, repair bool) string {
	var markup strings.Builder
	tokens := html.NewTokenizer(strings.NewReader(source))
	quoteDepth := 0
	for kind := tokens.Next(); kind != html.ErrorToken; kind = tokens.Next() {
		raw := string(tokens.Raw())
		switch kind {
		case html.StartTagToken, html.EndTagToken, html.SelfClosingTagToken:
			name, _ := tokens.TagName()
			switch string(name) {
			case "li", "figcaption":
				if kind == html.StartTagToken {
					quoteDepth++
				} else if kind == html.EndTagToken && quoteDepth > 0 {
					quoteDepth--
				}
			case "p", "h2", "h3", "ul", "ol", "figure", "img", "hr", "a", "span", "b", "strong", "i", "em", "br":
			case "h1", "h4", "h5", "h6":
				if !repair {
					return ""
				}
			default:
				return "" // Unrecognized markup has no typography projection.
			}
		case html.TextToken:
			// Work before entity decoding, as wptexturize does. In particular
			// the V3 writer escapes quotes and apostrophes as character entities.
			locale := ""
			if quoteDepth > 0 {
				locale = quoteLocale
			}
			raw = releaseTexturizeText(raw, locale)
		}
		markup.WriteString(raw)
	}
	return releaseBodyDigestWithMode(markup.String(), media, repair)
}

var (
	releaseTypography = strings.NewReplacer("...", "&#8230;", " (tm)", " &#8482;")
	releaseTimes      = regexp.MustCompile(`\b(0[0-9.,]+|[1-9][0-9.,]*)x([0-9][0-9.,]*)\b`)
)

func releaseTexturizeText(text, quoteLocale string) string {
	text = releaseTypography.Replace(text)
	if quoteLocale != "" {
		text = releaseTexturizedQuotes(text, quoteLocale)
	}
	text = strings.ReplaceAll(text, "---", "&#8212;")
	var out strings.Builder
	for start := 0; start < len(text); {
		offset := strings.IndexByte(text[start:], '-')
		if offset < 0 {
			out.WriteString(text[start:])
			break
		}
		i := start + offset
		out.WriteString(text[start:i])
		left := text[:i]
		if strings.HasPrefix(text[i:], "--") && !strings.HasSuffix(left, "xn") {
			start = i + 2
			if releaseTypographyBoundary(left, text[start:]) {
				out.WriteString("&#8212;")
			} else {
				out.WriteString("&#8211;")
			}
			continue
		}
		start = i + 1
		if releaseTypographyBoundary(left, text[start:]) {
			out.WriteString("&#8211;")
		} else {
			out.WriteByte('-')
		}
	}
	return releaseTimes.ReplaceAllString(out.String(), "${1}&#215;${2}")
}

func releaseTypographyBoundary(left, right string) bool {
	return (left == "" || strings.ContainsRune(" \t\n\r", rune(left[len(left)-1])) ||
		strings.HasSuffix(left, "\u00a0") || strings.HasSuffix(left, "&nbsp;")) &&
		(right == "" || strings.ContainsRune(" \t\n\r", rune(right[0])) ||
			strings.HasPrefix(right, "\u00a0") || strings.HasPrefix(right, "&nbsp;"))
}
