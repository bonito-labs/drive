package merge

import "testing"

func TestMarkdownCitedItem(t *testing.T) {
	const kept = "- B3 Print maps\n- B4 Call the driver\n- B5 Lock up\n\nBring water.\n"
	const base = "- B2 Rent the van\n" + kept
	const again = "- B7 Rent the van\n" + kept
	const shifted = "- B2 Print maps\n- B3 Call the driver\n- B4 Lock up\n\nBring water.\n"
	for _, c := range []struct {
		note  string
		merge bool
	}{
		{"Leave after B2.", false},
		{"Leave once B2 is done.", false},
		{"This depends on step B2.", false},
		{"Leave after B4 and B2.", false},
		{"Blocked by B2: the picnic.", false},
		{"Leave after B4.", true},
		{"Meet in room B2.", true},
		{"This needs B2 paper.", true},
		{"Leave after `B2`.", true},
		{"Leave after B20.", true},
	} {
		t.Run(c.note, func(t *testing.T) {
			for _, other := range []string{kept, again} {
				want := ""
				if c.merge {
					want = other + c.note + "\n"
				}
				both(t, "trip.md", base, other, base+c.note+"\n", want)
			}
		})
	}
	both(t, "trip.md", base, shifted, base+"Leave after B3.\n", "")
	const reworded = "- B2 Rent a large van\n" + kept
	both(t, "trip.md", base, reworded, base+"Leave after B2.\n", reworded+"Leave after B2.\n")
	both(t, "trip.txt", base, kept, base+"Leave after B2.\n", kept+"Leave after B2.\n")
	const numbers = "- #12 Rent the van\n- #13 Print maps\n- #14 Lock up\n\nBring water.\n"
	const fewer = "- #13 Print maps\n- #14 Lock up\n\nBring water.\n"
	both(t, "trip.md", numbers, fewer, numbers+"Leave after #12.\n", "")
	both(t, "trip.md", numbers, fewer, numbers+"Leave after #13.\n", fewer+"Leave after #13.\n")
}

func TestMarkdownShortLinks(t *testing.T) {
	const text = "Doors open at six.\n\nBring a cup.\n"
	const old = "\n[menu]: /spring\n[^1]: Ask Ana.\n"
	const next = "\n[menu]: /autumn\n[^1]: Ask Ana.\n"
	const none = "\n[menu]: /spring\n"
	both(t, "a.md", text+old, text+next, "See the [menu].\n"+text+old, "")
	both(t, "a.md", text+old, text+next, "See the [menu](/spring).\n"+text+old, "See the [menu](/spring).\n"+text+next)
	both(t, "a.md", text+old, text+next, "See the \\[menu\\].\n"+text+old, "See the \\[menu\\].\n"+text+next)
	both(t, "a.md", text+old, text+next, "See the [list].\n"+text+old, "See the [list].\n"+text+next)
	both(t, "a.md", text+old, text+none, "Bring a chair.[^1]\n"+text+old, "")
	const reworded = "\n[menu]: /spring\n[^1]: Ask Bo.\n"
	both(t, "a.md", text+old, text+reworded, "Bring a chair.[^1]\n"+text+old, "Bring a chair.[^1]\n"+text+reworded)
}

func TestMarkdownLinkToHeading(t *testing.T) {
	const top = "# Garden\n\nOpen daily.\n\n## Hours\n\nNine to five.\n\n"
	const base = top + "## Fires & smoke\n\nAutumn only.\n"
	const renamed = top + "## Compost\n\nAutumn only.\n"
	link := func(rest, to string) string { return "See [here](#" + to + ").\n\n" + rest }
	both(t, "a.md", base, renamed, link(base, "fires--smoke"), "")
	both(t, "a.md", base, renamed, link(base, "hours"), link(renamed, "hours"))
	both(t, "a.md", base, renamed, link(base, "elsewhere"), link(renamed, "elsewhere"))
}

// The new kinds of citation must not hide one that was found before.
func TestMarkdownOldCitationsStay(t *testing.T) {
	const items = "- R3 Weigh case\n- R4 Prepare"
	const seal = "- R2 Collect seal\n"
	for _, c := range []struct{ what, base, ours, theirs, want string }{
		{"a full link to a note", "Pack a bag.\n\n[^docs]: /old\n", "Pack a bag.\n\n[^docs]: /new\n", "Pack a bag.\nRead [manual][^docs].\n\n[^docs]: /old\n", ""},
		{"a short link that went", "See [ref].\nPack a bag.\n\nMore.\n\n[ref]: /old\n", "See [ref].\nPack a bag.\n\nMore.\n\n[ref]: /new\n", "Pack a bag.\nUse [new][ref].\n\nMore.\n\n[ref]: /old\n", ""},
		{"one citation reworded, one new", seal + items + " (requires R2)\n- R5 File record", items + " (requires R2)\n- R5 File record", seal + items + " (R2)\n- R5 File record (R2)", ""},
		{"a citation reworded", seal + items + " (R2)", items + " (R2)", seal + items + " (requires R2)", items + " (requires R2)"},
		{"a link that starts an item", seal + "- [R2] docs\n" + items + "\n\n[R2]: /release\n", "- [R2] docs\n" + items + "\n\n[R2]: /release\n", seal + "- [R2] docs\n" + items + " (R2)\n\n[R2]: /release\n", ""},
		{"an id used again", seal + items + "\n\nEnd.\n", "- R2 Check passport\n- R9 Collect seal\n" + items + "\n\nEnd.\n", seal + items + "\n\nLeave after R2.\n", ""},
		{"ids in brackets", "- (A1) Prune\n- (A2) Fix fence\n- (A3) Paint shed\n- (A4) Lock up\n", "- (A1) Prune\n- (A3) Paint shed\n- (A4) Lock up\n", "- (A1) Prune\n- (A2) Fix fence\n- (A3) Paint shed\n- (A4) Lock up once (A2) is done\n", ""},
		{"a ticked box", "Pack.\n\nMore.\n\n[x]: /old\n", "Pack.\n\nMore.\n\n[x]: /new\n", "- [x] Buy tape\n\nPack.\n\nMore.\n\n[x]: /old\n", "- [x] Buy tape\n\nPack.\n\nMore.\n\n[x]: /new\n"},
		{"an indented example", "Pack.\n\nMore.\n\n[ref]: /old\n", "Pack.\n\nMore.\n\n[ref]: /new\n", "Pack.\n\n    Read [ref].\n\nMore.\n\n[ref]: /old\n", "Pack.\n\n    Read [ref].\n\nMore.\n\n[ref]: /new\n"},
		{"a heading with code", "Pack.\n\nMore.\n\n## Install `tool`\n", "Pack.\n\nMore.\n\n## Remove `tool`\n", "Read [steps](#install-tool).\nPack.\n\nMore.\n\n## Install `tool`\n", ""},
	} {
		t.Run(c.what, func(t *testing.T) { both(t, "a.md", c.base, c.ours, c.theirs, c.want) })
	}
}
