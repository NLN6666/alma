//go:build js

package main

import (
	"fmt"
	"os"
)

func main() {
	_, _ = fmt.Fprintln(os.Stderr, "alma-delivery: disabled in web/WASM build")
	os.Exit(1)
}
