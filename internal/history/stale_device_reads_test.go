package history

import (
	"testing"

	"github.com/bonito-labs/drive/internal/api"
)

func TestStaleDeviceReadsWithoutSession(t *testing.T) {
	for name, makeDrive := range map[string]func(*testing.T) *drive{"memory": newDrive, "store": realDrives(t)} {
		t.Run(name, func(t *testing.T) {
			d := makeDrive(t)
			if name == "memory" {
				device := ada
				device.Kind = api.DeviceToken
				d = d.as(device)
			}
			d.write("data/result", "one")
			d.made("reports/summary", "check", "data/result")
			written := d.entry("reports/summary")
			if written.Actor.Kind != api.DeviceToken || written.Actor.Session != "" {
				t.Fatal(written.Actor)
			}
			d.write("reports/notes", "unrelated")
			check := func(changed bool) {
				t.Helper()
				c := &counted{Drive: d}
				r, err := StaleWith(t.Context(), c, StaleOptions{Folder: "reports", All: true})
				if err != nil || !r.Checked || r.More || len(c.commits) != 1 || c.commits[0] != written.Rev {
					t.Fatalf("checked=%t more=%t commits=%v err=%v", r.Checked, r.More, c.commits, err)
				}
				if changed {
					if len(r.Outputs) != 1 || r.Outputs[0].Entry != written || len(r.Outputs[0].Inputs) != 1 || r.Outputs[0].Inputs[0].Rev != 1 {
						t.Fatalf("want original writer and input, got %+v", r.Outputs)
					}
				} else if len(r.Outputs) != 0 {
					t.Fatal(r.Outputs)
				}
			}
			check(false)
			d.move("data", "archive")
			d.commit(api.Op{Kind: api.OpPut, Path: written.Path, Base: written.Rev, Exec: true,
				Content: &api.Content{Size: 5, Inline: []byte("check")}})
			check(false)
			d.write("archive/result", "two")
			check(true)
			d.move("archive", "data")
			check(true)
			d.write(written.Path, "unrelated edit")
			d.stale("", 0, StaleOptions{Folder: "reports", All: true})
		})
	}
}
