//go:build !windows || !focuslab

//persona:layer application
package main

import "log"

func main() { log.Fatal("focus-lab requires Windows and the focuslab build tag") }
