// Validate the package tag and print the value for gh release create --prerelease.
package main

import (
	"fmt"
	"os"

	"github.com/tonypottera24/terraform-provider-git/internal/releasetag"
)

func main() {
	if len(os.Args) != 2 {
		fmt.Fprintln(os.Stderr, "supply one provider release tag")
		os.Exit(1)
	}
	pre, err := releasetag.IsPrerelease(os.Args[1])
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	fmt.Println(pre)
}
