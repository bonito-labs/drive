package cli

import "testing"

func TestWindowsRenames(t *testing.T) {
	for local, want := range map[string]bool{
		`report`:              false,
		`.env`:                false,
		`.`:                   false,
		`..\report`:           false,
		`C:\docs\report`:      false,
		`\\?\C:\a.\report`:    false,
		`report.`:             true,
		`report `:             true,
		`report...`:           true,
		`report.\`:            true,
		`docs/report. `:       true,
		`sub.\only.txt`:       true,
		`//?/C:/a./report`:    true,
		`\\?\C:\docs\report.`: true,
		`\\?\C:\docs\note `:   true,
	} {
		if got := windowsRenames(local); got != want {
			t.Errorf("%q: %v", local, got)
		}
	}
}
