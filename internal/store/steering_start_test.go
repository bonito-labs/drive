package store

import (
	"slices"
	"testing"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/apitest"
)

func TestStartSteering(t *testing.T) {
	open := suite(fresh(t))
	person := func(name string) api.Drive {
		return open(t, apitest.Grant{Actor: api.Actor{User: "usr_" + name, Name: name}})
	}
	freshReader, following, writer := person("Ann"), person("Bo"), person("Cy")
	check := func(d api.Drive, want ...string) {
		t.Helper()
		news, err := d.(api.Steering).SteeringNews(t.Context())
		must(t, err)
		var got []string
		for _, c := range news.Changes {
			got = append(got, c.Entry.Path)
		}
		if !slices.Equal(got, want) {
			t.Fatalf("got %q, want %q", got, want)
		}
	}

	check(following) // The first status on an empty drive starts at zero.
	must(t, commitOps(writer, note("docs/CLAUDE.md")))
	shown, err := writer.Info(t.Context())
	must(t, err)
	// This change lands after the listing, before the mount reports it.
	must(t, commitOps(writer, note("tools/AGENTS.md")))
	now, err := writer.Info(t.Context())
	must(t, err)
	for _, d := range []api.Drive{freshReader, following} {
		start := d.(api.SteeringStarter)
		must(t, start.StartSteering(t.Context(), shown.Seq))
		must(t, start.StartSteering(t.Context(), now.Seq))
	}
	check(freshReader, "tools/AGENTS.md")
	check(following, "tools/AGENTS.md", "docs/CLAUDE.md")
	must(t, freshReader.(api.Steering).SawSteering(t.Context(), now.Seq))
	check(freshReader)
}
