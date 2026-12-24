package main

import (
	"fmt"
	"os"
	"path/filepath"

	"pc-share/internal/winapi"
)

func main() {
	out := filepath.Join("assets", "aetherdesk.ico")
	if err := os.MkdirAll(filepath.Dir(out), 0755); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	ico := winapi.BuildMultiSizeICO()
	if err := os.WriteFile(out, ico, 0644); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	fmt.Printf("Generated %s (%d bytes)\n", out, len(ico))
}
