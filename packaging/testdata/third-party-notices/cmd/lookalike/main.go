// Command lookalike links example.com/permissive and three modules whose
// licences contain a permissive licence's text with a restriction added.
package main

import (
	"fmt"

	"example.com/bsd4"
	"example.com/commons"
	"example.com/json"
	"example.com/permissive"
)

func main() {
	fmt.Println(permissive.Name(), bsd4.Name(), commons.Name(), json.Name())
}
