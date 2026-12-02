// Command bare links example.com/permissive and example.com/bare.
package main

import (
	"fmt"

	"example.com/bare"
	"example.com/permissive"
)

func main() {
	fmt.Println(permissive.Name(), bare.Name())
}
