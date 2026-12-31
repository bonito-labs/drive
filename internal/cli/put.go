package cli

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/bulk"
	"github.com/bonito-labs/drive/internal/client"
	"github.com/bonito-labs/drive/internal/names"
)

const (
	maxFilesPerCommit  = 500
	maxInlinePerCommit = 8 << 20
)

// progressAfter is replaced in tests.
var progressAfter = 2 * time.Second

// upload is one file on its way to the drive.
type upload struct {
	local   string // "-" is stdin
	remote  string
	exec    bool
	modTime *time.Time
	there   *api.Entry // what is at remote now
}

type putOptions struct {
	base       int64
	hasBase    bool
	fileID     string
	replace    bool
	onConflict api.OnConflict
	message    string
	exec       bool
}

func init() {
	registerFiles("put", "Upload files", `Usage: bonito put [options] LOCAL|- [REMOTE]
       bonito put [options] LOCAL... FOLDER/
       bonito put -r [options] LOCALFOLDER [REMOTE]

  bonito put report.pdf reports/
  date | bonito put --replace - status/last-run.txt

If REMOTE is a folder that is there, or ends in "/", the upload goes inside it
under its own name. Otherwise REMOTE is the new name, also for a folder with -r.
Without REMOTE it goes to the top of the drive.

If a file is already there with other content, nothing is uploaded unless you
say --base or --replace. With "-" the content comes from stdin, and REMOTE is
the full path of the file.

Let other programs finish saving your files first. Bonito checks for changes
while reading, but both reads can see the same unfinished file.

What stays on your computer, such as .env, .git and node_modules, is refused if
you name it, and then nothing is uploaded. This includes the selected folder
itself, even when selected as ".". You can still choose a file such as
target/report.txt or .env.example.

  --base REV          replace revision REV at REMOTE. Files can share a rev.
                      Without --file-id, merge and copy can create a second
                      file at the old path after a move
  --file-id ID        with --base, never replace a different file at REMOTE.
                      Use the id and rev from the same bonito get --json.
                      With merge or copy, a deleted file can come back
  --replace           replace whatever is there; history keeps the old version
  --on-conflict HOW   when --base is out of date: refuse (the default), merge,
                      which refuses if it cannot merge, or copy, which then
                      keeps both files
  --exec              mark the file as a program
  -r                  upload a folder; links, empty folders and local-only files
                      (such as .git, .env, node_modules and target) are skipped
  -m MESSAGE          say why
`, func(flags *flag.FlagSet) fileRun {
		var o putOptions
		flags.Int64Var(&o.base, "base", 0, "")
		flags.StringVar(&o.fileID, "file-id", "", "")
		flags.BoolVar(&o.replace, "replace", false, "")
		how := flags.String("on-conflict", "refuse", "")
		flags.StringVar(&o.message, "m", "", "")
		flags.BoolVar(&o.exec, "exec", false, "")
		recursive := flags.Bool("r", false, "")
		return func(ctx context.Context, c *fileCall, args []string) (err error) {
			var sent sending
			defer func() { err = sent.stopped(ctx, err) }()
			o.hasBase = c.given("base")
			switch o.onConflict = api.OnConflict(*how); o.onConflict {
			case api.Refuse, api.Merge, api.Copy:
			default:
				return Usagef("--on-conflict must be refuse, merge or copy.")
			}
			switch {
			case len(args) == 0:
				return Usagef("give a file to upload, or - and a path.")
			case o.hasBase && o.replace:
				return Usagef("use --base or --replace, not both.")
			case o.hasBase && o.base < 0:
				return Usagef("--base cannot be negative.")
			case o.hasBase && (*recursive || len(args) > 2):
				return Usagef("--base is for one file. Use --replace for several.")
			case c.given("file-id") && o.fileID == "":
				return Usagef("--file-id is empty. Use the id from bonito get --json.")
			case o.fileID != "" && o.base == 0:
				return Usagef("--file-id needs --base with the rev from the same bonito get --json.")
			}
			locals, remote := args, ""
			if len(args) > 1 {
				locals, remote = args[:len(args)-1], args[len(args)-1]
			}
			for _, local := range locals {
				if local == "-" && (len(args) != 2 || *recursive) {
					return Usagef("with - give one path to save it as.")
				}
			}
			typed := remote
			if err := c.paths(ctx, &remote); err != nil {
				return err
			}
			target, err := drivePath(remote)
			if err != nil {
				return err
			}
			d, err := c.open(ctx)
			if err != nil {
				return err
			}
			if err := c.newName(ctx, d, typed, remote); err != nil {
				return err
			}
			sent.Drive, d = d, &sent
			in, _ := c.env.Stdin.(io.Writer)
			if typed := locals[0] == "-" && in != nil && isOutTerminal(in); !c.json && !typed && isOutTerminal(c.env.Stderr) {
				defer c.showProgress(&sent)()
			}
			into := target == "" || strings.HasSuffix(remote, "/")
			if !into {
				e, err := d.Stat(ctx, target)
				if err != nil && api.CodeOf(err) != api.CodeNotFound {
					return about(target, err)
				}
				into = err == nil && e.Kind == api.Folder
			}
			if !into && len(locals) > 1 {
				return Usagef("to upload several files, the last path must be a folder. End it in \"/\" to make one.")
			}
			var uploads []upload
			var skipped, kept int
			err = untilStopped(ctx, func() (err error) {
				uploads, skipped, kept, err = planUploads(findOwn(c.env), locals, target, into, *recursive)
				return err
			})
			if err != nil {
				return err
			}
			if skipped > 0 {
				fmt.Fprintf(c.env.Stderr, "Skipped %d local-only files, folders and links.\n", skipped)
			}
			if kept > 0 {
				fmt.Fprintf(c.env.Stderr, "Left out: %s (%d). They hold sign-ins and keys.\n", ownFolder, kept)
			}
			if len(uploads) == 0 {
				fmt.Fprintln(c.env.Stderr, "There are no files to upload.")
				return nil
			}
			if err := findExisting(ctx, d, uploads, target, *recursive); err != nil {
				// A spelling suggestion can point at a different file.
				if o.fileID != "" && api.CodeOf(err) == api.CodeNotFound {
					path := uploads[0].remote
					next := guardedPutHint(ctx, d, path, o.fileID)
					return api.Errorf(api.CodeNotFound, "There is no %s. Nothing was uploaded. %s", oneLine(path), next)
				}
				return err
			}
			if there := uploads[0].there; o.fileID != "" && there != nil && there.ID != o.fileID {
				path := uploads[0].remote
				next := guardedPutHint(ctx, d, path, o.fileID)
				return Exit(ExitConflict, fmt.Errorf("%s is not the file with that --file-id. Nothing was uploaded. %s", oneLine(path), next))
			}
			if *recursive {
				if err := untilStopped(ctx, func() error { return refuseChanged(o, uploads) }); err != nil {
					return err
				}
				return c.putMany(ctx, d, o, uploads)
			}
			return c.put(ctx, d, o, uploads)
		}
	})
}

func guardedPutHint(ctx context.Context, d api.Drive, path, id string) string {
	if hint := lookupMovedFileHint(ctx, d, path, id); hint != "" {
		return hint
	}
	return "Keep your edit and check where the original file is."
}

func lookupMovedFileHint(ctx context.Context, d api.Drive, path, id string) string {
	if now, err := d.StatID(ctx, id); err == nil {
		return movedFileHint(path, id, &now)
	}
	return ""
}

// A move can show up either before the upload or in the commit's refusal.
func movedFileHint(path, id string, now *api.Entry) string {
	if now == nil || now.ID != id || now.Kind != api.File || now.Path == "" || now.Path == path {
		return ""
	}
	if now.Deleted {
		return "The original file was deleted. Keep your edit and check the drive's trash."
	}
	return fmt.Sprintf("That file is now at %s. Read it there, then redo your change.", oneLine(now.Path))
}

// planUploads lists the local files and where each one goes.
func planUploads(own ownFolders, locals []string, target string, into, recursive bool) (all []upload, skipped, kept int, err error) {
	seen := map[string]bool{}
	add := func(u upload) error {
		var err error
		if u.remote, err = names.Clean(u.remote); err != nil {
			return fmt.Errorf("%q: %w", u.local, err)
		}
		if seen[u.remote] {
			return Usagef("two files would both be saved as %s.", u.remote)
		}
		seen[u.remote] = true
		all = append(all, u)
		return nil
	}
	for _, local := range locals {
		if local == "-" {
			if into {
				return nil, 0, 0, Usagef("with - give the full path of the file, not a folder.")
			}
			if err := refuseLocal(target, target, false); err != nil {
				return nil, 0, 0, err
			}
			if err := add(upload{local: local, remote: target}); err != nil {
				return nil, 0, 0, err
			}
			continue
		}
		if runtime.GOOS == "windows" && windowsRenames(local) {
			return nil, 0, 0, fmt.Errorf("%s: Windows can read a name that ends in a dot or a space as another one. Rename it. Nothing was uploaded.", oneLine(local))
		}
		info, err := os.Stat(local)
		if errors.Is(err, fs.ErrNotExist) {
			return nil, 0, 0, fmt.Errorf("There is no file %s on this computer.", local)
		}
		if err != nil {
			return nil, 0, 0, err
		}
		abs, err := filepath.Abs(local)
		if err != nil {
			return nil, 0, 0, err
		}
		if err := own.refuse(local); err != nil {
			return nil, 0, 0, err
		}
		if err := refuseLocal(local, filepath.Base(abs), len(locals) > 1); err != nil {
			if info.IsDir() && len(locals) == 1 {
				err = fmt.Errorf("%w From inside that folder you can send one file with bonito put report.txt docs/", err)
			}
			return nil, 0, 0, err
		}
		remote := target
		if into {
			remote = join(target, filepath.Base(abs))
		}
		if !info.IsDir() {
			if err := refuseLocal(remote, remote, false); err != nil {
				return nil, 0, 0, err
			}
			if err := add(localUpload(local, remote, info)); err != nil {
				return nil, 0, 0, err
			}
			continue
		}
		if !recursive {
			return nil, 0, 0, Usagef("%q is a folder. Use -r to upload it.", local)
		}
		root, err := walkRoot(local, info)
		if err != nil {
			return nil, 0, 0, err
		}
		err = filepath.WalkDir(root, func(file string, entry fs.DirEntry, err error) error {
			if err != nil || file == root {
				return err
			}
			rel, err := filepath.Rel(root, file)
			if err != nil {
				return err
			}
			rel = filepath.ToSlash(rel)
			switch {
			case names.Local(rel):
				skipped++
				if entry.IsDir() {
					return filepath.SkipDir
				}
			case own.hasEntry(file, entry):
				kept++
				if entry.IsDir() {
					return filepath.SkipDir
				}
			case unopenable(entry.Name()):
				return fmt.Errorf("%s: %s Nothing was uploaded.", oneLine(file), unopenableName)
			case entry.IsDir():
			case !entry.Type().IsRegular():
				skipped++
			default:
				info, err := entry.Info()
				if err != nil {
					return err
				}
				return add(localUpload(file, join(remote, rel), info))
			}
			return nil
		})
		if err != nil {
			return nil, 0, 0, err
		}
	}
	return all, skipped, kept, nil
}

// walkRoot follows a link selected as the folder, leaving links inside it
// for WalkDir to skip. On Windows EvalSymlinks can stop at a junction or
// expand a short name to one that opens a different folder.
func walkRoot(local string, named fs.FileInfo) (string, error) {
	if runtime.GOOS != "windows" {
		return filepath.EvalSymlinks(local)
	}
	root := filepath.Clean(local)
	for at, n := root, 0; ; n++ {
		info, err := os.Lstat(at)
		if err != nil {
			return "", err
		}
		if info.IsDir() || info.Mode()&(fs.ModeIrregular|fs.ModeSymlink) == 0 {
			break
		}
		if n == 64 {
			return "", fmt.Errorf("%s: too many links", oneLine(local))
		}
		next, err := os.Readlink(at)
		if err != nil {
			return "", err
		}
		if !filepath.IsAbs(next) {
			parent, err := filepath.Abs(filepath.Dir(at))
			if err != nil {
				return "", err
			}
			next = filepath.Join(parent, next)
		}
		at = filepath.Clean(next)
		if err := refuseLocal(local, filepath.Base(at), false); err != nil {
			return "", err
		}
	}
	// A trailing separator lets WalkDir enter the selected junction.
	if !os.IsPathSeparator(root[len(root)-1]) {
		root += string(os.PathSeparator)
	}
	walked, err := os.Stat(root)
	if err != nil {
		return "", err
	}
	if !os.SameFile(named, walked) {
		return "", fmt.Errorf("%s: That name opens a different folder. Nothing was uploaded.", oneLine(local))
	}
	return root, nil
}

// windowsRenames reports a path that Windows can open, or name, as another one.
// After \\?\ only the last name is at risk, as filepath.Abs still shortens it.
func windowsRenames(local string) bool {
	parts := strings.FieldsFunc(local, func(r rune) bool { return r == '\\' || r == '/' })
	if strings.HasPrefix(local, `\\?\`) && len(parts) > 0 {
		parts = parts[len(parts)-1:]
	}
	return slices.ContainsFunc(parts, func(name string) bool {
		return name != "." && name != ".." && strings.TrimRight(name, ". ") != name
	})
}

// refuseLocal refuses a file or folder that was named and that never goes into
// a drive. Only the last name counts, so that a report in a target folder can
// still be uploaded.
func refuseLocal(shown, p string, others bool) error {
	_, name := names.Split(p)
	if !names.Local(name) {
		return nil
	}
	next := ""
	if others {
		next = " Leave it out to upload the rest."
	}
	return fmt.Errorf("%s: Files and folders named %s stay on your computer. Nothing was uploaded.%s", oneLine(shown), oneLine(name), next)
}

func localUpload(local, remote string, info fs.FileInfo) upload {
	u := upload{local: local, remote: remote}
	if info.Mode().IsRegular() {
		modTime := info.ModTime()
		u.modTime, u.exec = &modTime, info.Mode()&0o111 != 0
	}
	return u
}

// findExisting notes what is already where the files are going.
func findExisting(ctx context.Context, d api.Drive, uploads []upload, target string, recursive bool) error {
	if !recursive {
		for i := range uploads {
			e, err := d.Stat(ctx, uploads[i].remote)
			switch {
			case err == nil:
				uploads[i].there = &e
			case api.CodeOf(err) != api.CodeNotFound:
				return about(uploads[i].remote, err)
			default:
				// The drive would refuse the new name, and say less about why.
				if hint := misspelt(ctx, d, uploads[i].remote, err); hint != err {
					return hint
				}
			}
		}
		return nil
	}
	there := map[string]api.Entry{}
	err := eachEntry(ctx, d, api.ListOptions{Folder: target, Recursive: true}, func(entries []api.Entry) error {
		for _, e := range entries {
			there[e.Path] = e
		}
		return nil
	})
	if err != nil {
		if api.CodeOf(err) != api.CodeNotFound {
			return err
		}
		if hint := misspelt(ctx, d, target, err); hint != err {
			return hint
		}
	}
	for i := range uploads {
		if e, ok := there[uploads[i].remote]; ok {
			uploads[i].there = &e
		}
	}
	return nil
}

// localCID is the content id the file would have on the drive.
func localCID(file string) (string, error) {
	f, err := os.Open(file)
	if err != nil {
		return "", err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return "", err
	}
	// One byte more than the file, so that a folder of small files is not read
	// through a 4 MiB buffer each.
	buf := make([]byte, min(info.Size()+1, api.BlockSize))
	var blocks []string
	size := int64(0)
	for {
		n, err := io.ReadFull(f, buf)
		if n > 0 {
			size += int64(n)
			blocks = append(blocks, api.HashBlock(buf[:n]))
		}
		if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
			return api.ContentID(size, blocks), nil
		}
		if err != nil {
			return "", err
		}
	}
}

func contentID(c *api.Content) string {
	blocks := c.Blocks
	if len(c.Inline) > 0 {
		blocks = []string{api.HashBlock(c.Inline)}
	}
	return api.ContentID(c.Size, blocks)
}

func refuseExisting(u upload, uploaded int) error {
	end := ""
	if uploaded == 0 {
		end = " Nothing was uploaded."
	}
	if u.there.Kind != api.File {
		return Exit(ExitConflict, fmt.Errorf("%s is a folder.%s", u.remote, end))
	}
	return Exit(ExitConflict, fmt.Errorf("%s is already there at rev %d. Use --base %d to replace the revision you read, or --replace to replace whatever is there.%s",
		u.remote, u.there.Rev, u.there.Rev, end))
}

func (c *fileCall) uploadedBefore(files int) {
	switch {
	case files == 1:
		fmt.Fprintln(c.env.Stderr, "1 file was uploaded before this.")
	case files > 1:
		fmt.Fprintf(c.env.Stderr, "%d files were uploaded before this.\n", files)
	}
}

// notListed keeps a list that could not be printed from reading as a failed upload.
func notListed(err error) error {
	if err == nil {
		return nil
	}
	return fmt.Errorf("The upload is done, but the result could not be printed: %w", err)
}

func (c *fileCall) put(ctx context.Context, d api.Drive, o putOptions, uploads []upload) error {
	if err := untilStopped(ctx, func() error { return refuseChanged(o, uploads) }); err != nil {
		return err
	}
	var ops []api.Op
	var reported error
	inline, uploaded := 0, 0
	flush := func() error {
		if len(ops) == 0 {
			return nil
		}
		done, err := c.commit(ctx, d, o.message, ops)
		if err != nil {
			c.uploadedBefore(uploaded)
			var stale *api.Error
			if o.fileID != "" && errors.As(err, &stale) && stale.Code == api.CodeStale {
				if hint := movedFileHint(ops[0].Path, o.fileID, stale.Current); hint != "" {
					return Exit(ExitConflict, fmt.Errorf("Could not save %s. %s", oneLine(ops[0].Path), hint))
				}
			}
			return err
		}
		ops, inline = nil, 0
		for _, r := range done.Results {
			if r.Outcome != api.Unchanged {
				uploaded++
			}
			if reported == nil {
				reported = c.report(r)
			}
		}
		return nil
	}
	for _, u := range uploads {
		var content *api.Content
		err := untilStopped(ctx, func() (err error) {
			content, err = c.send(ctx, d, u.local)
			return err
		})
		if err != nil {
			c.uploadedBefore(uploaded)
			if uploaded == 0 && len(uploads) > 1 && ctx.Err() == nil && api.CodeOf(err) != api.CodeUnavailable {
				fmt.Fprintln(c.env.Stderr, "Nothing was uploaded.")
			}
			if u.local == "-" {
				return about(u.remote, err)
			}
			return about(u.local, err)
		}
		op := api.Op{Kind: api.OpPut, Path: u.remote, Content: content, Exec: wantExec(u, o), ModTime: u.modTime, OnConflict: o.onConflict}
		switch {
		case o.hasBase:
			op.ID, op.Base = o.fileID, o.base
		case u.there == nil:
		case o.replace:
			op.Base = u.there.Rev
		case u.there.Kind != api.File || contentID(content) != u.there.CID || op.Exec != u.there.Exec:
			c.uploadedBefore(uploaded)
			return refuseExisting(u, uploaded)
		default:
			op.Base = u.there.Rev
		}
		if len(ops) == maxFilesPerCommit || inline+len(content.Inline) > maxInlinePerCommit {
			if err := flush(); err != nil {
				return err
			}
		}
		ops = append(ops, op)
		inline += len(content.Inline)
	}
	if err := flush(); err != nil {
		return err
	}
	return notListed(reported)
}

// refuseChanged refuses before anything is sent, so that a folder is not half
// uploaded.
func refuseChanged(o putOptions, uploads []upload) error {
	if o.hasBase || o.replace {
		return nil
	}
	for _, u := range uploads {
		if u.there == nil || u.local == "-" {
			continue
		}
		if u.there.Kind != api.File {
			return refuseExisting(u, 0)
		}
		cid, err := localCID(u.local)
		if err != nil {
			return err
		}
		if cid != u.there.CID || wantExec(u, o) != u.there.Exec {
			return refuseExisting(u, 0)
		}
	}
	return nil
}

// putMany sends the files of folders, many to a commit.
func (c *fileCall) putMany(ctx context.Context, d api.Drive, o putOptions, uploads []upload) error {
	var reported error
	result, err := bulk.Send(ctx, d, func(yield func(bulk.File, error) bool) {
		for _, u := range uploads {
			info, err := os.Stat(u.local)
			if err != nil {
				yield(bulk.File{}, err)
				return
			}
			f := bulk.File{Path: u.remote, Size: info.Size(), Exec: wantExec(u, o), ModTime: info.ModTime(),
				Open: func() (bulk.Source, error) { return os.Open(u.local) }}
			// Without --replace a base of 0 lets the server refuse what differs.
			if o.replace && u.there != nil {
				f.Base = u.there.Rev
			}
			if !yield(f, nil) {
				return
			}
		}
	}, bulk.Options{
		Message: o.message, Session: session(c.env), Reads: c.sources(ctx, d), OnConflict: o.onConflict,
		Commits: 1, MaxOps: maxFilesPerCommit, MaxBytes: maxInlinePerCommit, StopOnRefusal: true,
		Report: func(_ bulk.File, r api.OpResult) {
			if reported == nil {
				reported = c.report(r)
			}
		},
	})
	if err != nil && result.Files < len(uploads) {
		c.uploadedBefore(result.Files - result.Unchanged)
		if r := result.Refused; len(r) > 0 && !strings.Contains(r[0].Err.Error(), r[0].File.Path) {
			return about(r[0].File.Path, r[0].Err)
		}
		return err
	}
	return notListed(reported)
}

// wantExec keeps the mark of the file that is there when the local side cannot say.
func wantExec(u upload, o putOptions) bool {
	keep := (u.local == "-" || runtime.GOOS == "windows") && u.there != nil && u.there.Exec
	return o.exec || u.exec || keep
}

func (c *fileCall) send(ctx context.Context, d api.Drive, local string) (*api.Content, error) {
	if local == "-" {
		return api.Upload(ctx, d, c.env.Stdin)
	}
	f, err := os.Open(local)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return api.Upload(ctx, d, f)
	}
	content, err := client.Upload(ctx, d, f, info.Size())
	if err != nil {
		return nil, err
	}
	if now, err := f.Stat(); err != nil {
		return nil, err
	} else if now.Size() != info.Size() || !now.ModTime().Equal(info.ModTime()) {
		return nil, api.Errorf(api.CodeInvalid, "The file changed while it was being read. Try again.")
	}
	return content, nil
}

// untilStopped leaves do behind when ctx ends, as a read of a pipe or of a slow
// disk cannot be interrupted. What do sets may be read only if it returns nil.
func untilStopped(ctx context.Context, do func() error) error {
	done := make(chan error, 1)
	go func() { done <- do() }()
	select {
	case err := <-done:
		return err
	case <-ctx.Done():
		return ctx.Err()
	}
}

// sending remembers what became of the commits, to say so after a cancel.
type sending struct {
	api.Drive
	files  atomic.Int64
	bytes  atomic.Int64
	unsure []api.Op // sent, with no answer that settles it
	held   error    // waits for a person, who may still let it through
}

func (s *sending) Commit(ctx context.Context, req api.CommitRequest) (api.CommitResult, error) {
	if ctx.Err() != nil {
		return api.CommitResult{}, ctx.Err()
	}
	result, err := s.Drive.Commit(ctx, req)
	if err == nil {
		s.unsure = nil
		var saved int64
		for _, r := range result.Results {
			if r.Outcome != api.Unchanged {
				saved++
			}
		}
		s.files.Add(saved)
		for _, op := range req.Ops {
			s.bytes.Add(int64(len(op.Content.Inline)))
		}
	} else if code := api.CodeOf(err); code == api.CodeUnavailable || code == api.CodeInternal {
		var refusal *api.Error
		if len(s.unsure) == 0 && errors.As(err, &refusal) && refusal.Moving {
			return result, err // The server explicitly says it did nothing.
		}
		// Folder uploads retry the same commit. A later connection failure
		// cannot tell us whether an earlier attempt reached the server.
		if len(s.unsure) != 0 && code == api.CodeUnavailable {
			err = api.Errorf(code, "%s An earlier attempt may have saved this batch. Check the drive before trying again.", message(err))
		}
		s.unsure = req.Ops
	} else if code == api.CodeHeld {
		s.held = err
	}
	return result, err
}

func (s *sending) stopped(ctx context.Context, err error) error {
	switch {
	case ctx.Err() == nil || !errors.Is(err, context.Canceled):
		return err
	case s.held != nil:
		return s.held
	case len(s.unsure) == 1:
		return fmt.Errorf("Stopped while saving %s, so it may or may not be saved. Check before you try again.", oneLine(s.unsure[0].Path))
	case len(s.unsure) > 1:
		return fmt.Errorf("Stopped while saving %d files, so they may or may not be saved. Check before you try again.", len(s.unsure))
	case s.files.Load() > 0:
		return errors.New("Stopped before everything was uploaded.")
	}
	return errors.New("Stopped. Nothing was uploaded.")
}

func (s *sending) PutBlock(ctx context.Context, hash string, data []byte) error {
	err := s.Drive.PutBlock(ctx, hash, data)
	if err == nil {
		s.bytes.Add(int64(len(data)))
	}
	return err
}

// showProgress counts what the server has confirmed, on a line that is gone
// before anything else is printed.
func (c *fileCall) showProgress(s *sending) (stop func()) {
	live := newLive(c.env.Stderr)
	c.env.Stdout, c.env.Stderr = &overLine{c.env.Stdout, live}, &overLine{c.env.Stderr, live}
	wait := time.AfterFunc(progressAfter, func() {
		live.show(func() string {
			return fmt.Sprintf("Uploading: %s saved, %s sent", fileCount(int(s.files.Load())), readable(s.bytes.Load()))
		})
	})
	return func() {
		wait.Stop()
		live.stop()
	}
}

type overLine struct {
	w    io.Writer
	live *liveLine
}

func (o *overLine) Write(p []byte) (int, error) {
	o.live.mu.Lock()
	defer o.live.mu.Unlock()
	o.live.clear()
	return o.w.Write(p)
}
