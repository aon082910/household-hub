//go:build !windows

package main

// attachConsole is only needed on Windows, where hhub.exe is built without a console window.
func attachConsole() {}
