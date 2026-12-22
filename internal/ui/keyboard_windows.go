package ui

import "golang.org/x/sys/windows"

var getAsyncKeyState = windows.NewLazySystemDLL("user32.dll").NewProc("GetAsyncKeyState")

// shiftHeld reports whether Shift is down. bubbletea drops the modifier from
// Enter events on Windows, so ask the system. It is always false over SSH.
func shiftHeld() bool {
	const vkShift = 0x10
	if getAsyncKeyState.Find() != nil {
		return false
	}
	state, _, _ := getAsyncKeyState.Call(vkShift)
	return state&0x8000 != 0
}
