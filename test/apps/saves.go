//go:build unix

package apps

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"runtime"
	"syscall"
)

// saves runs five saves of one document and compares it after each. Every
// pattern does on disk what the editor it is named after does.
func saves(name string, save func(c *C, doc string, data []byte)) *check {
	return quick(name, func(c *C) {
		doc := "notes.txt"
		data := []byte("version 0\n")
		c.Write(doc, data)
		c.Must(os.Chmod(c.Path(doc), 0o755))
		for i := 1; i <= 5; i++ {
			old := data
			// Longer, then shorter, so a save that keeps a tail shows.
			data = fmt.Appendf(nil, "version %d\n%s", i, random([]int{0, 70_000, 100, 200_000, 10, 3000}[i]))
			c.Step("save %d over %d bytes", i, len(old))
			save(c, doc, data)
			c.Same(doc, data)
		}
		c.WantFile(doc, data)
	})
}

func (c *C) writeSync(rel string, data []byte, flag int) {
	f := c.open(rel, flag)
	c.write(f, data)
	c.Must(f.Sync())
	c.Must(f.Close())
}

const newFile = os.O_WRONLY | os.O_CREATE | os.O_EXCL

func (c *C) keepMode(rel string, mode fs.FileMode) { c.Must(os.Chmod(c.Path(rel), mode)) }

func (c *C) mode(rel string) fs.FileMode {
	info, err := os.Stat(c.Path(rel))
	c.Must(err)
	return info.Mode().Perm()
}

// only fails if the save left anything next to the document.
func only(check *check, names ...string) *check {
	work := check.work
	check.work = func(c *C) {
		work(c)
		c.WantNames("", names...)
	}
	return check
}

func saveChecks() []*check {
	return []*check{
		only(saves("vim-backup-rename", func(c *C, doc string, data []byte) {
			old, mode := c.Read(doc), c.mode(doc)
			// Vim first tries a probe file named like 4913.
			c.writeSync("4913", nil, newFile)
			c.remove("4913")
			c.writeSync("."+doc+".swp", []byte("swap"), newFile)
			c.rename(doc, doc+"~")
			c.writeSync(doc, data, newFile)
			c.keepMode(doc, mode)
			c.Same(doc+"~", old)
			c.remove(doc + "~")
			c.remove("." + doc + ".swp")
		}), "notes.txt"),
		only(saves("vim-backupcopy", func(c *C, doc string, data []byte) {
			old := c.Read(doc)
			before, err := os.Stat(c.Path(doc))
			c.Must(err)
			c.writeSync(doc+"~", old, newFile)
			c.writeSync(doc, data, os.O_WRONLY|os.O_TRUNC)
			after, err := os.Stat(c.Path(doc))
			c.Must(err)
			if !os.SameFile(before, after) {
				c.Errorf("writing in place gave the file another inode number")
			}
			c.Same(doc+"~", old)
			c.remove(doc + "~")
		}), "notes.txt"),
		only(saves("vscode-truncate", func(c *C, doc string, data []byte) {
			c.writeSync(doc, data, os.O_WRONLY|os.O_TRUNC)
		}), "notes.txt"),
		only(saves("vscode-atomic", func(c *C, doc string, data []byte) {
			mode := c.mode(doc)
			tmp := doc + ".vsctmp"
			c.writeSync(tmp, data, newFile)
			c.keepMode(tmp, mode)
			c.rename(tmp, doc)
		}), "notes.txt"),
		only(saves("nsdocument-swap", func(c *C, doc string, data []byte) {
			dir := "(A Document Being Saved By TextEdit)"
			tmp := dir + "/" + doc
			c.Must(os.Mkdir(c.Path(dir), 0o700))
			c.writeSync(tmp, data, newFile)
			old := c.Read(doc)
			switch err := swap(c.Path(tmp), c.Path(doc)); {
			case err == nil:
				c.Same(tmp, old)
				c.remove(tmp)
			case errno(err) == syscall.ENOTSUP || errno(err) == syscall.EINVAL || errno(err) == syscall.ENOSYS:
				// What AppKit does on a disk that cannot swap.
				if c.state.Notes == nil {
					c.Notef("swapping two files is refused (%v); a rename is used", err)
				}
				c.rename(tmp, doc)
			default:
				c.Fatalf("swap: %v", err)
			}
			c.remove(dir)
		}), "notes.txt"),
		only(saves("jetbrains-safe-write", func(c *C, doc string, data []byte) {
			old := c.Read(doc)
			c.writeSync(doc+"~", old, newFile)
			c.writeSync(doc, data, os.O_WRONLY|os.O_TRUNC)
			c.remove(doc + "~")
		}), "notes.txt"),
		only(saves("word", func(c *C, doc string, data []byte) {
			tmp, aside := "~WRD0001.tmp", "~WRL0002.tmp"
			c.writeSync("~$"+doc, []byte("owner"), newFile)
			c.writeSync(tmp, data, newFile)
			c.rename(doc, aside)
			c.rename(tmp, doc)
			c.remove(aside)
			c.remove("~$" + doc)
		}), "notes.txt"),
		only(saves("emacs", func(c *C, doc string, data []byte) {
			lockName, target := ".#"+doc, "someone@host.example.1234:1700000000"
			linked := os.Symlink(target, c.Path(lockName))
			if linked != nil {
				// Emacs writes a regular file where links do not work.
				if c.state.Notes == nil {
					c.Notef("lock symlinks are refused: %s", c.short(linked.Error()))
				}
				c.writeSync(lockName, []byte(target), newFile)
			} else if got, err := os.Readlink(c.Path(lockName)); err != nil || got != target {
				c.Fatalf("the lock link reads %q (%v)", got, err)
			}
			if err := os.Symlink(target, c.Path(lockName)); !errors.Is(err, fs.ErrExist) && linked == nil {
				c.Fatalf("a second lock link: %v, want file exists", err)
			}
			c.writeSync("#"+doc+"#", data, os.O_WRONLY|os.O_CREATE)
			mode, old := c.mode(doc), c.Read(doc)
			c.rename(doc, doc+"~")
			c.writeSync(doc, data, newFile)
			c.keepMode(doc, mode)
			c.Same(doc+"~", old)
			c.remove("#" + doc + "#")
			c.remove(lockName)
		}), "notes.txt", "notes.txt~"),
		only(saves("rsync-temp", func(c *C, doc string, data []byte) {
			tmp := "." + doc + ".Xy12Ab"
			c.writeSync(tmp, data, newFile)
			c.keepMode(tmp, 0o644)
			c.rename(tmp, doc)
		}), "notes.txt"),
		only(saves("git-lock", func(c *C, doc string, data []byte) {
			c.writeSync(doc+".lock", data, newFile)
			if _, err := os.OpenFile(c.Path(doc+".lock"), newFile, 0o644); !errors.Is(err, fs.ErrExist) {
				c.Fatalf("a second lock file: %v, want file exists", err)
			}
			c.rename(doc+".lock", doc)
		}), "notes.txt"),
		quick("vscode", func(c *C) {
			c.Skipf("VS Code on %s cannot save without a window; its patterns are vscode-truncate and vscode-atomic", runtime.GOOS)
		}),
	}
}
