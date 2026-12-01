// Command unknown links example.com/permissive and example.com/unknown.
package main

import (
	"fmt"

	"example.com/permissive"
	"example.com/unknown"
)

func main() {
	fmt.Println(permissive.Name(), unknown.Name())
}
