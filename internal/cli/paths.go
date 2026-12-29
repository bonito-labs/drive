package cli

import (
	"cmp"
	"context"
	"errors"
	"slices"
	"strings"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/config"
	"github.com/bonito-labs/drive/internal/history"
	"github.com/bonito-labs/drive/internal/names"
)

// drivePicker reads DRIVE:PATH, as bonito prints it, where a command takes a
// path on a drive. drive is what --drive said, and server what --server said.
type drivePicker struct {
	env     Env
	command string
	server  string
	what    string // what drive stands for, when --drive did not say it
	drive   *string
	trashed *string                   // the argument that can mean something deleted
	found   map[string]*api.DriveInfo // nil: no drive of that name
}

// paths cuts the drive off every argument that names one, and makes c.drive
// that drive. It keeps the others, to suggest a spelling if nothing is there.
func (c *fileCall) paths(ctx context.Context, args ...*string) error {
	for _, arg := range args {
		c.typed = append(c.typed, *arg)
	}
	return (&drivePicker{env: c.env, command: c.flags.Name(), drive: &c.drive, trashed: c.trashed}).cut(ctx, args...)
}

func (c *fileCall) each(ctx context.Context, args []string) error {
	all := make([]*string, len(args))
	for i := range args {
		all[i] = &args[i]
	}
	return c.paths(ctx, all...)
}

// look finds the drive that name means to this sign-in, if it means one.
func (p *drivePicker) look(ctx context.Context, name string) (*api.DriveInfo, error) {
	if info, ok := p.found[name]; ok {
		return info, nil
	}
	spec, err := onDrive(p.server, name)
	if err != nil {
		return nil, err
	}
	var found *api.DriveInfo
	_, info, err := findAsCaller(ctx, p.env, spec)
	if err == nil {
		found = &info
	} else if !noSuchDrive(err) {
		return nil, err
	}
	if p.found == nil {
		p.found = map[string]*api.DriveInfo{}
	}
	p.found[name] = found
	return found, nil
}

// noSuchDrive tells a name that is no drive from a failure to find out.
func noSuchDrive(err error) bool {
	var several severalDrives
	if errors.As(err, &several) {
		return false
	}
	var refusal *api.Error
	if !errors.As(err, &refusal) {
		return true // the sign-ins here have no such server
	}
	switch refusal.Code {
	case api.CodeNotFound, api.CodeInvalid, api.CodeBadName, api.CodeForbidden:
		return true
	}
	return false
}

type namedPath struct {
	arg         *string
	name, path  string
	drive       *api.DriveInfo
	typed, keep string
	also        bool // keep is a drive's name too
}

func (p *drivePicker) cut(ctx context.Context, args ...*string) error {
	var named []namedPath
	var others []string
	for _, arg := range args {
		n, err := p.split(ctx, *arg)
		if err != nil {
			return err
		}
		if n == nil {
			others = append(others, *arg)
			continue
		}
		n.arg = arg
		named = append(named, *n)
	}
	if len(named) == 0 {
		return nil
	}
	given := *p.drive
	// Without a usual drive there is none to mistake a path for.
	base, err := p.look(ctx, given)
	var several severalDrives
	if given == "" && errors.As(err, &several) {
		err = nil // a path that names its drive needs no usual one
	}
	if err != nil || base == nil && given != "" {
		return err // opening --drive says what is wrong with it
	}
	kept := named[:0]
	for _, n := range named {
		literal, err := p.there(ctx, base, n.keep, n.arg == p.trashed)
		switch {
		case err != nil:
			return err
		case !literal:
			kept = append(kept, n)
		case given != "":
			others = append(others, *n.arg)
		default:
			here := clean(base.Name)
			return Usagef("%s can mean two things: what is in %s under that name, or %s on the drive %s. For the first add --drive %s. For the second type --drive %s %s.",
				clean(n.typed), here, clean(orTop(n.path)), clean(n.name), quote(here), quote(n.name), quote(orTop(n.path)))
		}
	}
	for _, n := range kept {
		switch {
		case given != "" && n.drive.ID != base.ID:
			return Usagef("%s and %s name different drives. Use one of them.", clean(cmp.Or(p.what, "--drive "+given)), clean(n.typed))
		case n.drive.ID != kept[0].drive.ID:
			return Usagef("%s and %s are on different drives. bonito %s works on one drive at a time.", clean(kept[0].typed), clean(n.typed), p.command)
		case len(others) > 0 && (base == nil || n.drive.ID != base.ID):
			return Usagef("%s names the drive %s, but %s does not. Write %s, or use --drive %s for all of them.",
				clean(n.typed), clean(n.name), clean(others[0]), clean(quote(n.name+":"+others[0])), quote(n.name))
		}
	}
	for _, n := range kept {
		if n.also {
			rest := strings.TrimPrefix(n.typed, n.keep)
			return Usagef("%s can mean two things: the drive %s, or %s on the drive %s. For the drive type %s. For the other type --drive %s %s.",
				clean(n.typed), clean(n.keep), clean(orTop(n.path)), clean(n.name), clean(quote(n.keep+":"+strings.TrimPrefix(rest, "/"))), quote(n.name), quote(orTop(n.path)))
		}
	}
	for _, n := range kept {
		*n.arg = n.path
		if *p.drive == "" {
			*p.drive = n.name
		}
	}
	return nil
}

// split reads one argument as DRIVE:PATH. A drive name may hold a colon, so
// the longest one wins. What starts with "./" or "/" is a path and no more.
func (p *drivePicker) split(ctx context.Context, arg string) (*namedPath, error) {
	if strings.HasPrefix(arg, "./") || strings.HasPrefix(arg, "/") {
		return nil, nil
	}
	for i := strings.LastIndexByte(arg, ':'); i > 0; i = strings.LastIndexByte(arg[:i], ':') {
		info, err := p.look(ctx, arg[:i])
		if err != nil {
			return nil, err
		}
		if info == nil {
			continue
		}
		keep := arg
		if slash := strings.IndexByte(arg[i:], '/'); slash >= 0 {
			keep = arg[:i+slash]
		}
		also, err := p.look(ctx, keep)
		if err != nil {
			return nil, err
		}
		return &namedPath{name: arg[:i], path: arg[i+1:], drive: info, typed: arg, keep: keep, also: also != nil}, nil
	}
	return nil, nil
}

// there reports whether something on the drive really is called name, or with
// trashed was so when it was deleted.
func (p *drivePicker) there(ctx context.Context, drive *api.DriveInfo, name string, trashed bool) (bool, error) {
	path, err := drivePath(name)
	if drive == nil || err != nil {
		return false, nil
	}
	spec, err := onDrive(p.server, *p.drive)
	if err != nil {
		return false, err
	}
	d, err := openDrive(ctx, p.env, spec)
	if err != nil {
		return false, err
	}
	_, err = d.Stat(ctx, path)
	if trashed && api.CodeOf(err) == api.CodeNotFound {
		gone, err := history.WentAway(ctx, d, path)
		return len(gone) > 0, err
	}
	switch api.CodeOf(err) {
	case api.CodeNotFound, api.CodeForbidden, api.CodeBadName:
		return false, nil
	}
	return err == nil, err
}

// newName refuses to write under a name that reads as a path on a drive that is
// not there, unless it was said which drive the name is for. typed is the
// argument before its drive was cut off, and arg after.
func (c *fileCall) newName(ctx context.Context, d api.Drive, typed, arg string) error {
	if c.given("drive") || typed != arg || strings.HasPrefix(typed, "./") || strings.HasPrefix(typed, "/") {
		return nil
	}
	path, err := drivePath(typed)
	if err != nil {
		return nil
	}
	parts := strings.Split(path, "/")
	i := slices.IndexFunc(parts, func(part string) bool { return strings.Contains(part, ":") })
	if i < 0 || i > 2 {
		return nil
	}
	name, _, _ := strings.Cut(parts[i], ":")
	if name == "" {
		return nil
	}
	drive, first := name, parts[0]
	if i > 0 { // SERVER/DRIVE:PATH or DRIVE/DRAFT:PATH, mistyped or not
		_, _, err := openAccount(ctx, c.env, parts[0])
		saved := err == nil
		if !saved {
			switch _, err := d.Stat(ctx, parts[0]); {
			case api.CodeOf(err) != api.CodeNotFound:
				return nil // a folder that is there
			case i == 1 && !c.likeDrive(ctx, parts[0]) && !c.likeDrive(ctx, name):
				return nil
			}
		}
		if i == 2 && !saved && !c.likeDrive(ctx, parts[1]) {
			return nil
		}
		drive, first = strings.Join(parts[:i], "/")+"/"+name, strings.Join(parts[:i+1], "/")
	}
	if _, err := d.Stat(ctx, first); api.CodeOf(err) != api.CodeNotFound {
		return nil // it is there, or writing says what is wrong
	}
	info, err := d.Info(ctx)
	if err != nil {
		return err
	}
	here := c.spelled(ctx, info)
	return api.Errorf(api.CodeNotFound, "there is no drive %s, so nothing was written. To use the name %s on %s, add --drive %s. bonito drive list shows the drives.",
		clean(drive), clean(path), clean(here), quote(here))
}

// likeDrive reports whether name is that of a saved server or a drive, or
// differs from one only in case or Unicode form.
func (c *fileCall) likeDrive(ctx context.Context, name string) bool {
	like := func(other string) bool { return names.Fold(other) == names.Fold(name) }
	if saved, err := config.Load(c.env.Getenv); err == nil && slices.ContainsFunc(saved.Servers, func(s config.Server) bool { return like(s.Name) }) {
		return true
	}
	account, _, err := openAsCaller(ctx, c.env, "")
	if err != nil {
		return false
	}
	drives, err := account.Drives(ctx)
	return err == nil && slices.ContainsFunc(drives, func(d api.DriveInfo) bool { return like(d.Name) })
}

// didYouMean adds DRIVE:PATH to a refusal that found nothing, when the path
// that was typed starts with the name of a drive.
func (c *fileCall) didYouMean(ctx context.Context, refused error) error {
	p := &drivePicker{env: c.env, drive: &c.drive}
	for _, typed := range c.typed {
		path, err := drivePath(typed)
		if err != nil || path == "" {
			continue
		}
		first, rest, _ := strings.Cut(path, "/")
		if info, err := p.look(ctx, first); err != nil || info == nil {
			continue
		}
		d, err := openDrive(ctx, c.env, c.drive)
		if err != nil {
			return refused
		}
		if _, err := d.Stat(ctx, path); api.CodeOf(err) != api.CodeNotFound {
			continue
		}
		return api.Errorf(api.CodeNotFound, "%s Did you mean %s?", message(refused), clean(quote(first+":"+rest)))
	}
	return refused
}

// draftPaths reads the paths that are picked from a draft. Its drive is the one
// that such a path may name.
func (c *fileCall) draftPaths(ctx context.Context, draft api.DriveInfo, args []string) error {
	parent := draft.Draft
	p := &drivePicker{env: c.env, command: c.flags.Name(), what: "the draft " + draft.Name, drive: &parent}
	all := make([]*string, len(args))
	for i := range args {
		all[i] = &args[i]
	}
	return p.cut(ctx, all...)
}

// spelled is the drive as DRIVE:PATH takes it, so that what is printed can be
// typed again.
func (c *fileCall) spelled(ctx context.Context, info api.DriveInfo) string {
	name := info.Name
	if info.Draft != "" {
		parent := (&drivePicker{env: c.env, drive: &c.drive})
		of, err := parent.look(ctx, info.Draft)
		if err != nil || of == nil {
			return info.ID
		}
		name = of.Name + "/" + name
	}
	full, err := c.fullName(name)
	if err != nil {
		return name
	}
	var several severalDrives
	if _, _, err := findAsCaller(ctx, c.env, full); info.Draft == "" && errors.As(err, &several) {
		if byID, err := c.fullName(info.ID); err == nil {
			return byID
		}
	}
	return full
}
