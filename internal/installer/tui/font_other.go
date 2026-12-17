//go:build !linux

package tui

import "os"

// completeFont leaves a terminal's font as it is: elsewhere than on a Linux
// console, the terminal's own has the half blocks.
func completeFont(*os.File) (blocks, changed bool) { return true, false }
