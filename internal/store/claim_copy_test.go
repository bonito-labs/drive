package store

import "testing"

// A provisional browser belongs to the server whose setup code it used.
// Copying the database must not promote that browser to a permanent device.
func TestBrowserSetupStaysLocal(t *testing.T) {
	for _, kind := range []string{"backup", "replica", "shared"} {
		t.Run(kind, func(t *testing.T) {
			dir := t.TempDir()
			original := open(t, dir)
			defer original.Close()
			owner, err := original.SetupWithBrowser(bg, "Owner", "server")
			must(t, err)
			cookie, err := original.ClaimBrowser(bg, "unconfirmed")
			must(t, err)
			var copied *Store
			switch kind {
			case "backup":
				backup := t.TempDir()
				_, err := original.Backup(bg, backup, true)
				must(t, err)
				copied = open(t, backup)
				// A backup must not interfere with setup on the live drive.
				_, err = original.SessionAccount(cookie, "")
				must(t, err)
			case "replica":
				r := replica(t, t.TempDir(), ReplicaOptions{})
				k := connect(t, original, r, nil, quick)
				l := leader{t: t, s: original}
				l.caughtUp(k, r)
				k.stop()
				must(t, original.Close())
				must(t, r.TakeOver(bg, Settings{}))
				copied = open(t, r.dir)
			case "shared":
				must(t, original.Close())
				copied, err = openEnd(dir, newBucket().line(), nil)
				must(t, err)
			}
			defer copied.Close()
			if pending, err := copied.BrowserSetupPending(bg); err != nil || pending {
				t.Fatalf("setup still available: %v, %v", pending, err)
			}
			if _, err := copied.SessionAccount(cookie, ""); err == nil {
				t.Fatal("copied an unconfirmed session")
			}
			if count(t, copied, "sessions") != 0 || count(t, copied, "tokens") != 1 {
				t.Fatal("expected only the server's original owner device")
			}
			_, err = copied.Account(owner.Secret, "")
			must(t, err)
		})
	}
}
