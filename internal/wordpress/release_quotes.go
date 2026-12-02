package wordpress

import "strings"

// WordPress exposes the document language via the theme. Limit projection to
// languages whose core quote translations are covered by the release fixture.
func releaseQuoteLocale(lang string) string {
	lang = strings.ToLower(strings.TrimSpace(lang))
	if lang == "en" || strings.HasPrefix(lang, "en-") {
		return "en"
	}
	if lang == "de" || lang == "de-de" || lang == "de-de-formal" {
		return "de"
	}
	return ""
}

type releaseQuoteMarks struct {
	open, close, prime, flag string
}

const releaseApostrophe = "&#8217;"

var (
	releaseEnglishElisions = strings.NewReplacer(
		"'tain't", "&#8217;tain&#8217;t", "'twere", "&#8217;twere", "'twas", "&#8217;twas",
		"'tis", "&#8217;tis", "'twill", "&#8217;twill", "'til", "&#8217;til", "'bout", "&#8217;bout",
		"'nuff", "&#8217;nuff", "'round", "&#8217;round", "'cause", "&#8217;cause", "'em", "&#8217;em",
	)
	releaseGermanElisions = strings.NewReplacer("'n", "&#8217;n", "'s", "&#8217;s")
)

// Project default WordPress quote rules on a raw text token. Keep opening
// marks separate until primes and closing marks are resolved. Entities and
// existing curly punctuation stay as written.
func releaseTexturizedQuotes(text, locale string) string {
	if !strings.ContainsAny(text, "'\"\x60") {
		return text
	}
	single := releaseQuoteMarks{"&#8216;", "&#8217;", "&#8242;", "<!--osq-->"}
	double := releaseQuoteMarks{"&#8220;", "&#8221;", "&#8243;", "<!--oq-->"}
	elisions := releaseEnglishElisions
	if locale == "de" {
		single.open, single.close = "&#8218;", "&#8216;"
		double.open, double.close = "&#8222;", "&#8220;"
		elisions = releaseGermanElisions
	}
	text = strings.NewReplacer("\x60\x60", double.open, "''", double.close).Replace(text)
	text = elisions.Replace(text)
	text = releaseRewriteQuotes(text, '\'', func(_, right string) (string, int) {
		if len(right) >= 3 && releaseQuoteDigit(right[0]) && releaseQuoteDigit(right[1]) && releaseQuoteClose(right[3:]) {
			switch right[2] {
			case '\'':
				return "<!--apos-->" + right[:2] + single.close, 3
			case '"':
				return "<!--apos-->" + right[:2] + double.close, 3
			}
		}
		return "'", 0
	})
	text = releaseRewriteQuotes(text, '\'', func(left, right string) (string, int) {
		if releaseQuoteYear(right) {
			return "<!--apos-->", 0
		}
		return "'", 0
	})
	text = releaseOpenQuotes(text, '\'', single)
	text = releaseRewriteQuotes(text, '\'', func(left, right string) (string, int) {
		if !releaseTypographyBoundary(left, "") && !releaseQuoteClose(right) &&
			!strings.ContainsAny(right[:min(1, len(right))], "\"'([{") && !strings.HasPrefix(right, "&lt;") {
			return "<!--apos-->", 0
		}
		return "'", 0
	})
	text = releaseResolveQuotes(text, '\'', single)
	text = strings.ReplaceAll(text, "<!--apos-->", releaseApostrophe)
	return releaseResolveQuotes(releaseOpenQuotes(text, '"', double), '"', double)
}

func releaseRewriteQuotes(text string, quote byte, replace func(left, right string) (string, int)) string {
	var out strings.Builder
	for start := 0; start < len(text); {
		offset := strings.IndexByte(text[start:], quote)
		if offset < 0 {
			out.WriteString(text[start:])
			break
		}
		i := start + offset
		out.WriteString(text[start:i])
		replacement, consumed := replace(text[:i], text[i+1:])
		out.WriteString(replacement)
		start = i + 1 + consumed
	}
	return out.String()
}

func releaseOpenQuotes(text string, quote byte, marks releaseQuoteMarks) string {
	text = releaseRewriteQuotes(text, quote, func(left, right string) (string, int) {
		if len(right) > 0 && releaseQuoteDigit(right[0]) && releaseTypographyBoundary(left, "") {
			end := 1
			for end < len(right) && (releaseQuoteDigit(right[end]) || right[end] == '.' || right[end] == ',') {
				end++
			}
			if end < len(right) && right[end] == quote {
				return marks.flag + right[:end] + marks.close, end + 1
			}
		}
		return string(quote), 0
	})
	return releaseRewriteQuotes(text, quote, func(left, right string) (string, int) {
		delimiters := "([{-"
		if quote == '\'' {
			delimiters += "\""
		}
		if (releaseTypographyBoundary(left, "") || strings.ContainsAny(left[max(0, len(left)-1):], delimiters) ||
			strings.HasSuffix(left, "&lt;")) && (quote == '\'' || right == "" || !releaseTypographyBoundary("", right)) {
			return marks.flag, 0
		}
		return string(quote), 0
	})
}

func releaseResolveQuotes(text string, quote byte, marks releaseQuoteMarks) string {
	segments := strings.Split(text, marks.flag)
	for i, segment := range segments {
		forcedClose, last, lastPeriod := -1, -1, -1
		nonDigit, count := false, 0
		if i > 0 && !strings.Contains(segment, marks.close) {
			for index := 0; index < len(segment); index++ {
				if segment[index] != quote || !releaseQuoteClose(segment[index+1:]) {
					continue
				}
				count++
				nonDigit = nonDigit || index == 0 || !releaseQuoteDigit(segment[index-1])
				last = index
				if index+1 < len(segment) && segment[index+1] == '.' {
					lastPeriod = index
				}
			}
			if count == 1 || count > 1 && !nonDigit {
				forcedClose = last
				if lastPeriod >= 0 {
					forcedClose = lastPeriod
				}
			}
		}
		segments[i] = releaseRewriteQuotes(segment, quote, func(left, right string) (string, int) {
			switch {
			case len(left) == forcedClose:
				return marks.close, 0
			case len(left) > 0 && releaseQuoteDigit(left[len(left)-1]):
				return marks.prime, 0
			case releaseQuoteClose(right) || quote == '"':
				return marks.close, 0
			default:
				return string(quote), 0
			}
		})
	}
	return strings.Join(segments, marks.open)
}

func releaseQuoteDigit(value byte) bool { return value >= '0' && value <= '9' }

func releaseQuoteClose(right string) bool {
	return releaseTypographyBoundary("", right) || strings.ContainsAny(right[:min(1, len(right))], ".,:;!?)}-]") ||
		strings.HasPrefix(right, "&gt;")
}

func releaseQuoteYear(text string) bool {
	if len(text) < 2 || !releaseQuoteDigit(text[0]) || !releaseQuoteDigit(text[1]) {
		return false
	}
	if len(text) == 2 {
		return true
	}
	return text[2] != '%' && !releaseQuoteDigit(text[2]) &&
		(len(text) < 4 || text[2] != '.' && text[2] != ',' || !releaseQuoteDigit(text[3]))
}
