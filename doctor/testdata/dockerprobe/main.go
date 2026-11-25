// Command dockerprobe is the process in the images the doctor's real-Docker
// tests build: it runs until stopped, and writes or reads a file when asked,
// so a test can see a volume's data survive a recreation in an image with
// nothing else in it.
package main

import (
	"fmt"
	"os"
	"os/signal"
	"syscall"
)

func main() {
	switch {
	case len(os.Args) == 4 && os.Args[1] == "write":
		if err := os.WriteFile(os.Args[2], []byte(os.Args[3]), 0o600); err != nil {
			fmt.Fprintln(os.Stderr, err) //nolint:errcheck // nothing to do if stderr is gone
			os.Exit(1)
		}
	case len(os.Args) == 3 && os.Args[1] == "read":
		content, err := os.ReadFile(os.Args[2])
		if err != nil {
			fmt.Fprintln(os.Stderr, err) //nolint:errcheck // as above
			os.Exit(1)
		}
		fmt.Print(string(content)) //nolint:errcheck // as above
	default:
		// Whatever else it is given, it runs until Docker stops it.
		stop := make(chan os.Signal, 1)
		signal.Notify(stop, syscall.SIGTERM, syscall.SIGINT)
		<-stop
	}
}
