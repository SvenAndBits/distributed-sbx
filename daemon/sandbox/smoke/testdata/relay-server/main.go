// relay-server is an ordinary HTTP/HTTPS/WebSocket origin inside a test VM.
// It prints its startup line once every listener is bound, and exits once
// its stdin closes.
package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"

	"github.com/coder/websocket"
)

func main() {
	boot, err := os.ReadFile("/proc/sys/kernel/random/boot_id")
	if err != nil {
		panic(err)
	}
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Guest-Boot", strings.TrimSpace(string(boot)))
		if r.URL.Path == "/reset" || r.URL.Path == "/half-close" {
			conn, buffered, err := w.(http.Hijacker).Hijack()
			if err != nil {
				panic(err)
			}
			if r.URL.Path == "/reset" {
				// A real guest RST produces core.tcp.failed, not directional EOF.
				if err := conn.(*net.TCPConn).SetLinger(0); err != nil {
					panic(err)
				}
			} else {
				if err := conn.(*net.TCPConn).CloseWrite(); err != nil {
					panic(err)
				}
				data, err := io.ReadAll(buffered)
				if err != nil {
					panic(err)
				}
				if _, err := fmt.Fprintf(os.Stdout, "half-close:%s\n", data); err != nil {
					panic(err)
				}
			}
			if err := conn.Close(); err != nil {
				panic(err)
			}
			return
		}
		if r.URL.Path == "/ws" {
			c, err := websocket.Accept(w, r, &websocket.AcceptOptions{InsecureSkipVerify: true})
			if err != nil {
				fmt.Fprintln(os.Stderr, err)
				return
			}
			defer c.CloseNow()
			kind, data, err := c.Read(r.Context())
			if err == nil {
				err = c.Write(r.Context(), kind, data)
			}
			if err != nil {
				fmt.Fprintln(os.Stderr, err)
			}
			return
		}
		if r.URL.Path == "/wait" {
			w.WriteHeader(http.StatusOK)
			w.(http.Flusher).Flush()
			<-r.Context().Done()
			return
		}
		if _, err := io.Copy(w, r.Body); err != nil {
			fmt.Fprintln(os.Stderr, err)
		}
	})
	httpServer := httptest.NewUnstartedServer(handler)
	// An argument is the address the plain server binds: a port the host
	// already knows, where the ephemeral one would be anyone's guess.
	if len(os.Args) > 1 {
		listener, err := net.Listen("tcp", os.Args[1])
		if err != nil {
			panic(err)
		}
		if err := httpServer.Listener.Close(); err != nil {
			panic(err)
		}
		httpServer.Listener = listener
	}
	httpServer.Start()
	defer httpServer.Close()
	tlsServer := httptest.NewTLSServer(handler)
	defer tlsServer.Close()
	if err := json.NewEncoder(os.Stdout).Encode(struct{ HTTP, HTTPS, Boot string }{httpServer.URL, tlsServer.URL, strings.TrimSpace(string(boot))}); err != nil {
		panic(err)
	}
	// The host closes this stdin pipe after all requests and lifecycle assertions.
	if _, err := io.Copy(io.Discard, os.Stdin); err != nil {
		panic(err)
	}
}
