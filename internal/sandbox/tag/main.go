// Command tag prints the name of the sandbox image this code uses, for CI.
package main

import (
	"fmt"

	"github.com/errordlien/honeycomb/internal/sandbox"
)

func main() { fmt.Println(sandbox.Image()) }
