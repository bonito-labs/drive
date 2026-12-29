package server

import (
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/client"
	"github.com/bonito-labs/drive/web"
)

func getBlock(w http.ResponseWriter, r *http.Request, d api.Drive) error {
	q := readQuery(r)
	offset, length := q.number("offset", 0), q.number("length", -1)
	if q.err != nil {
		return q.err
	}
	body, err := d.ReadBlock(r.Context(), r.PathValue("hash"), offset, length)
	if err != nil {
		return err
	}
	defer body.Close()
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Cache-Control", "private, max-age=31536000, immutable")
	if _, err := io.Copy(w, body); err != nil {
		if r.Context().Err() == nil {
			slog.Error("sending a block", "error", err)
		}
		// Returning would end the reply as if it were whole.
		panic(http.ErrAbortHandler)
	}
	return nil
}

func putBlock(w http.ResponseWriter, r *http.Request, d api.Drive) error {
	if r.ContentLength > api.BlockSize {
		return readError(&http.MaxBytesError{Limit: api.BlockSize}, "")
	}
	data, err := io.ReadAll(http.MaxBytesReader(w, r.Body, api.BlockSize))
	if err != nil {
		return readError(err, "The block was cut off. Send it again.")
	}
	return done(w, d.PutBlock(r.Context(), r.PathValue("hash"), data))
}

func getFile(w http.ResponseWriter, r *http.Request, d api.Drive) error {
	q := readQuery(r)
	rev, download := q.number("rev", 0), q.flag("download")
	if q.err != nil {
		return q.err
	}
	var e api.Entry
	var err error
	if q.Has("id") {
		// A preview can outlive a move. The old path may now name a
		// different file from the same commit, with the same revision.
		if q.Get("id") == "" || rev <= 0 {
			return api.Errorf(api.CodeInvalid, "Give a file id and a positive revision.")
		}
		e, err = d.StatID(r.Context(), q.Get("id"))
	} else {
		e, err = d.Stat(r.Context(), r.PathValue("path"))
	}
	if err != nil {
		return err
	}
	m, err := d.Manifest(r.Context(), e.ID, rev)
	if err != nil {
		return err
	}
	h := w.Header()
	web.FileHeaders(h, e.Name, download)
	// A read by id must recheck the current name and access after a move.
	if rev != 0 && !q.Has("id") {
		h.Set("Cache-Control", "private, max-age=31536000, immutable")
	} else {
		h.Set("Cache-Control", "private, no-cache")
	}
	h.Set("ETag", `"`+m.Entry.CID+`"`)
	h.Set("Bonito-Rev", strconv.FormatInt(m.Entry.Rev, 10))
	h.Set("Bonito-Id", m.Entry.ID)

	broke, err := sendFile(w, r, d, m)
	if broke != nil && r.Context().Err() == nil {
		slog.Error("sending a file", "error", broke)
	}
	return err
}

// sendFile answers with the content that m lists, or the ranges of it asked for.
// err means nothing was sent, broke that the reply stopped short.
func sendFile(w http.ResponseWriter, r *http.Request, d api.Drive, m api.Manifest) (broke, err error) {
	if int64(len(m.Blocks)) != api.BlockCount(m.Entry.Size) {
		w.Header().Set("Cache-Control", "no-store")
		return nil, fmt.Errorf("manifest of %s has %d blocks for %d bytes", m.Entry.ID, len(m.Blocks), m.Entry.Size)
	}
	// Many small ranges answer with far more than the file.
	if strings.Count(r.Header.Get("Range"), ",") > 7 {
		r.Header.Del("Range")
	}
	file := &served{Reader: client.NewReader(r.Context(), d, m), header: w.Header()}
	defer file.Close()
	http.ServeContent(noStore{w}, r, "", time.Time{}, file)
	return file.err, nil
}

// served stops the reader where the reply ends, which ServeContent says only in
// Content-Length, so a range fetches nothing past itself.
type served struct {
	*client.Reader
	header  http.Header
	limited bool
	err     error
}

func (s *served) Read(p []byte) (int, error) {
	if !s.limited {
		s.limited = true
		if n, err := strconv.ParseInt(s.header.Get("Content-Length"), 10, 64); err == nil {
			at, _ := s.Seek(0, io.SeekCurrent)
			s.Limit(at + n)
		}
	}
	n, err := s.Reader.Read(p)
	if err != nil && err != io.EOF {
		s.err = err
	}
	return n, err
}

// noStore puts back the header that ServeContent drops when it refuses a range.
type noStore struct{ http.ResponseWriter }

func (w noStore) WriteHeader(status int) {
	if status >= http.StatusBadRequest {
		w.Header().Set("Cache-Control", "no-store")
	}
	w.ResponseWriter.WriteHeader(status)
}

// upload marks a failed read of a request body, so that a body cut short is
// never taken for the end of the file.
type upload struct{ io.ReadCloser }

var errUpload = errors.New("reading the upload failed")

func (u upload) Read(p []byte) (int, error) {
	n, err := u.ReadCloser.Read(p)
	if err != nil && err != io.EOF {
		var tooLarge *http.MaxBytesError
		if !errors.As(err, &tooLarge) {
			err = errUpload
		}
	}
	return n, err
}

func putFile(w http.ResponseWriter, r *http.Request, d api.Drive) error {
	q := readQuery(r)
	base := q.number("base", 0)
	if q.err != nil {
		return q.err
	}
	info, err := d.Info(r.Context())
	if err != nil {
		return err
	}
	if limit := info.Limits.MaxFileSize; limit > 0 && r.ContentLength > limit {
		return readError(&http.MaxBytesError{Limit: limit}, "")
	}
	if !info.Write {
		return api.Errorf(api.CodeForbidden, "This access is read only.")
	}
	body := r.Body
	if limit := info.Limits.MaxFileSize; limit > 0 {
		body = http.MaxBytesReader(w, body, limit)
	}
	content, err := api.Upload(r.Context(), d, upload{body})
	var tooLarge *http.MaxBytesError
	if errors.Is(err, errUpload) || errors.As(err, &tooLarge) {
		return readError(err, "The upload was cut off. Send the file again.")
	}
	if err != nil {
		return err
	}
	key := r.Header.Get("Bonito-Key")
	if key == "" {
		key = api.NewKey()
	}
	exec := false
	if now, err := d.Stat(r.Context(), r.PathValue("path")); err == nil {
		exec = now.Exec
	}
	result, err := d.Commit(r.Context(), api.CommitRequest{Key: key, Ops: []api.Op{{
		Kind: api.OpPut, Path: r.PathValue("path"), Base: base, Content: content, Exec: exec, OnConflict: api.OnConflict(q.Get("on_conflict")),
	}}})
	if err == nil && len(result.Results) != 1 {
		err = fmt.Errorf("a commit of one op had %d results", len(result.Results))
	}
	if err != nil {
		return err
	}
	return reply(w, result.Results[0], nil)
}
