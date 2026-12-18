//go:build darwin

// Package objc is what every Objective-C binding table built with
// cmd/objcgen shares: the table types the generator emits, their resolution
// and verification against the running system, helpers for strings, data,
// blocks and autorelease pools, and classes created at run time.
//
// It sits on top of github.com/ebitengine/purego/objc and does not replace
// it: messages are still sent with purego's Send. ID, Class, SEL and Protocol
// are aliases of purego's types, so a generated table only needs this
// package.
package objc

import (
	"fmt"
	"runtime"
	"sync"
	"unsafe"

	"github.com/ebitengine/purego"
	"github.com/ebitengine/purego/objc"
)

// Aliases of purego's types, so generated tables need one import.
type (
	ID       = objc.ID
	Class    = objc.Class
	SEL      = objc.SEL
	Protocol = objc.Protocol
)

// ClassSlot is a class of a symbols.txt and the variable it resolves into.
type ClassSlot struct {
	Name string
	Ptr  *objc.Class
}

// SelectorSlot is a selector of a symbols.txt and its variable.
type SelectorSlot struct {
	Name string
	Ptr  *objc.SEL
}

// Check is one line of a symbols.txt: Class must answer Sel, as a class
// method when Static is set.
type Check struct {
	Class  *objc.Class
	Sel    *objc.SEL
	Static bool
	Spell  string
}

// Table is a generated binding table.
type Table struct {
	Classes   []ClassSlot
	Selectors []SelectorSlot
	Checks    []Check
}

var (
	probeOnce             sync.Once
	selRespondsTo         objc.SEL
	selInstancesRespondTo objc.SEL
	selUTF8String         objc.SEL
	selAlloc, selInit     objc.SEL
	selDrain              objc.SEL
	selStringWithUTF8     objc.SEL
	selDataWithBytes      objc.SEL
	selRetain, selRelease objc.SEL
	clsPool, clsNSString  objc.Class
	clsNSData             objc.Class
)

func probes() {
	selRespondsTo = objc.RegisterName("respondsToSelector:")
	selInstancesRespondTo = objc.RegisterName("instancesRespondToSelector:")
	selUTF8String = objc.RegisterName("UTF8String")
	selAlloc = objc.RegisterName("alloc")
	selInit = objc.RegisterName("init")
	selDrain = objc.RegisterName("drain")
	selStringWithUTF8 = objc.RegisterName("stringWithUTF8String:")
	selDataWithBytes = objc.RegisterName("dataWithBytes:length:")
	selRetain = objc.RegisterName("retain")
	selRelease = objc.RegisterName("release")
	// Foundation comes with libobjc's first user; load it explicitly so the
	// helpers work before any table was resolved.
	_, _ = purego.Dlopen(foundationPath, purego.RTLD_GLOBAL|purego.RTLD_NOW)
	clsPool = objc.GetClass("NSAutoreleasePool")
	clsNSString = objc.GetClass("NSString")
	clsNSData = objc.GetClass("NSData")
}

const foundationPath = "/System/Library/Frameworks/Foundation.framework/Foundation"

func ensureProbes() { probeOnce.Do(probes) }

// Resolve loads the frameworks (absolute paths), fills every class and
// selector variable of t and verifies every check. what names the table in
// errors.
func (t Table) Resolve(what string, frameworks ...string) error {
	for _, path := range frameworks {
		if _, err := purego.Dlopen(path, purego.RTLD_GLOBAL|purego.RTLD_NOW); err != nil {
			return fmt.Errorf("%s: loading %s: %w", what, path, err)
		}
	}
	ensureProbes()

	var missing []string
	for _, c := range t.Classes {
		*c.Ptr = objc.GetClass(c.Name)
		if *c.Ptr == 0 {
			missing = append(missing, "class "+c.Name)
		}
	}
	for _, s := range t.Selectors {
		*s.Ptr = objc.RegisterName(s.Name)
	}
	if len(missing) > 0 {
		return fmt.Errorf("%s: missing %v", what, missing)
	}
	for _, c := range t.Checks {
		probe := selInstancesRespondTo
		if c.Static {
			probe = selRespondsTo
		}
		if !objc.Send[bool](objc.ID(*c.Class), probe, *c.Sel) {
			missing = append(missing, c.Spell)
		}
	}
	if len(missing) > 0 {
		return fmt.Errorf("%s: the system does not answer %v", what, missing)
	}
	return nil
}

// GoString copies an NSString into a Go string. nil gives "".
func GoString(s objc.ID) string {
	if s == 0 {
		return ""
	}
	ensureProbes()
	return objc.Send[string](s, selUTF8String)
}

// NSString returns an autoreleased NSString.
func NSString(s string) objc.ID {
	ensureProbes()
	return objc.ID(clsNSString).Send(selStringWithUTF8, s)
}

// NSData returns an autoreleased NSData holding a copy of b.
func NSData(b []byte) objc.ID {
	ensureProbes()
	if len(b) == 0 {
		return objc.ID(clsNSData).Send(selDataWithBytes, unsafe.Pointer(nil), uint(0))
	}
	return objc.ID(clsNSData).Send(selDataWithBytes, unsafe.Pointer(&b[0]), uint(len(b)))
}

// Retain sends retain to id unless it is nil and returns id.
func Retain(id objc.ID) objc.ID {
	if id != 0 {
		ensureProbes()
		id.Send(selRetain)
	}
	return id
}

// Release sends release to id unless it is nil.
func Release(id objc.ID) {
	if id != 0 {
		ensureProbes()
		id.Send(selRelease)
	}
}

// WithPool runs fn inside an autorelease pool on a locked OS thread: a pool
// belongs to the thread it was created on, and a goroutine may move between
// threads at any call.
func WithPool(fn func()) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	ensureProbes()
	pool := objc.ID(clsPool).Send(selAlloc).Send(selInit)
	defer pool.Send(selDrain)
	fn()
}

// blockLayout is the head of every Objective-C block (Block_layout in
// Apple's Block ABI); invoke takes the block itself as first argument.
type blockLayout struct {
	isa      uintptr
	flags    int32
	reserved int32
	invoke   uintptr
}

// CallBlock invokes a block the system handed us, such as a completion
// handler. purego's Block.Invoke only knows blocks purego created.
func CallBlock(block unsafe.Pointer, args ...uintptr) {
	if block == nil {
		return
	}
	layout := (*blockLayout)(block)
	purego.SyscallN(layout.invoke, append([]uintptr{uintptr(block)}, args...)...)
}
