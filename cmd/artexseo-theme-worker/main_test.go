package main

import (
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

func TestThemeWorkerSocketSurvivesProcessKill(t *testing.T) {
	if socket := os.Getenv("ARTEX_TEST_THEME_CHILD_SOCKET"); socket != "" {
		listener, lock, err := listenThemeSocket(socket)
		if err != nil {
			t.Fatal(err)
		}
		defer lock.Close()
		defer listener.Close()
		conn, err := listener.Accept()
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close()
		_, _ = conn.Write([]byte("ready"))
		_ = conn.SetReadDeadline(time.Now().Add(20 * time.Second))
		_, _ = conn.Read(make([]byte, 1))
		return
	}
	dir, err := os.MkdirTemp("/tmp", "artex-theme-socket-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	socket := filepath.Join(dir, "worker.sock")
	child := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestThemeWorkerSocketSurvivesProcessKill$")
	child.Env = append(os.Environ(), "ARTEX_TEST_THEME_CHILD_SOCKET="+socket)
	if err := child.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = child.Process.Kill(); _ = child.Wait() }()
	deadline := time.Now().Add(10 * time.Second)
	var conn net.Conn
	for time.Now().Before(deadline) {
		conn, err = net.DialTimeout("unix", socket, time.Second)
		if err == nil {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if second, lock, err := listenThemeSocket(socket); err == nil {
		second.Close()
		lock.Close()
		t.Fatal("second worker acquired the live socket")
	}
	if err := child.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	_ = child.Wait()
	if info, err := os.Lstat(socket); err != nil || info.Mode().Type() != os.ModeSocket {
		t.Fatalf("killed worker did not leave the socket: %v", err)
	}
	listener, lock, err := listenThemeSocket(socket)
	if err != nil {
		t.Fatal(err)
	}
	listener.Close()
	lock.Close()
	if err := os.WriteFile(socket, []byte("must retain"), 0600); err != nil {
		t.Fatal(err)
	}
	if listener, lock, err := listenThemeSocket(socket); err == nil {
		listener.Close()
		lock.Close()
		t.Fatal("startup replaced an ordinary file")
	}
	if raw, err := os.ReadFile(socket); err != nil || string(raw) != "must retain" {
		t.Fatalf("ordinary file changed: %s, %v", raw, err)
	}
}
