package gitio

import (
	"math"
	"strings"
	"testing"
)

func TestTrailersRoundTrip(t *testing.T) {
	for _, want := range []Trailers{
		{Seq: 1, Drive: "drv_mem", User: "u1"},
		{Seq: math.MaxInt64, Drive: "drv_mem", User: "u1", Session: "pair: s 9"},
		{Seq: 1, Drive: "dft_work", User: "u1", Session: strings.Repeat("é", 100)},
		{Seq: 2, Drive: "dft_work"}, // A draft update has no user.
	} {
		for _, message := range []string{"", "Fix it\n", "Subject\n\nBody\n\nBonito-Commit: 7\n\n"} {
			wantBody := strings.TrimRight(message, "\n")
			exported := want.Add(message)
			for _, git := range []string{exported, exported + "\n", strings.TrimSuffix(exported, "\n")} {
				body, got := Strip(git)
				if body != wantBody || got != want {
					t.Errorf("Strip(%q) = %q, %+v, want %q, %+v", git, body, got, wantBody, want)
				}
			}
		}
	}
}

func TestStripPreservesOrdinaryMessages(t *testing.T) {
	const (
		commit = "Bonito-Commit: 7"
		drive  = "Bonito-Drive: drv_mem"
		user   = "Bonito-User: u1"
		fields = "\n" + drive + "\n" + user
		block  = commit + fields
	)
	for _, paragraph := range []string{
		"", "Ordinary text", commit, commit + "\n" + drive, commit + "\n" + user,
		drive + "\n" + user, commit + "\nBonito-Session: mine",
		"Bonito-Commit: 0" + fields, "Bonito-Commit: -1" + fields,
		"Bonito-Commit: +7" + fields, "Bonito-Commit: 07" + fields,
		"Bonito-Commit: 7x" + fields, "Bonito-Commit: 9223372036854775808" + fields,
		commit + "\nBonito-Drive: \n" + user, commit + "\n" + drive + "\nBonito-User: ",
		commit + "\nBonito-Drive: bad id\n" + user, block + "\r", block + " extra text",
		commit + "\nBonito-Drive: dft_work\nBonito-User: \nBonito-Session: mine",
		commit + "\n" + user + "\n" + drive, commit + "\n\n" + drive + "\n" + user,
		block + "\n" + commit, block + "\n" + drive, block + "\n" + user,
		block + "\nBonito-Session: a\nBonito-Session: b", block + "\nBonito-Session: ",
		block + "\nBonito-Session: bad\tvalue", block + "\nBonito-Session: " + strings.Repeat("x", 201),
		"Subject\n" + block, block + "\nSigned-off-by: Sam", block + "\n\nBody",
	} {
		for _, message := range []string{paragraph, "Subject\n\n" + paragraph + "\n\n"} {
			if body, got := Strip(message); body != message || got != (Trailers{}) {
				t.Errorf("Strip(%q) = %q, %+v, want the original message and no trailers", message, body, got)
			}
		}
	}
}
