// tcp-flow supplies real stalled sockets in the guest. Stdin resets the reader.
package main

import (
	"bufio"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
)

func main() {
	release := make(chan struct{})
	addresses := make(map[string]string)
	for _, mode := range []string{"input", "output", "echo"} {
		listener, err := net.ListenTCP("tcp4", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)})
		if err != nil {
			panic(err)
		}
		addresses[mode] = listener.Addr().String()
		go func() {
			for {
				conn, err := listener.AcceptTCP()
				if err != nil {
					panic(err)
				}
				go func() {
					var err error
					defer conn.Close()
					switch mode {
					case "input":
						const receiveBuffer = 1024
						if err := conn.SetReadBuffer(receiveBuffer); err != nil {
							panic(err)
						}
						<-release
						if err := conn.SetLinger(0); err != nil {
							panic(err)
						}
					case "output":
						var block [16 * 1024]byte
						for i := range block {
							block[i] = byte(i)
						}
						for err == nil {
							_, err = conn.Write(block[:])
						}
					case "echo":
						_, err = io.Copy(conn, conn)
					}
					if err != nil {
						if _, writeErr := os.Stderr.WriteString(mode + ": " + err.Error() + "\n"); writeErr != nil {
							panic(writeErr)
						}
					}
				}()
			}
		}()
	}
	httpServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		var block [16 * 1024]byte
		for {
			if _, err := w.Write(block[:]); err != nil {
				if _, writeErr := os.Stderr.WriteString("http: " + err.Error() + "\n"); writeErr != nil {
					panic(writeErr)
				}
				return
			}
		}
	}))
	defer httpServer.Close()
	addresses["http"] = strings.TrimPrefix(httpServer.URL, "http://")
	if err := json.NewEncoder(os.Stdout).Encode(addresses); err != nil {
		panic(err)
	}
	scanner := bufio.NewScanner(os.Stdin)
	if !scanner.Scan() || scanner.Text() != "reset" {
		panic("expected reader reset command")
	}
	close(release)
	for scanner.Scan() {
		panic("unexpected command")
	}
	if err := scanner.Err(); err != nil {
		panic(err)
	}
}
