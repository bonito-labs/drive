package merge

import "testing"

// The label and its destination stay the same. Only the heading changes.
func TestMarkdownReferenceToHeading(t *testing.T) {
	const top = "# Guide\n\nOpen daily.\n\n"
	const section = "## Hours\n\nNine to five.\n\n"
	const renamed = "## Schedule\n\nNine to five.\n\n"
	const links = "[opening times]: #hours\n[contact]: /contact\n"
	const base, other = top + section + links, top + renamed + links
	for _, link := range []string{"[when][Opening  Times]", "[opening times][]", "[opening times]"} {
		both(t, "guide.md", base, other, "See "+link+".\n\n"+base, "")
	}
	const existing = "See [opening times].\n\n"
	const added = "Bring a cup.\n\n"
	both(t, "guide.md", existing+base, existing+other, added+existing+base, added+existing+other)
	for _, line := range []string{"See [when][contact].", "See `[opening times]`.", "See [opening times](/hours)."} {
		add := line + "\n\n"
		both(t, "guide.md", base, other, add+base, add+other)
	}
}
