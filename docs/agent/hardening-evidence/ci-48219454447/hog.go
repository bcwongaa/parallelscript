// hog waits for http/serve_tls_options's program to start, then takes every odd port of
// 127.0.0.1 the kernel hands out for port 0 (its first choice for bind(0) on Linux), as
// many parallel tests' servers would over time, holds them for a while and says whether
// it took the program's FREE_PORT.
package main

import (
	"fmt"
	"net"
	"os"
	"os/exec"
	"strings"
	"time"
)

func main() {
	var pid string
	for pid == "" {
		out, _ := exec.Command("pgrep", "-x", "http_serve_tls_").Output()
		pid = strings.TrimSpace(string(out))
		time.Sleep(5 * time.Millisecond)
	}
	environ, _ := os.ReadFile("/proc/" + strings.Fields(pid)[0] + "/environ")
	free := ""
	for _, entry := range strings.Split(string(environ), "\x00") {
		if strings.HasPrefix(entry, "FREE_PORT=") {
			free = strings.TrimPrefix(entry, "FREE_PORT=")
		}
	}
	var held []net.Listener
	took := false
	for {
		listener, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			break
		}
		_, port, _ := net.SplitHostPort(listener.Addr().String())
		var n int
		fmt.Sscan(port, &n)
		if n%2 == 0 {
			listener.Close()
			break
		}
		took = took || port == free
		held = append(held, listener)
	}
	fmt.Printf("pid %s FREE_PORT %s: held %d odd ports, took FREE_PORT: %v\n", pid, free, len(held), took)
	time.Sleep(10 * time.Second)
}
