// Wrap the test SSH transport. Record only byte counts, never packet contents.
package main

import (
	"fmt"
	"io"
	"log"
	"os"
	"os/exec"
	"sync/atomic"
)

type counter struct{ atomic.Int64 }

func (c *counter) Write(p []byte) (int, error) {
	c.Add(int64(len(p)))
	return len(p), nil
}

func main() {
	var sent, received counter
	child := exec.Command(os.Args[1], os.Args[2:]...)
	child.Stdout = io.MultiWriter(os.Stdout, &received)
	child.Stderr = os.Stderr
	in, err := child.StdinPipe()
	if err != nil {
		log.Fatal(err)
	}
	if err := child.Start(); err != nil {
		log.Fatal(err)
	}
	// Git can keep stdin open until the server exits. Count each request
	// before forwarding it and let the server determine when to finish.
	go func() {
		_, _ = io.Copy(in, io.TeeReader(os.Stdin, &sent))
		in.Close()
	}()
	if err := child.Wait(); err != nil {
		log.Fatal(err)
	}
	f, err := os.OpenFile(os.Getenv("TEST_TRAFFIC"), os.O_APPEND|os.O_WRONLY|os.O_CREATE, 0600)
	if err != nil {
		log.Fatal(err)
	}
	if _, err := fmt.Fprintln(f, sent.Load(), received.Load()); err != nil {
		log.Fatal(err)
	}
	if err := f.Close(); err != nil {
		log.Fatal(err)
	}
}
