package cli

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/bonito-labs/drive/internal/mount"
	"github.com/bonito-labs/drive/internal/mount/vfs"
)

const pretendMounts = "BONITO_TEST_PRETEND_MOUNT"

// pretendProcess is a mount process that puts nothing in the folder. The rest
// of bonito starts it, asks it and stops it as it does the real one.
func pretendProcess() int {
	var plan spawned
	if err := json.NewDecoder(os.Stdin).Decode(&plan); err != nil {
		return 1
	}
	reply := func(out spawnReply) {
		json.NewEncoder(os.Stdout).Encode(out)
		os.Stdout.Close()
	}
	r := plan.mountRecord
	r.state = plan.State
	lock, err := vfs.Lock(filepath.Join(r.state, "files"))
	if err != nil {
		reply(spawnReply{Error: err.Error(), Busy: true})
		return 1
	}
	release := sync.OnceFunc(func() { lock.Close() })
	defer release()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return 1
	}
	r.PID, r.Address, r.Key = os.Getpid(), listener.Addr().String(), "key"
	r.Instance = "started " + time.Now().Format(time.RFC3339Nano)
	state := mountState{Folder: r.Folder, Server: r.Server, Drive: r.Drive, Steering: &steeringNote{}, AppendLogs: r.AppendLogs}
	stopped := make(chan struct{})
	server := &http.Server{Handler: control(r.Key, func() mountState { return state }, func(stopRequest) stopReply {
		ended := r
		ended.PID, ended.Address, ended.Key, ended.Instance = 0, "", "", ""
		if err := ended.save(); err != nil {
			return stopReply{Error: err.Error()}
		}
		// A real mount closes its journal before acknowledging the stop.
		// The HTTP server may still be shutting down when the next mount starts.
		release()
		close(stopped)
		return stopReply{}
	})}
	go server.Serve(listener)
	if err := r.save(); err != nil {
		return 1
	}
	started := state
	started.Instance = r.Instance
	reply(spawnReply{State: started})
	select {
	case <-stopped:
	case <-time.After(time.Minute):
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	server.Shutdown(ctx)
	return 0
}

func TestMountInstance(t *testing.T) {
	t.Setenv(pretendMounts, "1")
	mountInstances(t)
}

// Real mounts, with BONITO_TEST_MOUNT=1.
func TestRealMountInstance(t *testing.T) {
	if os.Getenv("BONITO_TEST_MOUNT") == "" {
		t.Skip("BONITO_TEST_MOUNT is not set")
	}
	mountInstances(t)
}

func mountInstances(t *testing.T) {
	showFolders(t)
	t.Setenv("BONITO_NOBROWSE", "1")
	computerHere := func() (c computer, folder string) {
		c = newComputer(t)
		// On a disk that ignores case, ~/Bonito would be the BONITO_HOME here.
		c["HOME"] = filepath.Join(c["HOME"], "me")
		folder = filepath.Join(c["HOME"], "Bonito", "Drive")
		t.Cleanup(func() {
			c.run("unmount", "--all", "--force")
			if on, _ := mount.Mounted(folder); on {
				t.Errorf("%s was still mounted", folder)
				mount.Detach(context.Background(), folder, true)
			}
		})
		return c, folder
	}
	// instance is empty only when the answer does not name one at all.
	instance := func(out string) string {
		t.Helper()
		var got struct {
			ID     *string `json:"mount_instance"`
			Folder string
		}
		if err := json.Unmarshal([]byte(out), &got); err != nil || got.Folder == "" || got.ID != nil && *got.ID == "" {
			t.Fatalf("%s %v", out, err)
		}
		if got.ID == nil {
			return ""
		}
		return *got.ID
	}

	a, folder := computerHere()
	out := a.ok(t, "up", "--json").out
	first := instance(out)
	if first == "" || !strings.Contains(out, `"server_instance"`) || !strings.Contains(out, `"steering"`) && os.Getenv(pretendMounts) != "" {
		t.Fatalf("up that starts all: %s", out)
	}
	out = a.ok(t, "up", "--json").out
	if instance(out) != "" || strings.Contains(out, `"server_instance"`) || strings.Contains(out, `"steering"`) {
		t.Errorf("up that finds all: %s", out)
	}
	if out := a.ok(t, "mount", "--json", "Drive").out; instance(out) != "" {
		t.Errorf("mount that finds it: %s", out)
	}
	if out := a.ok(t, "status", "--json").out; strings.Contains(out, first) || strings.Contains(out, "mount_instance") {
		t.Errorf("status: %s", out)
	}

	if r := a.run("unmount", "--if-instance="+first+"x", "--keep", "--", folder); r.status == 0 || !strings.Contains(r.errOut, "Cannot verify") {
		t.Errorf("%+v", r)
	}
	a.ok(t, "unmount", "--if-instance="+first, "--keep", "--", folder)

	// Of two commands at once, the one that started it learns the instance.
	outs := make([]string, 2)
	var wg sync.WaitGroup
	for i := range outs {
		wg.Go(func() { outs[i] = a.run("mount", "--json", "Drive").out })
	}
	wg.Wait()
	one, two := instance(outs[0]), instance(outs[1])
	second := one + two
	if (one == "") == (two == "") || second == first {
		t.Fatalf("two at once: %q", outs)
	}
	if r := a.run("unmount", "--if-instance="+first, "--force", "--", folder); r.status == 0 || !strings.Contains(r.errOut, "Cannot verify") {
		t.Errorf("the mount that came after: %+v", r)
	}

	link := linkIn(t, a.ok(t, "invite", "--me", "--yes").out)
	b, there := computerHere()
	joined := instance(b.ok(t, "join", "--json", link).out)
	if joined == "" || joined == second {
		t.Fatalf("join: %q", joined)
	}
	b.ok(t, "unmount", "--if-instance="+joined, "--", there)
	a.ok(t, "unmount", "--if-instance="+second, "--", folder)
}
