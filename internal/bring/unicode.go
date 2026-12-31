package bring

import (
	_ "embed"
	"strings"
	"sync"
	"unicode/utf8"
)

// A Mac checkout can return decomposed names where the index holds
// precomposed ones. Compare both in decomposed form and send Git's spelling.
// Each field contains an NFC character followed by its NFD expansion. Generate
// once from Unicode 16.0, never invoke an interpreter on the user's machine.
//
//go:generate python3 -I -c "import unicodedata as u; n=lambda c:u.normalize('NFD',c); a=[c+n(c) for c in map(chr,range(0x110000)) if u.normalize('NFC',c)==c and n(c)!=c and not 0xac00<=ord(c)<=0xd7a3]; open('decompositions.txt','w',encoding='utf-8').writelines(' '.join(a[i:i+16])+chr(10) for i in range(0,len(a),16))"
//go:embed decompositions.txt
var decompositions string

var expansions = sync.OnceValue(func() map[rune]string {
	m := map[rune]string{}
	for _, line := range strings.Fields(decompositions) {
		r, n := utf8.DecodeRuneInString(line)
		m[r] = line[n:]
	}
	return m
})

func decomposed(name string) string {
	var b strings.Builder
	if strings.IndexFunc(name, func(r rune) bool { return r >= utf8.RuneSelf }) < 0 {
		return name
	}
	b.Grow(len(name))
	m := expansions()
	for _, r := range name {
		switch {
		case r >= 0xac00 && r <= 0xd7a3:
			// Hangul syllables have an algorithmic decomposition.
			s := r - 0xac00
			b.WriteRune(0x1100 + s/(21*28))
			b.WriteRune(0x1161 + s/28%21)
			if t := s % 28; t != 0 {
				b.WriteRune(0x11a7 + t)
			}
		case m[r] != "":
			b.WriteString(m[r])
		default:
			b.WriteRune(r)
		}
	}
	return b.String()
}
