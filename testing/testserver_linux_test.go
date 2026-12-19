package testing

import (
	"fmt"
	"net"
	"os/exec"
	"testing"
	"time"
)

// A test can start a browser, which chromedp also starts with Pdeathsig, and
// then start and stop servers. Stopping a server must not end the browser.
func TestStopLeavesOtherProcessesRunning(t *testing.T) {
	exited := make(chan error, 1)
	stopping := make(chan struct{})
	for range 10 {
		other := exec.Command("sleep", "60")
		setServerProcAttr(other)
		if err := other.Start(); err != nil {
			t.Fatal(err)
		}
		waited := make(chan struct{})
		go func() {
			defer close(waited)
			err := other.Wait()
			select {
			case <-stopping:
			case exited <- err:
			default:
			}
		}()
		defer func() {
			_ = other.Process.Kill()
			<-waited
		}()
		StartServer(t, ServerOptions{Package: "./testdata/server"}).Stop()
	}
	defer close(stopping)

	select {
	case err := <-exited:
		t.Fatalf("stopping a server ended another process of this test: %v", err)
	case <-time.After(200 * time.Millisecond):
	}
}

// A port that is free on localhost can be in use on another address, and a
// server that listens on all of them then fails to start.
func TestGetFreePortIsFreeOnEveryAddress(t *testing.T) {
	for range 500 {
		l, err := net.Listen("tcp", "127.0.0.2:0")
		if err != nil {
			t.Fatal(err)
		}
		defer l.Close()
	}
	for range 500 {
		port, err := GetFreePort()
		if err != nil {
			t.Fatal(err)
		}
		l, err := net.Listen("tcp", fmt.Sprintf(":%d", port))
		if err != nil {
			t.Fatal(err)
		}
		l.Close()
	}
}
