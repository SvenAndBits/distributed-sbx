// Command gpl links example.com/permissive and example.com/gpl.
package main

import (
	"fmt"

	"example.com/gpl"
	"example.com/permissive"
)

func main() {
	fmt.Println(permissive.Name(), gpl.Name())
}
