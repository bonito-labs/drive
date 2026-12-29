package merge

import (
	"strings"
	"testing"
)

// edited applies one replacement to a text that has the old part once.
func edited(t *testing.T, text, old, new string) string {
	t.Helper()
	if strings.Count(text, old) != 1 {
		t.Fatalf("%q is not once in %q", old, text)
	}
	return strings.Replace(text, old, new, 1)
}

// An entry must not end up below a label that its author never saw.
func TestIntroduced(t *testing.T) {
	const (
		loose   = "# Kit\n\nDo not buy:\n\n- Pixel 4\n\n- Moto G\n\n- Nokia 3\n\nAccepted:\n\n- X1\n\n- T14\n"
		compact = "Buy:\n- milk\n- eggs\n- rice\nDo not buy:\n- peanut butter\n- prawns\n"
		boxes   = "# Jobs\n\nHouse:\n\n- [ ] Fix the tap\n\n- [ ] Paint the shed\n\n- [ ] Oil the gate\n"
		steps   = "# Jobs\n\nHouse:\n\n1. Fix the tap\n\n2. Paint the shed\n\n3. Oil the gate\n"
		twice   = "# Kit\n\n## Phones\n\nDo not buy:\n\n- Pixel 4\n\n- Moto G\n\n## Laptops\n\nDo not buy:\n\n- X1\n\n- T14\n"
		tables  = "**Free rooms**\n\nAs of May.\n\n| Room | Floor |\n|---|---|\n| Red | 1 |\n| Blue | 2 |\n\n| Desk | Owner |\n|---|---|\n| D1 | Kim |\n| D2 | Bo |\n"
		bold    = "# Vendors\n\n**Approved vendors**\n\nChecked by legal in May.\n\n- Acme\n- Birch\n- Cobalt\n\n**Contacts**\n\nAsk Kim.\n"
		mixed   = "**Buy**\n\nFor Sunday.\n\n- milk\n- eggs\nNever buy\n- nuts\n- prawns\n"
		updated = "# Trip\n\n**Last updated: 20 Dec**\n\nWe leave at nine.\n\n- tent\n- stove\n- lamp\n"
		faq     = "**Note**\n\nBring a lead.\n\nPay at the door.\n\nWe close at nine.\n\n- soup\n- bread\n"
		plain   = "# Cabin\n\nKim has the key\n\n- firewood\n- matches\n- coffee\n"
	)
	for _, c := range []struct {
		name, file, base string
		a, b             [2]string
		refuse           bool
	}{
		{"label over a loose list", "kit.md", loose, [2]string{"Do not buy:", "Approved:"}, [2]string{"- Nokia 3\n", "- Nokia 3\n\n- iPhone 8\n"}, true},
		{"label over the next loose list", "kit.md", loose, [2]string{"Accepted:", "Approved:"}, [2]string{"- Pixel 4\n", "- Pixel 4\n\n- iPhone 8\n"}, false},
		{"label taken away", "kit.md", loose, [2]string{"Do not buy:\n\n", ""}, [2]string{"- Nokia 3\n", "- Nokia 3\n\n- iPhone 8\n"}, true},
		{"text below a label", "kit.md", loose, [2]string{"Do not buy:\n", "Do not buy:\n\nAsk Kim first.\n"}, [2]string{"- Nokia 3\n", "- Nokia 3\n\n- iPhone 8\n"}, true},
		{"label of the list before", "shopping.txt", compact, [2]string{"Buy:\n- milk", "Buy on Saturday:\n- milk"}, [2]string{"- prawns\n", "- prawns\n- satay sauce\n"}, false},
		{"box ticked", "jobs.md", boxes, [2]string{"House:", "House and garden:"}, [2]string{"[ ] Oil", "[x] Oil"}, true},
		{"box added", "jobs.md", boxes, [2]string{"House:", "Dropped:"}, [2]string{"Oil the gate\n", "Oil the gate\n\n- [ ] Sweep\n"}, true},
		{"steps counted anew", "jobs.md", steps, [2]string{"House:", "House and garden:"}, [2]string{"2. Paint the shed\n\n3.", "2."}, true},
		{"entry from a list with the same label", "kit.md", twice, [2]string{"## Laptops\n\nDo not buy:", "## Laptops\n\nApproved:"}, [2]string{"- Moto G\n\n## Laptops\n\nDo not buy:\n\n- X1\n\n- T14\n", "## Laptops\n\nDo not buy:\n\n- X1\n\n- T14\n\n- Moto G\n"}, true},
		{"title of the table before", "rooms.md", tables, [2]string{"Free rooms", "Closed rooms"}, [2]string{"| D2 | Bo |\n", "| D2 | Bo |\n| D3 | Al |\n"}, false},
		{"next bold title", "vendors.md", bold, [2]string{"**Contacts**", "**People**"}, [2]string{"- Cobalt\n", "- Cobalt\n- Dune\n"}, false},
		{"text between a title and its list", "vendors.md", bold, [2]string{"Checked by legal in May.", "Checked by legal in June."}, [2]string{"- Cobalt\n", "- Cobalt\n- Dune\n"}, false},
		{"bold title of the list before", "shopping.txt", mixed, [2]string{"**Buy**", "**Buy today**"}, [2]string{"- prawns\n", "- prawns\n- satay sauce\n"}, false},
		{"bold line far above a list", "faq.md", faq, [2]string{"**Note**", "**Notice**"}, [2]string{"- bread\n", "- bread\n- cake\n"}, false},
		{"bold date", "trip.md", updated, [2]string{"20 Dec", "26 Dec"}, [2]string{"- lamp\n", "- lamp\n- rope\n"}, false},
		{"line without marks", "cabin.md", plain, [2]string{"Kim has", "Bo has"}, [2]string{"- coffee\n", "- coffee\n- blankets\n"}, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			ours := edited(t, c.base, c.a[0], c.a[1])
			want := ""
			if !c.refuse {
				want = edited(t, ours, c.b[0], c.b[1])
			}
			both(t, c.file, c.base, ours, edited(t, c.base, c.b[0], c.b[1]), want)
		})
	}
}
