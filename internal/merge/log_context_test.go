package merge

import "testing"

func TestInterruptedLogEntries(t *testing.T) {
	const base = "2026-10-09 10:00:00 Orders opened\n"
	const elm = "2026-10-09 10:01:00 Order from Elm\n"
	const pine = "2026-10-09 10:02:00 Order from Pine\n"
	const delivery = "2026-10-09 10:03:00 Delivery arrived\n"
	const unnamed = "2026-10-09 10:04:00 Confirmed by phone\n"
	const named = "2026-10-09 10:04:00 Elm confirmed by phone\n"
	const oak = "2026-10-09 10:04:00 Order from Oak\n"
	const lea = "2026-10-09 10:01:00 Entrée pour Léa.\n"
	const zoe = "2026-10-09 10:02:00 entrée  pour Zoé.\n"
	const signed = "2026-10-09 10:04:00 Signature de le\u0301a.\n"
	for _, c := range []struct{ what, ours, theirs, want string }{
		{"unnamed reply", elm + unnamed, pine, ""},
		{"named reply", elm + named, pine, base + elm + pine + named},
		{"similar name", elm + "2026-10-09 10:04:00 Elmwood called\n", pine, ""},
		{"normalized label", lea + "2026-10-09 10:04:00 Signature reçue\n", zoe, ""},
		{"normalized name", lea + signed, zoe, base + lea + zoe + signed},
		{"a longer interruption", elm + unnamed, pine + delivery, ""},
		{"an unrelated entry", elm + unnamed, delivery, base + elm + delivery + unnamed},
		{"another order", elm + oak, pine, base + elm + pine + oak},
		{"no interruption", pine + unnamed, elm, base + elm + pine + unnamed},
	} {
		t.Run(c.what, func(t *testing.T) {
			both(t, "calls.log", base, base+c.ours, base+c.theirs, c.want)
		})
	}
}

func TestDifferentPrizes(t *testing.T) {
	const base = "2026-10-04 15:00:00 Draw opened\n"
	const a = "2026-10-04 15:02:00 Iris won the apron\n"
	const b = "2026-10-04 15:03:00 Jo won the mug\n"
	both(t, "awards.log", base, base+a, base+b, base+a+b)
}

func TestInterruptedBaseEntry(t *testing.T) {
	const base = "2026-10-09 10:00:00 Requests opened\n2026-10-09 10:01:00 Request from Alix\n"
	const bea = "2026-10-09 10:02:00 Request from Bea\n"
	const delivery = "2026-10-09 10:03:00 Delivery arrived\n"
	const unnamed = "2026-10-09 10:04:00 Completed by phone\n"
	const named = "2026-10-09 10:04:00 Alix completed by phone\n"
	const cy = "2026-10-09 10:04:00 Request from Cy\n"
	for _, c := range []struct{ what, reply, added, want string }{
		{"unnamed reply", unnamed, bea, ""},
		{"named reply", named, bea, base + bea + named},
		{"multiple entries", unnamed, bea + delivery, ""},
		{"same pattern", cy, bea, base + bea + cy},
		{"unrelated entry", unnamed, delivery, base + delivery + unnamed},
	} {
		t.Run(c.what, func(t *testing.T) {
			both(t, "requests.log", base, base+c.reply, base+c.added, c.want)
		})
	}
}
