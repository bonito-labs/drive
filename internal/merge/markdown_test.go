package merge

import "testing"

func TestMarkdownLinkTarget(t *testing.T) {
	const old = "\n[Main Desk]: /central\n"
	const next = "\n[Main Desk]: /harbor\n"
	const line = "- Pack a bag.\n"
	const link = "- Collect badges at the [desk][main  desk].\n"
	const extra = "- Return spare bags.\n"
	both(t, "guide.md", line+old, line+next, line+link+old, "")
	both(t, "guide.md", line+old, line+next, line+extra+old, line+extra+next)
	both(t, "guide.md", line+old, line+next, line+"- [desk][other]\n"+old, line+"- [desk][other]\n"+next)
	both(t, "guide.md", link+old, link+next, link+extra+old, link+extra+next)
	const title = "\n[Main Desk]: /central \"Info\"\n"
	both(t, "guide.md", line+old, line+title, line+link+old, line+link+title)
	const sample = "- Write `[desk][main desk]`.\n"
	both(t, "guide.md", line+old, line+next, line+sample+old, line+sample+next)
	const code = "~~~\n" + link + "~~~\n"
	both(t, "guide.md", line+old, line+next, line+code+old, line+code+next)
	both(t, "guide.txt", line+old, line+next, line+link+old, line+link+next)
}

func TestMarkdownListReference(t *testing.T) {
	const first = "- R2 Collect seal\n"
	const middle = "- R3 Weigh case\n"
	const last = "- R5 File record"
	const base = first + middle + last
	const remaining = middle + last
	both(t, "route.md", base, remaining, base+" (R2 must be complete)", "")
	for _, suffix := range []string{" (R3 must be complete)", " (R20 must be complete)", " near R2", " [Manual](R2)", " (`R2`)"} {
		both(t, "route.md", base, remaining, base+suffix, remaining+suffix)
	}
	const cite = " (R2)"
	both(t, "route.md", base+cite, remaining+cite, base+cite+".", remaining+cite+".")
	const revised = "- R2 Collect blue seal\n"
	both(t, "route.md", base, revised+remaining, base+cite, revised+remaining+cite)
	const duplicate = "- R2 Check seal\n"
	both(t, "route.md", first+duplicate+remaining, remaining, first+duplicate+remaining+cite, remaining+cite)
	both(t, "route.md", first+middle, middle, first+middle+"Notes (R2)\n", middle+"Notes (R2)\n")
}

func TestMarkdownNewReference(t *testing.T) {
	const line = "- Pack a bag.\n"
	const old = "\n[Main Desk]: /central\n[Exit]: /exit\n"
	const next = "\n[Main Desk]: /harbor\n[Exit]: /exit\n"
	const removed = "\n[Exit]: /exit\n"
	for _, c := range []struct{ name, edit, use string }{
		{"removed", removed, "[desk][main desk]"},
		{"collapsed", next, "[main  desk][]"},
		{"removed collapsed", removed, "[main desk][]"},
	} {
		t.Run(c.name, func(t *testing.T) {
			both(t, "guide.md", line+old, line+c.edit, line+"- "+c.use+"\n"+old, "")
		})
	}
	for _, edit := range []string{next, removed} {
		for _, use := range []string{"[Exit][]", "[main desk][exit]", "[main desk](/central)", "`[main desk][]`", "Return the bag."} {
			add := "- " + use + "\n"
			both(t, "guide.md", line+old, line+edit, line+add+old, line+add+edit)
		}
	}
}

func TestMarkdownParentheticalID(t *testing.T) {
	const kept = "- PK-13 Weigh case\n- PK-15 File record"
	const base = "- PK-12 Collect seal\n" + kept
	for _, suffix := range []string{" (requires PK-13)", " (requires PK-120)", " (requires `PK-12`)", " [Manual](PK-12)"} {
		both(t, "route.md", base, kept, base+suffix, kept+suffix)
	}
	both(t, "route.md", base, kept, base+" (requires PK-12)", "")
}
