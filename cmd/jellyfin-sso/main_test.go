package main

import (
	"net"
	"os"
	"path/filepath"
	"testing"
)

func TestListen(t *testing.T) {
	tcp, err := listen("127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	tcp.Close()
	if tcp.Addr().Network() != "tcp" {
		t.Errorf("listen(127.0.0.1:0) on %s", tcp.Addr().Network())
	}

	// /tmp: a socket's path is limited to about 100 bytes, which
	// t.TempDir() may exceed.
	dir, err := os.MkdirTemp("/tmp", "listen")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	path := filepath.Join(dir, "internal.sock")
	// A socket left by an earlier run, as after a crash.
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	lis, err := listen("unix:" + path)
	if err != nil {
		t.Fatal(err)
	}
	defer lis.Close()
	conn, err := net.Dial("unix", path)
	if err != nil {
		t.Fatalf("dialing %s: %v", path, err)
	}
	conn.Close()
}
