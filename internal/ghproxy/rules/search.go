package rules

import (
	"strings"
	"unicode"
	"unicode/utf8"
)

// searchRepo ties a search text to the one repo it names. It returns
// "owner/repo", or the reason the search is denied. REST search and the
// GraphQL search field both use it. It looks at the text only, the
// access rules decide the rest.
//
// The text must name exactly one repo with a repo: word outside every
// group, and the words outside groups are joined by an implicit AND
// only. So the repo: limits the whole search, whatever the groups hold.
func searchRepo(text string) (string, string) {
	if !utf8.ValidString(text) {
		return "", "search text is not valid UTF-8"
	}
	// GitHub may split words on other spaces than the proxy does, or on
	// invisible format characters such as U+200B. Then GitHub would see
	// other words than the proxy. So only four whitespace runes are
	// allowed, no format character and no other invisible rune.
	for _, c := range text {
		switch {
		case isSearchSpace(c):
		case unicode.IsSpace(c):
			return "", "search text holds whitespace other than space, tab, CR or LF"
		case unicode.IsControl(c):
			return "", "search text holds a control character"
		case unicode.Is(unicode.Cf, c):
			return "", "search text holds a format character"
		case unicode.Is(defaultIgnorable, c):
			return "", "search text holds an invisible character"
		}
	}
	// A quote or an escape could hide a parenthesis or a repo: from the
	// proxy. A ' is denied at any depth, and so is a \.
	if strings.ContainsRune(text, '\'') {
		return "", "search text holds a '"
	}
	if strings.ContainsRune(text, '\\') {
		return "", "search text holds a \\"
	}
	if strings.Count(text, `"`)%2 != 0 {
		return "", "search text has an odd number of quotes"
	}
	for _, q := range []string{"org:", "user:", "owner:"} {
		if containsFold(text, q) {
			return "", "search text holds " + q
		}
	}

	s := searchScan{}
	for _, c := range text {
		if why := s.next(c); why != "" {
			return "", why
		}
	}
	if why := s.end(); why != "" {
		return "", why
	}

	if len(s.repoWords) != 1 {
		return "", "search needs exactly one repo: qualifier"
	}
	w := s.repoWords[0]
	if w.depth != 0 {
		return "", "the repo: qualifier must be outside every group"
	}
	name, ok := strings.CutPrefix(w.text, "repo:")
	if !ok {
		return "", "the repo: qualifier must be repo:owner/name"
	}
	owner, repo, ok := splitRepo(name)
	if !ok || !validOwner(owner) || !validRepo(repo) {
		return "", "bad repo name in the repo: qualifier"
	}
	return owner + "/" + repo, ""
}

// searchWord is a word of the search text as whitespace splits it.
// Parentheses do not split it, quoted phrases are part of it.
type searchWord struct {
	text string
	// depth is the number of groups open where the word starts.
	depth int
}

// searchScan walks the search text one rune at a time. It keeps two
// views of the text:
//   - words split by whitespace, to find the repo: qualifier
//   - tokens split by whitespace and parentheses, for the group checks
type searchScan struct {
	depth   int
	inQuote bool

	word      strings.Builder
	wordDepth int
	repoWords []searchWord

	token      strings.Builder
	tokenDepth int

	// phrase is the current whitespace-separated part of a quote.
	phrase strings.Builder
}

// next takes one rune of the text. It returns why the search is denied,
// or "".
func (s *searchScan) next(c rune) string {
	if s.inQuote {
		switch {
		case c == '"':
			s.inQuote = false
			if why := s.endPhrase(); why != "" {
				return why
			}
		case c == '(' || c == ')':
			return "search text has a parenthesis inside a quote"
		case isSearchSpace(c):
			if why := s.endPhrase(); why != "" {
				return why
			}
		default:
			s.phrase.WriteRune(c)
		}
		s.add(c)
		return ""
	}
	switch {
	case isSearchSpace(c):
		if why := s.endToken(); why != "" {
			return why
		}
		s.endWord()
		return ""
	case c == '(' || c == ')':
		if why := s.endToken(); why != "" {
			return why
		}
		s.startWord()
		s.word.WriteRune(c)
		if c == '(' {
			s.depth++
			return ""
		}
		if s.depth == 0 {
			return "search text has a ) with no open group"
		}
		s.depth--
		return ""
	case c == '"':
		// Only a quote at depth zero is a quote. Inside a group it could
		// hide a parenthesis from the proxy.
		if s.depth > 0 {
			return "search text has a quote inside a group"
		}
		s.inQuote = true
	}
	s.add(c)
	return ""
}

// end finishes the scan at the end of the text.
func (s *searchScan) end() string {
	if s.inQuote {
		return "search text has a quote that is not closed"
	}
	if why := s.endToken(); why != "" {
		return why
	}
	s.endWord()
	if s.depth != 0 {
		return "search text has a group that is not closed"
	}
	return ""
}

// add appends c to the current word and token.
func (s *searchScan) add(c rune) {
	s.startWord()
	s.word.WriteRune(c)
	if s.token.Len() == 0 {
		s.tokenDepth = s.depth
	}
	s.token.WriteRune(c)
}

// startWord notes the depth where a new word starts.
func (s *searchScan) startWord() {
	if s.word.Len() == 0 {
		s.wordDepth = s.depth
	}
}

func (s *searchScan) endWord() {
	if s.word.Len() == 0 {
		return
	}
	w := s.word.String()
	if containsFold(w, "repo:") {
		s.repoWords = append(s.repoWords, searchWord{text: w, depth: s.wordDepth})
	}
	s.word.Reset()
}

// endToken checks a token for the group checks. Outside groups, words
// are joined by an implicit AND only.
func (s *searchScan) endToken() string {
	t := s.token.String()
	s.token.Reset()
	if s.tokenDepth == 0 && isSearchOperator(t) {
		return "search text has " + strings.ToUpper(t) + " outside a group"
	}
	return ""
}

// endPhrase checks one whitespace-separated part of a quote. If GitHub
// ever reads the quote differently, the phrase still holds no operator.
func (s *searchScan) endPhrase() string {
	p := s.phrase.String()
	s.phrase.Reset()
	if isSearchOperator(p) {
		return "search text has " + strings.ToUpper(p) + " inside a quote"
	}
	return ""
}

// isSearchSpace reports whether c separates words in a search text:
// space, tab, CR or LF. searchRepo denies any other whitespace.
func isSearchSpace(c rune) bool {
	return c == ' ' || c == '\t' || c == '\r' || c == '\n'
}

// defaultIgnorable holds the Default_Ignorable_Code_Point runes of
// DerivedCoreProperties.txt in Unicode 15.0.0, the version of Go's
// unicode package. Go has no table for this property. Most of them are
// Cf, the rest are invisible too, such as U+034F, U+115F, U+3164 and the
// variation selectors. Adjacent ranges of the file are merged.
var defaultIgnorable = &unicode.RangeTable{
	R16: []unicode.Range16{
		{Lo: 0x00ad, Hi: 0x00ad, Stride: 1},
		{Lo: 0x034f, Hi: 0x034f, Stride: 1},
		{Lo: 0x061c, Hi: 0x061c, Stride: 1},
		{Lo: 0x115f, Hi: 0x1160, Stride: 1},
		{Lo: 0x17b4, Hi: 0x17b5, Stride: 1},
		{Lo: 0x180b, Hi: 0x180f, Stride: 1},
		{Lo: 0x200b, Hi: 0x200f, Stride: 1},
		{Lo: 0x202a, Hi: 0x202e, Stride: 1},
		{Lo: 0x2060, Hi: 0x206f, Stride: 1},
		{Lo: 0x3164, Hi: 0x3164, Stride: 1},
		{Lo: 0xfe00, Hi: 0xfe0f, Stride: 1},
		{Lo: 0xfeff, Hi: 0xfeff, Stride: 1},
		{Lo: 0xffa0, Hi: 0xffa0, Stride: 1},
		{Lo: 0xfff0, Hi: 0xfff8, Stride: 1},
	},
	R32: []unicode.Range32{
		{Lo: 0x1bca0, Hi: 0x1bca3, Stride: 1},
		{Lo: 0x1d173, Hi: 0x1d17a, Stride: 1},
		{Lo: 0xe0000, Hi: 0xe0fff, Stride: 1},
	},
	LatinOffset: 1,
}

// isSearchOperator reports whether w is OR, AND or NOT, in any case.
func isSearchOperator(w string) bool {
	return strings.EqualFold(w, "OR") || strings.EqualFold(w, "AND") || strings.EqualFold(w, "NOT")
}

// containsFold reports whether s holds sub, ignoring case.
func containsFold(s, sub string) bool {
	n := utf8.RuneCountInString(sub)
	for i := range s {
		rest := s[i:]
		j, k := 0, 0
		for k < n && j < len(rest) {
			_, size := utf8.DecodeRuneInString(rest[j:])
			j += size
			k++
		}
		if k == n && strings.EqualFold(rest[:j], sub) {
			return true
		}
	}
	return false
}
