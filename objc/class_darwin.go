//go:build darwin

package objc

import (
	"errors"
	"fmt"
	"structs"
	"sync"

	"github.com/ebitengine/purego"
	"github.com/ebitengine/purego/objc"
)

// ErrClassExists is returned by RegisterClass when the Objective-C runtime
// already knows a class of that name. The runtime's class namespace is
// process wide: a second copy of a library in the same binary (a /v2, a fork)
// gets this error where Go would happily keep two copies of a package.
var ErrClassExists = errors.New("objc: class already registered")

// ClassDef describes a class to create at run time.
type ClassDef struct {
	Name  string
	Super objc.Class
	// Protocols are looked up by name. One the runtime does not know is
	// declared empty (DeclareProtocol), which is enough for
	// conformsToProtocol:, since the runtime compares protocols by name.
	Protocols []string
	Ivars     []objc.FieldDef
	Methods   []objc.MethodDef
}

// RegisterClass creates and registers def. Each method costs one of
// purego's callback slots for the life of the process (2000 in all, shared by
// everything in the binary that uses purego).
func RegisterClass(def ClassDef) (objc.Class, error) {
	if def.Name == "" || def.Super == 0 {
		return 0, fmt.Errorf("objc: class %q needs a name and a superclass", def.Name)
	}
	if objc.GetClass(def.Name) != 0 {
		return 0, fmt.Errorf("%w: %s", ErrClassExists, def.Name)
	}
	protocols := make([]*objc.Protocol, 0, len(def.Protocols))
	for _, name := range def.Protocols {
		protocols = append(protocols, DeclareProtocol(name))
	}
	c, err := objc.RegisterClass(def.Name, def.Super, protocols, def.Ivars, def.Methods)
	if err != nil {
		return 0, fmt.Errorf("objc: registering %s: %w", def.Name, err)
	}
	return c, nil
}

// MethodDesc describes a method of a protocol declared with DeclareProtocol.
// Types is the Objective-C type encoding, such as "c@:" for -(BOOL)foo.
type MethodDesc struct {
	Sel      string
	Types    string
	Required bool
	Class    bool // a class method rather than an instance method
}

var protoMu sync.Mutex

// LookupProtocol returns the protocol the runtime knows under name, or nil.
// Protocols only exist at run time once code that uses them (@protocol(X))
// was loaded.
func LookupProtocol(name string) *objc.Protocol { return objc.GetProtocol(name) }

// DeclareProtocol returns the protocol named name, declaring and
// registering it with methods first if the runtime does not know it yet.
func DeclareProtocol(name string, methods ...MethodDesc) *objc.Protocol {
	protoMu.Lock()
	defer protoMu.Unlock()
	if p := objc.GetProtocol(name); p != nil {
		return p
	}
	p := objc.AllocateProtocol(name)
	if p == nil { // allocated concurrently by code outside this package
		return objc.GetProtocol(name)
	}
	for _, m := range methods {
		p.AddMethodDescription(objc.RegisterName(m.Sel), m.Types, m.Required, !m.Class)
	}
	p.Register()
	return p
}

// AssociationPolicy is objc_AssociationPolicy.
type AssociationPolicy uintptr

// Association policies.
const (
	AssociateAssign          AssociationPolicy = 0
	AssociateRetainNonatomic AssociationPolicy = 1
	AssociateCopyNonatomic   AssociationPolicy = 3
	AssociateRetain          AssociationPolicy = 0o1401
	AssociateCopy            AssociationPolicy = 0o1403
)

var (
	rtOnce                  sync.Once
	rtErr                   error
	objcSetAssociatedObject func(obj objc.ID, key uintptr, value objc.ID, policy uintptr)
	objcGetAssociatedObject func(obj objc.ID, key uintptr) objc.ID
	objectGetClassName      func(obj objc.ID) string
	classGetName            func(c objc.Class) string
	classConformsToProtocol func(c objc.Class, p *objc.Protocol) bool
	classGetInstanceMethod  func(c objc.Class, sel objc.SEL) uintptr
)

func runtimeFuncs() error {
	rtOnce.Do(func() {
		lib, err := purego.Dlopen("/usr/lib/libobjc.A.dylib", purego.RTLD_GLOBAL|purego.RTLD_NOW)
		if err != nil {
			rtErr = fmt.Errorf("objc: loading libobjc: %w", err)
			return
		}
		for _, fn := range []struct {
			ptr  any
			name string
		}{
			{&objcSetAssociatedObject, "objc_setAssociatedObject"},
			{&objcGetAssociatedObject, "objc_getAssociatedObject"},
			{&objectGetClassName, "object_getClassName"},
			{&classGetName, "class_getName"},
			{&classConformsToProtocol, "class_conformsToProtocol"},
			{&classGetInstanceMethod, "class_getInstanceMethod"},
		} {
			if _, err := purego.Dlsym(lib, fn.name); err != nil {
				rtErr = fmt.Errorf("objc: resolving %s: %w", fn.name, err)
				return
			}
			purego.RegisterLibFunc(fn.ptr, lib, fn.name)
		}
	})
	return rtErr
}

func mustRuntime() {
	if err := runtimeFuncs(); err != nil {
		panic(err)
	}
}

// associationKey turns a string into a key every copy of every library in
// the process agrees on: selectors are unique per name process wide, so the
// selector's address is a stable void* key.
func associationKey(key string) uintptr { return uintptr(objc.RegisterName(key)) }

// SetAssociated attaches value to obj under key (objc_setAssociatedObject).
// Keys are strings so that independent copies of a library find each other's
// values. A zero value removes the association.
func SetAssociated(obj objc.ID, key string, value objc.ID, policy AssociationPolicy) {
	mustRuntime()
	objcSetAssociatedObject(obj, associationKey(key), value, uintptr(policy))
}

// Associated returns what SetAssociated attached to obj under key, or 0.
func Associated(obj objc.ID, key string) objc.ID {
	mustRuntime()
	return objcGetAssociatedObject(obj, associationKey(key))
}

// ClassNameOf returns the name of obj's class, "" for nil.
func ClassNameOf(obj objc.ID) string {
	if obj == 0 {
		return ""
	}
	mustRuntime()
	return objectGetClassName(obj)
}

// ClassName returns the name of c.
func ClassName(c objc.Class) string {
	if c == 0 {
		return ""
	}
	mustRuntime()
	return classGetName(c)
}

// ConformsTo reports whether class c (or a superclass) adopts p. The runtime
// compares protocols by name, so a protocol declared twice still matches.
func ConformsTo(c objc.Class, p *objc.Protocol) bool {
	if c == 0 || p == nil {
		return false
	}
	mustRuntime()
	for ; c != 0; c = c.SuperClass() {
		if classConformsToProtocol(c, p) {
			return true
		}
	}
	return false
}

// RespondsTo reports whether instances of c answer sel.
func RespondsTo(c objc.Class, sel objc.SEL) bool {
	if c == 0 {
		return false
	}
	mustRuntime()
	return classGetInstanceMethod(c, sel) != 0
}

// RequiredMethods lists the selectors of p's required instance methods.
func RequiredMethods(p *objc.Protocol) []objc.SEL {
	if p == nil {
		return nil
	}
	mustRuntime()
	var sels []objc.SEL
	for _, d := range p.CopyMethodDescriptionList(true, true) {
		sels = append(sels, objc.RegisterName(d.Name()))
	}
	return sels
}

// objcSuper is struct objc_super.
type objcSuper struct {
	_          structs.HostLayout
	receiver   objc.ID
	superClass objc.Class
}

var (
	superOnce  sync.Once
	msgSuper2  func(super *objcSuper, sel objc.SEL, args ...any) objc.ID
	superError error
)

// SendSuper sends sel to the superclass implementation of cls, the class
// that defines the calling method. Unlike purego's ID.SendSuper it does not
// take the receiver's class at run time: when the object was isa-swizzled
// (KVO, as AppKit does to NSApp), that class is a subclass of cls and the
// message would come straight back to the caller.
func SendSuper(id objc.ID, cls objc.Class, sel objc.SEL, args ...any) objc.ID {
	superOnce.Do(func() {
		lib, err := purego.Dlopen("/usr/lib/libobjc.A.dylib", purego.RTLD_GLOBAL|purego.RTLD_NOW)
		if err != nil {
			superError = err
			return
		}
		purego.RegisterLibFunc(&msgSuper2, lib, "objc_msgSendSuper2")
	})
	if superError != nil {
		panic(superError)
	}
	// objc_msgSendSuper2 starts the lookup at the superclass of the class
	// it is given.
	return msgSuper2(&objcSuper{receiver: id, superClass: cls}, sel, args...)
}
