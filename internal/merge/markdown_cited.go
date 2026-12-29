package merge

import (
	"cmp"
	"regexp"
	"slices"
	"strings"
	"unicode"
)

const citedID = `(\pL+(?:[-_#.]?\d+)+|#\d+)`

const linkTitle = `[ \t]+(?:"[^"]*"|'[^']*'|\([^()]*\))`

var (
	anyLink      = regexp.MustCompile(`\[([^\[\]]*)\](\(|\[[^\[\]]*\])?`)
	titleLink    = regexp.MustCompile(`\]\(#([^\s()]+)\)`)
	extraAnchor  = regexp.MustCompile(`(?:^|[^!])\[[^\[\]]*\]\((?:<#([\pL\p{Nd}_-]+)>(?:` + linkTitle + `)?|#([\pL\p{Nd}_-]+)` + linkTitle + `)[ \t]*\)`)
	atxHeading   = regexp.MustCompile(`^ {0,3}#{1,6}[ \t]+(.*?)[ \t#]*$`)
	listMark     = regexp.MustCompile(`^\s*(?:[-*+]|\d+[.)])\s+`)
	citedItem    = regexp.MustCompile(`^\s*(?:[-*+]|\d+[.)])\s+(?:\[[ xX]\]\s+)?[*_\[(]{0,3}` + citedID + `[*_\])]{0,3}(?:[\s:.),–—]|$)`)
	wholeID      = regexp.MustCompile(`^` + citedID + `$`)
	markdownWord = regexp.MustCompile(`#?[\pL\pN_]+(?:[-#.][\pL\pN_]+)*|[^\s*]`)

	awaits    = strings.Fields("after before once until till unless when if")
	cites     = strings.Fields("requires require requiring needs need following follows see from of by with on per")
	itemNouns = strings.Fields("step steps item items task tasks both either and or & ,")
	carriesOn = strings.Fields("is are has have must be gets and or but so then first before after for in on to until when while which as")
)

// itemUses finds the ids that a sentence says something waits for or refers
// to: "after R2 and R4", "depends on step R2", "see R2". An id next to other
// words, as in "room R2" or "needs A4 paper", may name anything. Mentions
// counts the ids whatever they name.
func itemUses(text string) (ids, mentions []string) {
	all := markdownWord.FindAllString(strings.ToLower(text), -1)
	k := -1 // the last word before a list of ids
	for i, id := range all {
		if !wholeID.MatchString(id) {
			if !slices.Contains(itemNouns, id) {
				k = i
			}
			continue
		}
		mentions = append(mentions, id)
		if k < 0 {
			continue
		}
		ends := i+1 == len(all) || !word.MatchString(all[i+1]) || slices.Contains(carriesOn, all[i+1])
		if slices.Contains(awaits, all[k]) || ends && slices.Contains(cites, all[k]) {
			ids = append(ids, id)
		}
	}
	return ids, mentions
}

// titleAddress is what a link to a heading ends with, as in [text](#title-of-it).
func titleAddress(text string) (address string, ok bool) {
	m := atxHeading.FindStringSubmatch(text)
	if m == nil {
		return "", false
	}
	return strings.Map(func(r rune) rune {
		switch {
		case r == ' ':
			return '-'
		case r == '-' || r == '_' || unicode.IsLetter(r) || unicode.IsDigit(r):
			return r
		}
		return -1
	}, strings.ToLower(m[1])), true
}

// citations are the short links, notes, links to headings and ids in prose of
// one side. An item is found by its id and by its text.
type citations struct {
	labels, titles, items markdownRefs
	links, ids            map[string]*[3]int // every mention, in whatever form
	extraAnchors          map[string]*[3]int // inline fragments with angle brackets or a title
	texts                 [3]map[string][]string
}

func countIn(all map[string]*[3]int, name string, s int) {
	if all[name] == nil {
		all[name] = new([3]int)
	}
	all[name][s]++
}

func labelName(text string) string {
	return strings.ToLower(strings.Join(strings.Fields(text), " "))
}

// An inline fragment can have angle brackets or a title. If any version
// may contain raw HTML or a code span across lines, keep only the original
// checks. The apparent link could be an example or have a separate anchor.
func (c *citations) inlineHeading(s int, text string) {
	if c.extraAnchors == nil {
		return
	}
	if strings.Contains(text, "`") || strings.Count(text, "<") != strings.Count(text, "](<#") {
		c.extraAnchors = nil
		return
	}
	// Another link's title can itself contain what looks like a link.
	if (!strings.Contains(text, "](<#") && !strings.Contains(text, "](#")) || strings.Count(text, "](") != 1 {
		return
	}
	if m := extraAnchor.FindStringSubmatch(text); m != nil {
		countIn(c.extraAnchors, strings.ToLower(cmp.Or(m[1], m[2])), s)
	}
}

func (c *citations) read(s int, text string) {
	if m := linkDefinition.FindStringSubmatch(text); m != nil {
		r := c.labels.get(m[1])
		r.defs[s]++
		if !strings.HasPrefix(m[1], "^") { // a note may be reworded
			r.dest[s] = m[2] + m[3]
		}
		if title, ok := strings.CutPrefix(m[2]+m[3], "#"); ok {
			c.titles.get(title).uses[s]++
		}
		return
	}
	if title, ok := titleAddress(text); ok {
		c.titles.get(title).defs[s]++
	}
	if strings.ContainsAny(text, "\\`") {
		text = markdownLiteral.ReplaceAllString(text, " ")
	}
	c.inlineHeading(s, text)
	if strings.Contains(text, "[") {
		for _, m := range titleLink.FindAllStringSubmatch(text, -1) {
			c.titles.get(m[1]).uses[s]++
		}
		for _, m := range anyLink.FindAllStringSubmatch(text, -1) {
			switch m[2] {
			case "(":
			case "":
				if strings.ContainsAny(m[1], "xX") && len(m[1]) == 1 {
					continue // a ticked box
				}
				c.labels.get(m[1]).uses[s]++
				countIn(c.links, labelName(m[1]), s)
			case "[]":
				countIn(c.links, labelName(m[1]), s)
			default:
				countIn(c.links, labelName(strings.Trim(m[2], "[]")), s)
			}
		}
	}
	if m := citedItem.FindStringSubmatch(text); m != nil {
		id := strings.ToLower(m[1])
		r := c.items.get(id)
		text = strings.TrimSpace(text[len(m[0]):])
		for _, use := range itemUse.FindAllStringSubmatch(" "+text, -1) {
			c.items.get(cmp.Or(use[1], use[2])).uses[s]++
		}
		r.defs[s]++
		r.dest[s] = text
		c.texts[s][text] = append(c.texts[s][text], id)
	}
	ids, mentions := itemUses(text)
	for _, id := range ids {
		c.items.get(id).uses[s]++
	}
	for _, id := range mentions {
		countIn(c.ids, id, s)
	}
}

// renumbered reports whether an id names another item now: its old text has
// another id, or its new text had. An item that is only reworded keeps its id.
func (c *citations) renumbered(id string, r *markdownRef, s side) bool {
	other := func(ids []string) bool { return len(ids) == 1 && ids[0] != id }
	return r.dest[s] != r.dest[inBase] && (other(c.texts[s][r.dest[inBase]]) || other(c.texts[inBase][r.dest[s]]))
}

// markdownCitations is markdownReferences for the other ways to refer to
// something: [name], a note, a link to a heading, and an id in a sentence.
func (j *job) markdownCitations() string {
	if !slices.ContainsFunc(j.out, func(l line) bool {
		if _, fresh := l.by(); !fresh {
			return false
		}
		j.spend(10 * len(l.text))
		if strings.Contains(listMark.ReplaceAllString(l.text, ""), "[") {
			return true
		}
		ids, _ := itemUses(l.text)
		return len(ids) > 0 || itemUse.MatchString(l.text)
	}) {
		return ""
	}
	c := citations{
		labels: markdownRefs{}, titles: markdownRefs{}, items: markdownRefs{},
		links: map[string]*[3]int{}, ids: map[string]*[3]int{}, extraAnchors: map[string]*[3]int{},
		texts: [3]map[string][]string{{}, {}, {}},
	}
	for s, lines := range j.all {
		open, blankBefore, code := "", true, false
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
			if blank(text) {
				blankBefore = true
				continue
			}
			indented := strings.HasPrefix(text, "    ") || strings.HasPrefix(text, "\t")
			code = indented && (blankBefore || code) && !listMark.MatchString(text)
			blankBefore = false
			if open == "" && !code {
				c.read(s, text)
			}
		}
	}
	// A citation that only changed its form is not a new one.
	settle := func(r *markdownRef, all *[3]int) {
		for s := inOurs; s <= inTheirs; s++ {
			if all == nil || all[s] <= all[inBase] {
				r.uses[s] = r.uses[inBase]
			}
		}
	}
	for name, r := range c.labels {
		if settle(r, c.links[name]); r.conflict() {
			return "One side removed or redirected a link the other side used."
		}
	}
	const missingHeading = "One side removed or renamed a heading the other linked to."
	for name, r := range c.titles {
		if r.conflict() {
			return missingHeading
		}
		// Keep the original check first so removing a titled link cannot
		// hide a new plain one. Count both forms before checking the rest
		// so adding a title to a plain link is not itself another use.
		if extra := c.extraAnchors[name]; extra != nil {
			all := *r
			for s, n := range extra {
				all.uses[s] += n
			}
			if all.conflict() {
				return missingHeading
			}
		}
	}
	// A new [link][label] also uses the heading behind an unchanged
	// [label]: #heading. Check each label separately, even for shared targets.
	for name, link := range c.labels {
		target, local := strings.CutPrefix(link.dest[inBase], "#")
		if !local || target == "" || link.defs != [3]int{1, 1, 1} ||
			link.dest[inOurs] != link.dest[inBase] || link.dest[inTheirs] != link.dest[inBase] {
			continue
		}
		heading, uses := c.titles[target], c.links[name]
		if heading == nil || uses == nil {
			continue
		}
		via := markdownRef{defs: heading.defs, uses: *uses}
		if via.conflict() {
			return missingHeading
		}
	}
	for id, r := range c.items {
		settle(r, c.ids[id])
		for s := inOurs; s <= inTheirs; s++ {
			if r.defs[s] == 1 && !c.renumbered(id, r, s) {
				r.dest[s] = r.dest[inBase]
			}
		}
		if r.conflict() {
			return "One side removed or renumbered a list item the other referred to."
		}
	}
	return ""
}
