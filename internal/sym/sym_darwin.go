//go:build darwin

// Package sym is appkit's own binding table (symbols.txt, generated into
// zsymbols_darwin.go), the few C functions it calls, and the geometry types
// AppKit passes by value. Every other package goes through Bind first.
package sym

import (
	"fmt"
	"structs"
	"sync"

	"github.com/ebitengine/purego"

	"github.com/timzifer/appkit/objc"
)

const (
	appKitPath      = "/System/Library/Frameworks/AppKit.framework/AppKit"
	coreFoundPath   = "/System/Library/Frameworks/CoreFoundation.framework/CoreFoundation"
	libSystemPath   = "/usr/lib/libSystem.B.dylib"
	dispatchTimeNow = 0
)

var (
	bindOnce sync.Once
	bindErr  error

	// MainQueue is dispatch_get_main_queue(), a macro for &_dispatch_main_q.
	MainQueue uintptr
	// DefaultRunLoopMode is kCFRunLoopDefaultMode (== NSDefaultRunLoopMode).
	DefaultRunLoopMode uintptr

	DispatchAsyncF     func(queue, ctx, fn uintptr)
	DispatchAfterF     func(when uint64, queue, ctx, fn uintptr)
	DispatchTime       func(base uint64, delta int64) uint64
	PthreadMainNP      func() int32
	CFRunLoopRunInMode func(mode uintptr, seconds float64, returnAfterSourceHandled bool) int32
)

// Bind loads AppKit, resolves every class and selector of symbols.txt,
// verifies that each listed class answers each listed selector, and resolves
// the C functions. Safe from any thread and any number of times; the first
// call decides.
func Bind() error {
	bindOnce.Do(func() { bindErr = bind() })
	return bindErr
}

func bind() error {
	if err := symbols.Resolve("appkit", appKitPath); err != nil {
		return err
	}
	libSystem, err := purego.Dlopen(libSystemPath, purego.RTLD_GLOBAL|purego.RTLD_NOW)
	if err != nil {
		return fmt.Errorf("appkit: loading libSystem: %w", err)
	}
	if MainQueue, err = purego.Dlsym(libSystem, "_dispatch_main_q"); err != nil {
		return fmt.Errorf("appkit: resolving the main dispatch queue: %w", err)
	}
	cf, err := purego.Dlopen(coreFoundPath, purego.RTLD_GLOBAL|purego.RTLD_NOW)
	if err != nil {
		return fmt.Errorf("appkit: loading CoreFoundation: %w", err)
	}
	// The mode is looked up by name (CFEqual), so our own string serves as
	// well as the exported constant and spares reading a C global.
	DefaultRunLoopMode = uintptr(objc.Retain(objc.NSString("kCFRunLoopDefaultMode")))
	for _, fn := range []struct {
		lib  uintptr
		ptr  any
		name string
	}{
		{libSystem, &DispatchAsyncF, "dispatch_async_f"},
		{libSystem, &DispatchAfterF, "dispatch_after_f"},
		{libSystem, &DispatchTime, "dispatch_time"},
		{libSystem, &PthreadMainNP, "pthread_main_np"},
		{cf, &CFRunLoopRunInMode, "CFRunLoopRunInMode"},
	} {
		if _, err := purego.Dlsym(fn.lib, fn.name); err != nil {
			return fmt.Errorf("appkit: resolving %s: %w", fn.name, err)
		}
		purego.RegisterLibFunc(fn.ptr, fn.lib, fn.name)
	}
	return nil
}

// MustBind is Bind for code paths that already know Bind succeeded.
func MustBind() {
	if err := Bind(); err != nil {
		panic(err)
	}
}

// DispatchTimeAfter is dispatch_time(DISPATCH_TIME_NOW, ns).
func DispatchTimeAfter(ns int64) uint64 { return DispatchTime(dispatchTimeNow, ns) }

// Geometry. CGFloat is float64 on every Mac that runs current macOS.

type Point struct {
	_    structs.HostLayout
	X, Y float64
}

type Size struct {
	_             structs.HostLayout
	Width, Height float64
}

type Rect struct {
	_      structs.HostLayout
	Origin Point
	Size   Size
}
