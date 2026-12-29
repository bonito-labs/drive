package security

import (
	"bytes"
	"encoding/binary"
	"io"
	"net"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/bonito-labs/drive/internal/mount/localdir"
	"github.com/bonito-labs/drive/internal/mount/nfs"
)

// rpc makes one call to the NFS port as a program on this computer can, claiming
// to be uid, and returns the accept status and the result.
func rpc(t *testing.T, port int, prog, proc, uid uint32, args []byte) (uint32, []byte) {
	t.Helper()
	conn, err := net.DialTimeout("tcp4", net.JoinHostPort("127.0.0.1", strconv.Itoa(port)), 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	conn.SetDeadline(time.Now().Add(5 * time.Second))
	cred := words(0, 0, uid, 0, 0) // stamp, machine name, uid, gid, no groups
	call := append(words(7, 0, 2, prog, 3, proc, 1, uint32(len(cred))), cred...)
	call = append(append(call, words(0, 0)...), args...)
	if _, err := conn.Write(append(words(1<<31|uint32(len(call))), call...)); err != nil {
		t.Fatal(err)
	}
	mark := make([]byte, 4)
	if _, err := io.ReadFull(conn, mark); err != nil {
		t.Fatal(err)
	}
	reply := make([]byte, binary.BigEndian.Uint32(mark)&^(1<<31))
	if _, err := io.ReadFull(conn, reply); err != nil || len(reply) < 24 {
		t.Fatal(reply, err)
	}
	return binary.BigEndian.Uint32(reply[20:]), reply[24:]
}

func words(all ...uint32) []byte {
	var b []byte
	for _, w := range all {
		b = binary.BigEndian.AppendUint32(b, w)
	}
	return b
}

func opaque(data []byte) []byte {
	return append(append(words(uint32(len(data))), data...), make([]byte, (4-len(data)%4)%4)...)
}

func TestNFSPortNeedsTheSecretPath(t *testing.T) {
	files, err := localdir.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	uid := uint32(os.Getuid())
	server, err := nfs.Serve(nfs.Options{FS: files, UID: uid, Name: "team"})
	if err != nil {
		t.Fatal(err)
	}
	defer server.Close()
	port, export := server.Port(), strings.TrimPrefix(server.Source(), "127.0.0.1:")
	mnt := func(uid uint32, p string) (uint32, []byte) {
		_, out := rpc(t, port, 100005, 1, uid, opaque([]byte(p)))
		return binary.BigEndian.Uint32(out), out[4:]
	}
	for _, p := range []string{"/", "/team", export[:len(export)-1], export + "/.."} {
		if status, _ := mnt(uid, p); status == 0 {
			t.Errorf("mounted %q without the secret", p)
		}
	}
	for _, proc := range []uint32{2, 5} { // DUMP and EXPORT
		if _, out := rpc(t, port, 100005, proc, uid, nil); bytes.Contains(out, []byte(export[1:33])) {
			t.Errorf("procedure %d lists the secret", proc)
		}
	}
	if status, _ := mnt(uid+1, export); status == 0 {
		t.Error("another user mounted")
	}
	status, out := mnt(uid, export)
	if status != 0 {
		t.Fatal("setup: the owner cannot mount", status)
	}
	handle := out[4 : 4+binary.BigEndian.Uint32(out)]
	// The path is in the mount table, which every user can read.
	if status, _ := mnt(uid, export); status == 0 {
		t.Error("the path mounts a second time")
	}
	getattr := func(uid uint32, h []byte) uint32 {
		_, out := rpc(t, port, 100003, 1, uid, opaque(h))
		return binary.BigEndian.Uint32(out)
	}
	if getattr(uid, handle) != 0 {
		t.Fatal("setup: the handle does not work")
	}
	forged := bytes.Clone(handle)
	forged[len(forged)-1] ^= 1
	for what, status := range map[string]uint32{"a forged handle": getattr(uid, forged), "an empty handle": getattr(uid, make([]byte, len(handle))), "another user": getattr(uid+1, handle)} {
		if status == 0 {
			t.Errorf("%s is served", what)
		}
	}
	// What a web page can send is HTTP, which is not a record.
	conn, err := net.Dial("tcp4", net.JoinHostPort("127.0.0.1", strconv.Itoa(port)))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	conn.SetDeadline(time.Now().Add(5 * time.Second))
	io.WriteString(conn, "POST / HTTP/1.1\r\nHost: localhost\r\n\r\n")
	if n, _ := conn.Read(make([]byte, 100)); n != 0 {
		t.Error("the NFS port answers HTTP")
	}
}
