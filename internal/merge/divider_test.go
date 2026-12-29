package merge

import "testing"

func TestTableDivider(t *testing.T) {
	for _, tc := range []struct{ name, base, a, b, want string }{
		{"both remove the divider", "item\nrose\nred\n*\nblue\n", "item\nrose\nred\nblue\ngreen\n", "item\npink\nred\nblue\n", "item\npink\nred\nblue\ngreen\n"},
		{"blank header and new row", "item\nred\nblue\n", "\nred\nblue\n", "item\nred\nblue\ngreen\n", ""},
		{"new header and removed row", "item\nred\nblue\n", "place\nred\nblue\n", "item\nred\n", ""},
		{"agreed new header", "item\nred\nblue\ngray\n", "color\nred\nblue\npink\n", "color\nred\nblue\ngray\n", "color\nred\nblue\npink\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, pair := range [][2]string{{tc.a, tc.b}, {tc.b, tc.a}} {
				got, why := merge("items.csv", []byte(tc.base), []byte(pair[0]), []byte(pair[1]))
				if why == broken || (why == "") != (tc.want != "") || string(got) != tc.want {
					t.Errorf("first %q, second %q: got %q (%s), want %q", pair[0], pair[1], got, why, tc.want)
				}
			}
		})
	}
}
