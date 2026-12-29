package turns

import (
	"unsafe"

	"golang.org/x/sys/windows"
)

// The system tick can exceed a complete warm search on Windows.
func init() {
	kernel := windows.NewLazySystemDLL("kernel32.dll")
	counter := kernel.NewProc("QueryPerformanceCounter")
	frequency := kernel.NewProc("QueryPerformanceFrequency")
	read := func(proc *windows.LazyProc) float64 {
		var n int64
		if ok, _, err := proc.Call(uintptr(unsafe.Pointer(&n))); ok == 0 {
			panic(err)
		}
		return float64(n)
	}
	perMS := read(frequency) / 1000
	g1Now = func() float64 { return read(counter) / perMS }
}
