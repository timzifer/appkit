//go:build darwin

package focus

import (
	"sync"

	"github.com/ebitengine/purego"
	"github.com/ebitengine/purego/objc"

	akobjc "github.com/timzifer/appkit/objc"

	in "github.com/timzifer/appkit/internal/intents"
)

// Entitlement is the entitlement donotdisturbd wants before it reports the
// Focus status: Xcode's Communication Notifications capability.
const Entitlement = "com.apple.developer.usernotifications.communication"

const securityPath = "/System/Library/Frameworks/Security.framework/Security"

var (
	entOnce sync.Once
	entHas  bool

	secOnce        sync.Once
	secOK          bool
	createFromSelf func(allocator uintptr) uintptr
	copyValue      func(task uintptr, entitlement objc.ID, errOut uintptr) objc.ID
)

// entitled reports whether this process's signature has Entitlement. Without
// it donotdisturbd drops the connection and isFocused reads NO, which would
// look like Off; measured on macOS 27.
func entitled() bool {
	entOnce.Do(func() { entHas = hasEntitlement(Entitlement) })
	return entHas
}

// hasEntitlement reports whether this process's signature grants the
// boolean entitlement name.
func hasEntitlement(name string) bool {
	secOnce.Do(func() { secOK = bindSecTask() })
	if !secOK {
		return false
	}
	var has bool
	akobjc.WithPool(func() {
		task := createFromSelf(0)
		if task == 0 {
			return
		}
		defer objc.ID(task).Send(in.SelRelease)
		v := copyValue(task, akobjc.NSString(name), 0)
		if v == 0 {
			return
		}
		defer v.Send(in.SelRelease)
		has = objc.Send[bool](v, in.SelRespondsToSelector, in.SelBoolValue) && objc.Send[bool](v, in.SelBoolValue)
	})
	return has
}

func bindSecTask() bool {
	if in.Bind() != nil {
		return false
	}
	sec, err := purego.Dlopen(securityPath, purego.RTLD_GLOBAL|purego.RTLD_NOW)
	if err != nil {
		return false
	}
	for _, fn := range []struct {
		ptr  any
		name string
	}{
		{&createFromSelf, "SecTaskCreateFromSelf"},
		{&copyValue, "SecTaskCopyValueForEntitlement"},
	} {
		if _, err := purego.Dlsym(sec, fn.name); err != nil {
			return false
		}
		purego.RegisterLibFunc(fn.ptr, sec, fn.name)
	}
	return true
}
