package history

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/apitest"
)

func TestAppendEvidenceExactBatch(t *testing.T) {
	d := newDrive(t)
	const path, header, batch = "results.csv", "worker,status\n", "one,ok\ntwo,ok\n"
	d.write(path, header)
	id := d.entry(path).ID
	writer := d.as(robot)
	writer.write(path, "WORKER,status\n"+batch) // same size, different prefix
	d.write(path, header)
	d.as(api.Actor{User: robot.User, Session: "other"}).write(path, header+batch)
	writer.write(path, header+batch+batch+"extra\n")
	writer.write(path, "unfinished")
	writer.write(path, "unfinished"+batch)
	writer.write(path, header)
	put := func(path, text string, base int64) api.Op {
		return api.Op{Kind: api.OpPut, Path: path, Base: base, Content: &api.Content{Size: int64(len(text)), Inline: []byte(text)}}
	}
	writer.commit(put(path, header+batch, d.entry(path).Rev), put("also", "x", 0))
	first := writer.write(path, header+batch+batch)
	second := writer.write(path, header+batch+batch+batch)
	for _, lines := range []string{batch, strings.TrimSuffix(batch, "\n")} {
		got, err := CheckAppend(t.Context(), d, id, 1, robot.User, robot.Session, []byte(lines))
		if err != nil || !got.Complete || got.Through != second || !slices.Equal(got.Matches, []int64{first, second}) {
			t.Fatalf("exact batch: %+v, %v", got, err)
		}
	}
}

type partialAppendHistory struct {
	api.Drive
	page   int
	repeat bool
}

func (d *partialAppendHistory) History(ctx context.Context, opt api.HistoryOptions) (api.ChangePage, error) {
	d.page++
	if d.repeat {
		opt.Before, opt.Limit = 0, 2
	} else if d.page == 1 {
		return api.ChangePage{Next: opt.Before - 1, More: true}, nil
	}
	return d.Drive.History(ctx, opt)
}

func TestAppendEvidenceIncomplete(t *testing.T) {
	mem := apitest.NewMem("test")
	d := &drive{T: t, Drive: mem.Open(apitest.Grant{Actor: robot})}
	d.write("in/log", "")
	id := d.entry("in/log").ID
	base := d.entry("in/log").Rev
	d.write("in/log", "x\n")
	d.write("in/log", "x\nx\n")
	for _, repeat := range []bool{false, true} {
		partial := &partialAppendHistory{Drive: d, repeat: repeat}
		got, err := CheckAppend(t.Context(), partial, id, base, robot.User, robot.Session, []byte("x"))
		want := base + 1
		if repeat {
			want = base + 2
		}
		if err != nil || got.Complete || !slices.Equal(got.Matches, []int64{want}) || partial.page > maxAppendPages {
			t.Fatalf("repeat %v: %+v, %v after %d pages", repeat, got, err, partial.page)
		}
	}
	scoped := mem.Open(apitest.Grant{Prefix: "in"})
	got, err := CheckAppend(t.Context(), scoped, id, base, robot.User, robot.Session, []byte("x"))
	if err != nil || got.Complete || len(got.Matches) != 0 {
		t.Fatalf("folder access: %+v, %v", got, err)
	}
}

func TestAppendEvidenceLimit(t *testing.T) {
	d := newDrive(t).as(robot)
	d.write("log", "")
	for i := range maxAppendChecks + 1 {
		d.write("log", strings.Repeat("x\n", i+1))
	}
	got, err := CheckAppend(t.Context(), d, d.entry("log").ID, 1, robot.User, robot.Session, []byte("x"))
	if err != nil || got.Complete || len(got.Matches) != maxAppendChecks || got.Matches[0] != 2 {
		t.Fatalf("bounded search: %+v, %v", got, err)
	}
}

func TestAppendEvidenceInvalidBatch(t *testing.T) {
	for _, lines := range []string{"", "\xff", "a\x00b", strings.Repeat("a", api.MaxInline)} {
		if _, err := CheckAppend(t.Context(), nil, "id", 1, "alice", "alpha", []byte(lines)); err == nil {
			t.Errorf("accepted invalid batch of length %d", len(lines))
		}
	}
}
