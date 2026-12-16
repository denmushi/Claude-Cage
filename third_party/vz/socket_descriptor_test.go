package vz

import (
	"errors"
	"io"
	"net"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

func TestSocketConnKeepsFrameworkDescriptorOpen(t *testing.T) {
	pair, err := unix.Socketpair(unix.AF_UNIX, unix.SOCK_STREAM, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer unix.Close(pair[1])

	conn, err := socketConnFromBorrowedFD(pair[0])
	// Simulate Virtualization releasing the original connection. This must
	// succeed, and Go must still be able to read from the descriptor it owns.
	closeErr := unix.Close(pair[0])
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if closeErr != nil {
		t.Fatalf("framework descriptor was closed early: %v", closeErr)
	}
	if err := conn.SetReadDeadline(time.Now().Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	if _, err := unix.Write(pair[1], []byte("a")); err != nil {
		t.Fatal(err)
	}
	var got [1]byte
	if _, err := io.ReadFull(conn, got[:]); err != nil || got[0] != 'a' {
		t.Fatalf("reading from Go's socket: %q, %v", got, err)
	}
}

// socketConnectionPair returns a connection over one end of a socket pair,
// as Virtualization hands it, and the other end.
func socketConnectionPair(t *testing.T) (*VirtioSocketConnection, net.Conn) {
	t.Helper()
	pair, err := unix.Socketpair(unix.AF_UNIX, unix.SOCK_STREAM, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer unix.Close(pair[0])
	defer unix.Close(pair[1])
	raw, err := socketConnFromBorrowedFD(pair[0])
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { raw.Close() })
	peer, err := socketConnFromBorrowedFD(pair[1])
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { peer.Close() })
	return &VirtioSocketConnection{rawConn: raw}, peer
}

func TestSocketConnCloseWriteGivesThePeerEOFAndKeepsItsAnswer(t *testing.T) {
	conn, peer := socketConnectionPair(t)
	if err := conn.CloseWrite(); err != nil {
		t.Fatal(err)
	}
	_ = peer.SetReadDeadline(time.Now().Add(time.Second))
	var got [1]byte
	if n, err := peer.Read(got[:]); n != 0 || err != io.EOF {
		t.Fatalf("the peer did not read an EOF: %d, %v", n, err)
	}
	if _, err := peer.Write([]byte("a")); err != nil {
		t.Fatal(err)
	}
	_ = conn.SetReadDeadline(time.Now().Add(time.Second))
	if _, err := io.ReadFull(conn, got[:]); err != nil || got[0] != 'a' {
		t.Fatalf("the answer after CloseWrite: %q, %v", got, err)
	}
}

func TestSocketConnCloseReadKeepsWriting(t *testing.T) {
	conn, peer := socketConnectionPair(t)
	if err := conn.CloseRead(); err != nil {
		t.Fatal(err)
	}
	_ = conn.SetReadDeadline(time.Now().Add(time.Second))
	var got [1]byte
	if n, err := conn.Read(got[:]); n != 0 || err != io.EOF {
		t.Fatalf("reading after CloseRead: %d, %v", n, err)
	}
	if _, err := conn.Write([]byte("a")); err != nil {
		t.Fatal(err)
	}
	_ = peer.SetReadDeadline(time.Now().Add(time.Second))
	if _, err := io.ReadFull(peer, got[:]); err != nil || got[0] != 'a' {
		t.Fatalf("writing after CloseRead: %q, %v", got, err)
	}
}

func TestSocketConnHalfCloseUnsupported(t *testing.T) {
	raw, peer := net.Pipe()
	defer raw.Close()
	defer peer.Close()
	conn := &VirtioSocketConnection{rawConn: raw}
	if err := conn.CloseRead(); !errors.Is(err, errors.ErrUnsupported) {
		t.Fatalf("CloseRead: %v", err)
	}
	if err := conn.CloseWrite(); !errors.Is(err, errors.ErrUnsupported) {
		t.Fatalf("CloseWrite: %v", err)
	}
}
