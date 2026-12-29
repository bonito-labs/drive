package history

import (
	"context"
	"fmt"
	"testing"

	"github.com/bonito-labs/drive/internal/api"
)

type writerPages struct {
	api.Drive
	sizes []int
}

func (w *writerPages) History(ctx context.Context, opt api.HistoryOptions) (api.ChangePage, error) {
	page, err := w.Drive.History(ctx, opt)
	w.sizes = append(w.sizes, len(page.Changes))
	return page, err
}

func TestWriterStartsWithAShortPage(t *testing.T) {
	d := realDrives(t)(t)
	for i := range 60 {
		d.write("progress", fmt.Sprint(i))
	}
	writer := d.entry("progress")
	check := func(pages int) {
		t.Helper()
		w := &writerPages{Drive: d}
		got, err := Inputs(t.Context(), w, writer.ID, 0)
		if err != nil || got.Entry != writer || len(got.Inputs) != 0 || len(w.sizes) != pages || w.sizes[0] != 20 {
			t.Fatalf("writer %d, want %d, pages %v: %v", got.Entry.Rev, writer.Rev, w.sizes, err)
		}
	}
	check(1)
	// A longer run of identical bytes must still find the original writer.
	for i := range 45 {
		d.commit(api.Op{Kind: api.OpPut, Path: writer.Path, Base: d.entry(writer.Path).Rev, Exec: i%2 == 0, Content: &api.Content{Size: 2, Inline: []byte("59")}})
	}
	check(2)
}

func TestWriterAcrossEmptyHistoryPage(t *testing.T) {
	d := newDrive(t)
	d.write("a", "one")
	d.write("hidden", "two")
	a := d.entry("a")
	for _, stuck := range []bool{false, true} {
		pages := &blankHistory{Drive: d, stuck: stuck}
		got, err := Inputs(t.Context(), pages, a.ID, 0)
		if pages.pages != 2 || !stuck && (err != nil || got.Entry != a) || stuck && err == nil {
			t.Fatalf("stuck=%t: got %v after %d pages, err=%v", stuck, got.Entry, pages.pages, err)
		}
	}
}
