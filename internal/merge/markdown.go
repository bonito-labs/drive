package merge

import (
	"cmp"
	"regexp"
	"slices"
	"strings"
)

const itemID = `(\pL+[-_#]?\d+)`

var (
	linkDefinition  = regexp.MustCompile(`^ {0,3}\[([^\[\]]+)\]:[ \t]*(?:<([^<>]*)>|([^<>\s]+))(?:\s|$)`)
	linkUse         = regexp.MustCompile(`\[([^\[\]]*)\]\[([^\[\]]*)\]`)
	listItem        = regexp.MustCompile(`^\s*[-*+]\s+(?:\[[ xX]\]\s+)?` + itemID + `(?:\s|:|$)`)
	itemUse         = regexp.MustCompile(`\s\(\s*(?:` + itemID + `(?:\s+[^()]*)?|(?:\pL+\s+)+` + itemID + `\s*)\)`)
	markdownLiteral = regexp.MustCompile("\\\\.|\x60+[^\x60]*\x60+")
)

type markdownRef struct {
	defs, uses [3]int
	dest       [3]string
}

// A new use depends on the unique definition its writer saw.
func (r *markdownRef) conflict() bool {
	if r.defs[inBase] != 1 {
		return false
	}
	for s := inOurs; s <= inTheirs; s++ {
		if r.defs[s] != 1 || r.dest[s] != r.dest[inBase] || r.uses[s] <= r.uses[inBase] {
			continue
		}
		other := inOurs + inTheirs - s
		if r.defs[other] == 0 || r.defs[other] == 1 && r.dest[other] != r.dest[inBase] {
			return true
		}
	}
	return false
}

type markdownRefs map[string]*markdownRef

func (refs markdownRefs) get(name string) *markdownRef {
	name = strings.ToLower(strings.Join(strings.Fields(name), " "))
	if refs[name] == nil {
		refs[name] = new(markdownRef)
	}
	return refs[name]
}

// markdownReferences checks whether one side cites a link or list item
// the other side removed, or uses a link the other side redirected.
func (j *job) markdownReferences() string {
	if !slices.ContainsFunc(j.out, func(l line) bool {
		_, fresh := l.by()
		return fresh && (strings.Contains(l.text, "][") || strings.Contains(l.text, "(") && listItem.MatchString(l.text))
	}) {
		return ""
	}
	links, items := markdownRefs{}, markdownRefs{}
	for s, lines := range j.all {
		open := ""
		for _, text := range lines[frontMatter(lines)+1:] {
			j.spend(10 * len(text))
			if f := fence.FindStringSubmatch(text); f != nil {
				if open == "" {
					open = f[1]
				} else if strings.HasPrefix(f[1], open) && strings.Trim(text, " "+open[:1]) == "" {
					open = ""
				}
				continue
			}
			if open != "" {
				continue
			}
			if m := linkDefinition.FindStringSubmatch(text); m != nil {
				r := links.get(m[1])
				r.defs[s]++
				r.dest[s] = m[2] + m[3]
				continue
			}
			if strings.ContainsAny(text, "\\`") {
				text = markdownLiteral.ReplaceAllString(text, " ")
			}
			if strings.Contains(text, "][") {
				for _, m := range linkUse.FindAllStringSubmatch(text, -1) {
					links.get(cmp.Or(m[2], m[1])).uses[s]++ // [text][name] or [name][]
				}
			}
			// A parenthesized ID on another numbered item is a citation.
			// Ordinary words and numbers elsewhere in the document are not.
			if m := listItem.FindStringSubmatch(text); m != nil {
				items.get(m[1]).defs[s]++
				for _, use := range itemUse.FindAllStringSubmatch(text, -1) {
					items.get(cmp.Or(use[1], use[2])).uses[s]++
				}
			}
		}
	}
	for _, r := range links {
		if r.conflict() {
			return "One side removed or redirected a link the other side used."
		}
	}
	for _, r := range items {
		if r.conflict() {
			return "One side removed a list item the other referred to."
		}
	}
	return ""
}
